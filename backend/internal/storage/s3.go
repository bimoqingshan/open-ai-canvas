package storage

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"yingce/backend/internal/kernel"
	"yingce/backend/internal/outbound"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/aws/awserr"
	"github.com/aws/aws-sdk-go/aws/credentials"
	"github.com/aws/aws-sdk-go/aws/request"
	"github.com/aws/aws-sdk-go/aws/session"
	awsv4 "github.com/aws/aws-sdk-go/aws/signer/v4"
	awss3 "github.com/aws/aws-sdk-go/service/s3"
)

const (
	s3ClientCacheMaxEntries      = 64
	storageHostValidationTTL     = 30 * time.Second
	storageHostValidationMaxSize = 256
)

type s3ClientCacheKey struct {
	provider        string
	endpoint        string
	region          string
	bucket          string
	accessKeyID     string
	accessKeySecret string
	sessionToken    string
	forcePathStyle  bool
	disableSSL      bool
	timeout         time.Duration
	userScoped      bool
}

type storageHostCacheKey struct {
	host         string
	allowPrivate string
	allowedHosts string
}

var (
	s3ClientCacheMu    sync.RWMutex
	s3ClientCache      = make(map[s3ClientCacheKey]*awss3.S3)
	s3ClientCacheOrder []s3ClientCacheKey

	storageHostCacheMu sync.RWMutex
	storageHostCache   = make(map[storageHostCacheKey]time.Time)
)

func validateStorageHostCached(host string) error {
	normalized := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if normalized == "" {
		return outbound.ValidateOutboundHost(host)
	}
	key := storageHostCacheKey{
		host:         normalized,
		allowPrivate: os.Getenv("CANVAS_ALLOW_PRIVATE_UPSTREAMS"),
		allowedHosts: os.Getenv("CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS"),
	}
	now := time.Now()
	storageHostCacheMu.RLock()
	expiresAt, ok := storageHostCache[key]
	storageHostCacheMu.RUnlock()
	if ok && now.Before(expiresAt) {
		return nil
	}
	if err := outbound.ValidateOutboundHost(host); err != nil {
		return err
	}
	storageHostCacheMu.Lock()
	if len(storageHostCache) >= storageHostValidationMaxSize {
		for k, exp := range storageHostCache {
			if !now.Before(exp) {
				delete(storageHostCache, k)
			}
		}
		if len(storageHostCache) >= storageHostValidationMaxSize {
			clear(storageHostCache)
		}
	}
	storageHostCache[key] = now.Add(storageHostValidationTTL)
	storageHostCacheMu.Unlock()
	return nil
}

func ValidateStorageEndpoint(raw string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.User != nil {
		// Delegate invalid URLs directly to outbound.ValidateOutboundURL so error
		// messages and codes stay 100% consistent.
		return outbound.ValidateOutboundURL(raw)
	}
	if err := validateStorageHostCached(parsed.Hostname()); err != nil {
		return nil, err
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || strings.Trim(parsed.Path, "/") != "" {
		return nil, kernel.BadAuthRequest("对象存储 Endpoint 必须是服务根 URL，不能包含认证信息、路径、查询参数或片段")
	}
	if parsed.Scheme == "http" && !outbound.AllowedPrivateUpstreamHost(parsed.Hostname()) {
		return nil, kernel.BadAuthRequest("对象存储 HTTP Endpoint 仅允许访问 CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS 精确放行的主机")
	}
	return parsed, nil
}

func StandardAWSS3Endpoint(endpoint string) bool {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return host == "s3.amazonaws.com" || strings.HasPrefix(host, "s3.") && (strings.HasSuffix(host, ".amazonaws.com") || strings.HasSuffix(host, ".amazonaws.com.cn")) || strings.HasPrefix(host, "s3-") && strings.HasSuffix(host, ".amazonaws.com")
}

func PublicHTTPSStorageEndpoint(endpoint string) bool {
	parsed, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" {
		return false
	}
	return validateStorageHostCached(parsed.Hostname()) == nil && !outbound.AllowedPrivateUpstreamHost(parsed.Hostname())
}

