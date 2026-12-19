package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/aws/awserr"
	awss3 "github.com/aws/aws-sdk-go/service/s3"
)

const (
	DirectUploadMinPartSize     int64 = 5 << 20
	DirectUploadDefaultPartSize int64 = 8 << 20
	DirectUploadLargePartSize   int64 = 16 << 20
	DirectUploadConcurrency           = 4
)

func isCloudflareR2Endpoint(endpoint string) bool {
	parsed, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(parsed.Hostname()))
	return strings.HasSuffix(host, ".r2.cloudflarestorage.com")
}

func resolvedDirectS3UploadProxyBase(setting Settings) string {
	proxyBase := strings.TrimRight(strings.TrimSpace(os.Getenv("CANVAS_R2_DIRECT_UPLOAD_PROXY_BASE")), "/")
	if proxyBase == "" || !isCloudflareR2Endpoint(setting.Endpoint) {
		return ""
	}
	baseParsed, err := url.Parse(proxyBase)
	if err != nil || baseParsed.Scheme != "https" || baseParsed.Hostname() == "" || baseParsed.User != nil || baseParsed.RawQuery != "" || baseParsed.Fragment != "" {
		return ""
	}
	if err := validateStorageHostCached(baseParsed.Hostname()); err != nil {
		return ""
	}
	return proxyBase
}

func rewriteDirectS3UploadURLWithBase(proxyBase, rawURL string) string {
	if proxyBase == "" {
		return rawURL
	}
	signedParsed, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	escapedPath := signedParsed.EscapedPath()
	if !strings.HasPrefix(escapedPath, "/") {
		escapedPath = "/" + escapedPath
	}
	rewritten := proxyBase + escapedPath
	if signedParsed.RawQuery != "" {
		rewritten += "?" + signedParsed.RawQuery
	}
	return rewritten
}

func rewriteDirectS3UploadURL(setting Settings, rawURL string) string {
	return rewriteDirectS3UploadURLWithBase(resolvedDirectS3UploadProxyBase(setting), rawURL)
}

type DirectS3UploadPlan struct {
	Multipart   bool      `json:"multipart"`
	UploadID    string    `json:"-"`
	PartSize    int64     `json:"partSize"`
	PartCount   int       `json:"partCount"`
	Concurrency int       `json:"concurrency"`
	PutURL      string    `json:"putUrl,omitempty"`
	PartURLs    []string  `json:"partUrls,omitempty"`
	ContentType string    `json:"contentType,omitempty"`
	ExpiresAt   time.Time `json:"expiresAt"`
}

type DirectS3CompletedPart struct {
	PartNumber int    `json:"partNumber"`
	ETag       string `json:"etag"`
}

func SupportsDirectS3Upload(setting Settings) bool {
	setting = NormalizeSettings(setting)
	if !setting.Enabled || !usesS3Protocol(setting.Provider) {
		return false
	}
	if setting.Region == "" || setting.Bucket == "" || setting.AccessKeyID == "" || setting.AccessKeySecret == "" {
		return false
	}
	if PublicHTTPSStorageEndpoint(setting.Endpoint) {
		return true
	}
	parsed, err := ValidateStorageEndpoint(setting.Endpoint)
	return err == nil && parsed.Scheme == "http"
}

func DirectS3PartSize(size int64) int64 {
	if size <= 50<<20 {
		return DirectUploadMinPartSize
	}
	if size <= 500<<20 {
		return DirectUploadDefaultPartSize
	}
	return DirectUploadLargePartSize
}

func InitDirectS3Upload(ctx context.Context, setting Settings, objectKey string, mimeType string, size int64, ttl time.Duration) (*DirectS3UploadPlan, error) {
	setting = NormalizeSettings(setting)
	if !SupportsDirectS3Upload(setting) {
		return nil, errors.New("当前对象存储配置不支持浏览器直传")
	}
	if size <= 0 {
		return nil, errors.New("上传文件大小必须大于 0")
	}
	if ttl <= 0 {
		ttl = 90 * time.Minute
	}
	client, err := NewS3Client(setting, transferTimeout(setting))
	if err != nil {
		return nil, err
	}
	key := strings.TrimLeft(objectKey, "/")
	contentType := strings.TrimSpace(mimeType)
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	expiresAt := time.Now().UTC().Add(ttl)

	if size <= DirectUploadMinPartSize {
		req, _ := client.PutObjectRequest(&awss3.PutObjectInput{
			Bucket:        aws.String(setting.Bucket),
			Key:           aws.String(key),
			ContentType:   aws.String(contentType),
			ContentLength: aws.Int64(size),
		})
		putURL, signErr := req.Presign(ttl)
		if signErr != nil {
			return nil, fmt.Errorf("%s 预签名直传地址生成失败：%w", s3ServiceName(setting), signErr)
		}
		return &DirectS3UploadPlan{
			Multipart:   false,
			PartSize:    size,
			PartCount:   1,
			Concurrency: 1,
			PutURL:      rewriteDirectS3UploadURL(setting, putURL),
			ContentType: contentType,
			ExpiresAt:   expiresAt,
		}, nil
	}

	partSize := DirectS3PartSize(size)
	if size <= 0 || partSize <= 0 {
		return nil, errors.New("上传文件大小无效")
	}
	partCount64 := (size-1)/partSize + 1
	if partCount64 > 10_000 {
		return nil, errors.New("文件分片数量超出对象存储限制")
	}
	partCount := int(partCount64)
	created, err := client.CreateMultipartUploadWithContext(ctx, &awss3.CreateMultipartUploadInput{
		Bucket:      aws.String(setting.Bucket),
		Key:         aws.String(key),
		ContentType: aws.String(contentType),
	})
	if err != nil {
		return nil, fmt.Errorf("%s 初始化分片直传失败：%w", s3ServiceName(setting), err)
	}
	uploadID := aws.StringValue(created.UploadId)
	if uploadID == "" {
		return nil, fmt.Errorf("%s 未返回分片上传 ID", s3ServiceName(setting))
	}

	proxyBase := resolvedDirectS3UploadProxyBase(setting)
	partURLs := make([]string, partCount)
	for i := 0; i < partCount; i++ {
		if ctxErr := ctx.Err(); ctxErr != nil {
			abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), multipartAbortTimeout)
			_, _ = client.AbortMultipartUploadWithContext(abortCtx, &awss3.AbortMultipartUploadInput{
				Bucket:   aws.String(setting.Bucket),
				Key:      aws.String(key),
				UploadId: aws.String(uploadID),
			})
			cancel()
			return nil, ctxErr
		}
		partNum := int64(i + 1)
		partLen := min(partSize, size-int64(i)*partSize)
		req, _ := client.UploadPartRequest(&awss3.UploadPartInput{
			Bucket:        aws.String(setting.Bucket),
			Key:           aws.String(key),
			UploadId:      aws.String(uploadID),
			PartNumber:    aws.Int64(partNum),
			ContentLength: aws.Int64(partLen),
		})
		signedURL, signErr := req.Presign(ttl)
		if signErr != nil {
			abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), multipartAbortTimeout)
			_, _ = client.AbortMultipartUploadWithContext(abortCtx, &awss3.AbortMultipartUploadInput{
				Bucket:   aws.String(setting.Bucket),
				Key:      aws.String(key),
				UploadId: aws.String(uploadID),
			})
			cancel()
			return nil, fmt.Errorf("%s 生成分片 %d 预签名地址失败：%w", s3ServiceName(setting), partNum, signErr)
		}
		partURLs[i] = rewriteDirectS3UploadURLWithBase(proxyBase, signedURL)
	}

	return &DirectS3UploadPlan{
		Multipart:   true,
		UploadID:    uploadID,
		PartSize:    partSize,
		PartCount:   partCount,
		Concurrency: min(partCount, DirectUploadConcurrency),
		PartURLs:    partURLs,
		ContentType: contentType,
		ExpiresAt:   expiresAt,
	}, nil
}

func ValidateDirectS3CompleteParts(uploadID string, expectedPartCount int, parts []DirectS3CompletedPart) ([]*awss3.CompletedPart, error) {
	if strings.TrimSpace(uploadID) == "" {
		return nil, errors.New("分片上传 ID 无效")
	}
	if expectedPartCount <= 0 || len(parts) != expectedPartCount {
		return nil, fmt.Errorf("分片数量不完整：期望 %d 片，实际收到 %d 片", expectedPartCount, len(parts))
	}
	sorted := make([]DirectS3CompletedPart, len(parts))
	copy(sorted, parts)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].PartNumber < sorted[j].PartNumber })
	completedParts := make([]*awss3.CompletedPart, len(sorted))
	for i, part := range sorted {
		if part.PartNumber != i+1 {
			return nil, fmt.Errorf("缺少第 %d 个分片", i+1)
		}
		etag := strings.TrimSpace(part.ETag)
		if etag == "" {
			return nil, fmt.Errorf("第 %d 个分片缺少 ETag", part.PartNumber)
		}
		completedParts[i] = &awss3.CompletedPart{
			PartNumber: aws.Int64(int64(part.PartNumber)),
			ETag:       aws.String(etag),
		}
	}
	return completedParts, nil
}

func CompleteDirectS3Upload(ctx context.Context, setting Settings, objectKey string, uploadID string, expectedPartCount int, parts []DirectS3CompletedPart) (string, error) {
	setting = NormalizeSettings(setting)
	completedParts, err := ValidateDirectS3CompleteParts(uploadID, expectedPartCount, parts)
	if err != nil {
		return "", err
	}
	client, err := NewS3Client(setting, transferTimeout(setting))
	if err != nil {
		return "", err
	}
	out, err := client.CompleteMultipartUploadWithContext(ctx, &awss3.CompleteMultipartUploadInput{
		Bucket:          aws.String(setting.Bucket),
		Key:             aws.String(strings.TrimLeft(objectKey, "/")),
		UploadId:        aws.String(uploadID),
		MultipartUpload: &awss3.CompletedMultipartUpload{Parts: completedParts},
	})
	if err != nil {
		return "", fmt.Errorf("%s 合并直传分片失败：%w", s3ServiceName(setting), err)
	}
	return strings.Trim(aws.StringValue(out.ETag), `"`), nil
}