func NewS3Client(setting Settings, timeout time.Duration) (*awss3.S3, error) {
	setting = NormalizeSettings(setting)
	endpoint, err := ValidateStorageEndpoint(setting.Endpoint)
	if err != nil {
		return nil, err
	}
	if setting.Region == "" || setting.Bucket == "" || setting.AccessKeyID == "" || setting.AccessKeySecret == "" {
		return nil, fmt.Errorf("%s Region、Bucket 或访问密钥不完整", s3ServiceName(setting))
	}
	forcePathStyle := setting.PathStyle || !StandardAWSS3Endpoint(endpoint.String())
	sessionToken := setting.SessionToken
	if setting.Provider == volcengineTOSProvider {
		// TOS 的 S3 兼容域名按 virtual-hosted 访问 Bucket；平台只保存长期 AK/SK。
		forcePathStyle = false
		sessionToken = ""
	}
	disableSSL := endpoint.Scheme == "http"
	cacheKey := s3ClientCacheKey{
		provider:        setting.Provider,
		endpoint:        endpoint.String(),
		region:          setting.Region,
		bucket:          setting.Bucket,
		accessKeyID:     setting.AccessKeyID,
		accessKeySecret: setting.AccessKeySecret,
		sessionToken:    sessionToken,
		forcePathStyle:  forcePathStyle,
		disableSSL:      disableSSL,
		timeout:         timeout,
		userScoped:      setting.UserScoped,
	}
	s3ClientCacheMu.RLock()
	cached := s3ClientCache[cacheKey]
	s3ClientCacheMu.RUnlock()
	if cached != nil {
		return cached, nil
	}

	var httpClient *http.Client
	if timeout <= 0 {
		httpClient = storageStreamingHTTPClient(setting)
	} else {
		httpClient = storageHTTPClient(setting, timeout)
	}
	config := aws.NewConfig().
		WithRegion(setting.Region).
		WithEndpoint(endpoint.String()).
		WithCredentials(credentials.NewStaticCredentials(setting.AccessKeyID, setting.AccessKeySecret, sessionToken)).
		WithHTTPClient(httpClient).
		WithS3ForcePathStyle(forcePathStyle).
		WithDisableSSL(disableSSL)
	sess, err := session.NewSession(config)
	if err != nil {
		return nil, err
	}
	client := awss3.New(sess)

	s3ClientCacheMu.Lock()
	if existing := s3ClientCache[cacheKey]; existing != nil {
		s3ClientCacheMu.Unlock()
		return existing, nil
	}
	if len(s3ClientCache) >= s3ClientCacheMaxEntries && len(s3ClientCacheOrder) > 0 {
		oldest := s3ClientCacheOrder[0]
		s3ClientCacheOrder = s3ClientCacheOrder[1:]
		delete(s3ClientCache, oldest)
	}
	s3ClientCache[cacheKey] = client
	s3ClientCacheOrder = append(s3ClientCacheOrder, cacheKey)
	s3ClientCacheMu.Unlock()
	return client, nil
}

func PutS3Object(setting Settings, objectKey string, mimeType string, size int64, body io.Reader) (string, error) {
	return putS3Object(context.Background(), setting, objectKey, mimeType, size, body)
}

func CopyS3ObjectContext(ctx context.Context, setting Settings, sourceBucket, sourceKey, targetKey string) (string, error) {
	setting = NormalizeSettings(setting)
	if !usesS3Protocol(setting.Provider) {
		return "", fmt.Errorf("存储服务 %s 不支持 S3 CopyObject", setting.Provider)
	}
	sourceBucket = strings.TrimSpace(sourceBucket)
	targetBucket := strings.TrimSpace(setting.Bucket)
	sourceKey = strings.TrimLeft(strings.TrimSpace(sourceKey), "/")
	targetKey = strings.TrimLeft(strings.TrimSpace(targetKey), "/")
	if sourceBucket == "" || targetBucket == "" || sourceKey == "" || targetKey == "" {
		return "", fmt.Errorf("%s 复制参数不完整", s3ServiceName(setting))
	}
	client, err := NewS3Client(setting, transferTimeout(setting))
	if err != nil {
		return "", err
	}
	copySource := sourceBucket + "/" + EscapeObjectKey(sourceKey)
	output, err := client.CopyObjectWithContext(ctx, &awss3.CopyObjectInput{
		Bucket:     aws.String(targetBucket),
		CopySource: aws.String(copySource),
		Key:        aws.String(targetKey),
	})
	if err != nil {
		return "", fmt.Errorf("%s 对象复制失败：%w", s3ServiceName(setting), err)
	}
	if output != nil && output.CopyObjectResult != nil {
		return strings.Trim(aws.StringValue(output.CopyObjectResult.ETag), `"`), nil
	}
	return "", nil
}

func putS3Object(ctx context.Context, setting Settings, objectKey string, mimeType string, size int64, body io.Reader) (string, error) {
	setting = NormalizeSettings(setting)
	client, err := NewS3Client(setting, transferTimeout(setting))
	if err != nil {
		return "", err
	}
	var seekable io.ReadSeeker
	if reader, ok := body.(io.ReadSeeker); ok {
		seekable = reader
	} else {
		maxAllowed := maxBufferedUploadSize(setting)
		limit := maxAllowed + 1
		if size >= 0 && size < limit {
			limit = size + 1
		}
		data, readErr := io.ReadAll(io.LimitReader(body, limit))
		if readErr != nil {
			return "", readErr
		}
		if int64(len(data)) > maxAllowed {
			return "", fmt.Errorf("%s 上传内容超过允许的缓冲上限 %d bytes", s3ServiceName(setting), maxAllowed)
		}
		if size >= 0 && int64(len(data)) != size {
			return "", fmt.Errorf("%s 上传内容长度与资源记录不一致", s3ServiceName(setting))
		}
		seekable = bytes.NewReader(data)
	}
	input := &awss3.PutObjectInput{Bucket: aws.String(setting.Bucket), Key: aws.String(strings.TrimLeft(objectKey, "/")), Body: seekable}
	if mimeType != "" {
		input.ContentType = aws.String(mimeType)
	}
	if size >= 0 {
		input.ContentLength = aws.Int64(size)
	}
	output, err := client.PutObjectWithContext(ctx, input)
	if err != nil {
		return "", fmt.Errorf("%s 上传失败：%w", s3ServiceName(setting), err)
	}
	return strings.Trim(aws.StringValue(output.ETag), `"`), nil
}