func AbortDirectS3Upload(ctx context.Context, setting Settings, objectKey string, uploadID string) error {
	setting = NormalizeSettings(setting)
	if uploadID == "" {
		return nil
	}
	client, err := NewS3Client(setting, multipartAbortTimeout)
	if err != nil {
		return err
	}
	abortCtx, cancel := context.WithTimeout(ctx, multipartAbortTimeout)
	defer cancel()
	_, err = client.AbortMultipartUploadWithContext(abortCtx, &awss3.AbortMultipartUploadInput{
		Bucket:   aws.String(setting.Bucket),
		Key:      aws.String(strings.TrimLeft(objectKey, "/")),
		UploadId: aws.String(uploadID),
	})
	return err
}

func IsNoSuchUploadError(err error) bool {
	if err == nil {
		return false
	}
	var awsErr awserr.Error
	if errors.As(err, &awsErr) && strings.EqualFold(strings.TrimSpace(awsErr.Code()), "NoSuchUpload") {
		return true
	}
	var reqFailure awserr.RequestFailure
	if errors.As(err, &reqFailure) && reqFailure.StatusCode() == http.StatusNotFound {
		return true
	}
	return strings.Contains(err.Error(), "NoSuchUpload")
}

func IsNoSuchKeyError(err error) bool {
	if err == nil {
		return false
	}
	var awsErr awserr.Error
	if errors.As(err, &awsErr) {
		code := strings.TrimSpace(awsErr.Code())
		if strings.EqualFold(code, "NoSuchKey") || strings.EqualFold(code, "NotFound") {
			return true
		}
	}
	var reqFailure awserr.RequestFailure
	if errors.As(err, &reqFailure) && reqFailure.StatusCode() == http.StatusNotFound {
		return true
	}
	return false
}

func HeadS3Object(ctx context.Context, setting Settings, objectKey string) (int64, string, string, error) {
	setting = NormalizeSettings(setting)
	client, err := NewS3Client(setting, transferTimeout(setting))
	if err != nil {
		return 0, "", "", err
	}
	out, err := client.HeadObjectWithContext(ctx, &awss3.HeadObjectInput{
		Bucket: aws.String(setting.Bucket),
		Key:    aws.String(strings.TrimLeft(objectKey, "/")),
	})
	if err != nil {
		return 0, "", "", fmt.Errorf("%s 校验已上传对象失败：%w", s3ServiceName(setting), err)
	}
	return aws.Int64Value(out.ContentLength), strings.Trim(aws.StringValue(out.ETag), `"`), strings.TrimSpace(aws.StringValue(out.ContentType)), nil
}

// RewriteS3ObjectMetadata replaces Content-Type and Content-Disposition on an already-uploaded
// object in place so direct uploads can never be served from CDN/origin with a spoofed MIME type.
func RewriteS3ObjectMetadata(ctx context.Context, setting Settings, objectKey string, contentType string, contentDisposition string) error {
	setting = NormalizeSettings(setting)
	client, err := NewS3Client(setting, transferTimeout(setting))
	if err != nil {
		return err
	}
	key := strings.TrimLeft(objectKey, "/")
	copySource := encodeS3CopySource(setting.Bucket, key)
	ct := strings.TrimSpace(contentType)
	if ct == "" {
		ct = "application/octet-stream"
	}
	input := &awss3.CopyObjectInput{
		Bucket:            aws.String(setting.Bucket),
		Key:               aws.String(key),
		CopySource:        aws.String(copySource),
		MetadataDirective: aws.String(awss3.MetadataDirectiveReplace),
		ContentType:       aws.String(ct),
	}
	if disp := strings.TrimSpace(contentDisposition); disp != "" {
		input.ContentDisposition = aws.String(disp)
	}
	if _, err := client.CopyObjectWithContext(ctx, input); err != nil {
		return fmt.Errorf("%s 修正对象元数据失败：%w", s3ServiceName(setting), err)
	}
	return nil
}

func encodeS3CopySource(bucket string, key string) string {
	parts := strings.Split(strings.TrimLeft(key, "/"), "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return url.PathEscape(bucket) + "/" + strings.Join(parts, "/")
}

func ReadS3ObjectPrefix(ctx context.Context, setting Settings, objectKey string, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = 512
	}
	return ReadS3ObjectRange(ctx, setting, objectKey, 0, maxBytes)
}

func ReadS3ObjectRange(ctx context.Context, setting Settings, objectKey string, offset int64, length int64) ([]byte, error) {
	if offset < 0 || length <= 0 {
		return nil, nil
	}
	rangeHeader := fmt.Sprintf("bytes=%d-%d", offset, offset+length-1)
	stream, err := getS3ObjectRange(ctx, setting, objectKey, rangeHeader)
	if err != nil {
		return nil, err
	}
	defer stream.Body.Close()
	if stream.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		return nil, io.EOF
	}
	return io.ReadAll(io.LimitReader(stream.Body, length))
}