func GetS3ObjectRange(setting Settings, objectKey string, rangeHeader string) (*ObjectStream, error) {
	return getS3ObjectRange(context.Background(), setting, objectKey, rangeHeader)
}

func getS3ObjectRange(ctx context.Context, setting Settings, objectKey string, rangeHeader string) (*ObjectStream, error) {
	setting = NormalizeSettings(setting)
	// 流式 GET 不设整请求 Timeout，防止大于 2 分钟的大文件下载在中途被强制掐断。
	client, err := NewS3Client(setting, 0)
	if err != nil {
		return nil, err
	}
	input := &awss3.GetObjectInput{Bucket: aws.String(setting.Bucket), Key: aws.String(strings.TrimLeft(objectKey, "/"))}
	if rangeHeader != "" {
		input.Range = aws.String(rangeHeader)
	}
	output, err := client.GetObjectWithContext(ctx, input)
	if err != nil {
		if requestFailure, ok := err.(awserr.RequestFailure); ok && requestFailure.StatusCode() == http.StatusRequestedRangeNotSatisfiable {
			return &ObjectStream{Body: io.NopCloser(bytes.NewReader(nil)), StatusCode: http.StatusRequestedRangeNotSatisfiable, AcceptRanges: "bytes"}, nil
		}
		return nil, fmt.Errorf("%s 读取失败：%w", s3ServiceName(setting), err)
	}
	status := http.StatusOK
	if rangeHeader != "" && aws.StringValue(output.ContentRange) != "" {
		status = http.StatusPartialContent
	}
	return &ObjectStream{Body: output.Body, ETag: aws.StringValue(output.ETag), StatusCode: status, ContentLength: aws.Int64Value(output.ContentLength), ContentRange: aws.StringValue(output.ContentRange), AcceptRanges: kernel.FirstNonEmpty(aws.StringValue(output.AcceptRanges), "bytes")}, nil
}

func SignedS3ObjectURL(setting Settings, objectKey string, expiresAt time.Time) (string, error) {
	return signedS3ObjectURL(setting, objectKey, objectURLSigning{ExpiresAt: expiresAt})
}

func signedS3ObjectURL(setting Settings, objectKey string, signing objectURLSigning) (string, error) {
	setting = NormalizeSettings(setting)
	client, err := NewS3Client(setting, transferTimeout(setting))
	if err != nil {
		return "", err
	}
	if !signing.ExpiresAt.After(time.Now()) {
		return "", fmt.Errorf("%s 签名有效期必须晚于当前时间", s3ServiceName(setting))
	}
	input := &awss3.GetObjectInput{Bucket: aws.String(setting.Bucket), Key: aws.String(strings.TrimLeft(objectKey, "/"))}
	if signing.ContentType != "" {
		input.ResponseContentType = aws.String(signing.ContentType)
	}
	if signing.CacheControl != "" {
		input.ResponseCacheControl = aws.String(signing.CacheControl)
	}
	if signing.ContentDisposition != "" {
		input.ResponseContentDisposition = aws.String(signing.ContentDisposition)
	}
	req, _ := client.GetObjectRequest(input)
	signedAt := signingTime(signing.SignedAt)
	// SDK 默认以 time.Now 作为 X-Amz-Date；替换为对齐后的签名时间，保证同一窗口内地址稳定。
	// DisableURIPathEscaping 与 SDK 为 S3 注册的默认签名器保持一致。
	req.Handlers.Sign.Swap(awsv4.SignRequestHandler.Name, request.NamedHandler{Name: awsv4.SignRequestHandler.Name, Fn: func(r *request.Request) {
		awsv4.SignSDKRequestWithCurrentTime(r, func() time.Time { return signedAt }, func(s *awsv4.Signer) { s.DisableURIPathEscaping = true })
	}})
	value, err := req.Presign(sigV4PresignTTL(signedAt, signing.ExpiresAt))
	if err != nil {
		return "", fmt.Errorf("%s 下载地址签名失败：%w", s3ServiceName(setting), err)
	}
	return value, nil
}

func DeleteS3Object(setting Settings, objectKey string) error {
	return DeleteS3ObjectContext(context.Background(), setting, objectKey)
}

func DeleteS3ObjectContext(ctx context.Context, setting Settings, objectKey string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	setting = NormalizeSettings(setting)
	client, err := NewS3Client(setting, transferTimeout(setting))
	if err != nil {
		return err
	}
	_, err = client.DeleteObjectWithContext(ctx, &awss3.DeleteObjectInput{Bucket: aws.String(setting.Bucket), Key: aws.String(strings.TrimLeft(objectKey, "/"))})
	if requestFailure, ok := err.(awserr.RequestFailure); ok && requestFailure.StatusCode() == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return fmt.Errorf("删除 %s 对象失败：%w", s3ServiceName(setting), err)
	}
	return nil
}
