// 生成结果（data URL / 远程地址）的持久化与远程下载。
//
// 远程下载经过出站地址校验（validateRemoteResourceURL），防止 SSRF。

package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"yingce/backend/internal/model"
)

// generatedMediaTempFileKey is an internal result marker produced by streaming
// video downloads so persistGeneratedMediaResult can stream directly from disk
// into storage without allocating a multi-hundred-MB Base64 data URL in RAM.
// Its value MUST be stagedGeneratedMediaFile (an unexported Go type that cannot
// be forged by JSON unmarshaling of untrusted provider or user payloads).
const generatedMediaTempFileKey = "_tempFilePath"

type stagedGeneratedMediaFile struct {
	path string
}

func newStagedGeneratedMediaFile(tempPath string) stagedGeneratedMediaFile {
	return stagedGeneratedMediaFile{path: tempPath}
}

func isAllowedStagedMediaFileName(name string) bool {
	return strings.HasPrefix(name, "provider-media-") || strings.HasPrefix(name, "canvas-remote-resource-")
}

func isSafeStagedTempFilePath(tempPath string, allowedDirs ...string) bool {
	trimmed := strings.TrimSpace(tempPath)
	if trimmed == "" || !filepath.IsAbs(trimmed) {
		return false
	}
	base := filepath.Base(trimmed)
	if !isAllowedStagedMediaFileName(base) {
		return false
	}
	info, err := os.Lstat(trimmed)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	parentReal, err := filepath.EvalSymlinks(filepath.Dir(trimmed))
	if err != nil {
		return false
	}
	if len(allowedDirs) == 0 {
		return true
	}
	for _, dir := range allowedDirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		dirReal, err := filepath.EvalSymlinks(dir)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(dirReal, parentReal)
		if err == nil && rel == "." {
			return true
		}
	}
	return false
}

func (s *Service) mediaStagingDir() string {
	if s == nil || strings.TrimSpace(s.dataDir) == "" {
		return ""
	}
	dir := filepath.Join(s.dataDir, "media-staging")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return ""
	}
	return dir
}

func (s *Service) allowedStagedMediaDirs() []string {
	dirs := make([]string, 0, 2)
	if s != nil && strings.TrimSpace(s.dataDir) != "" {
		dirs = append(dirs, filepath.Join(s.dataDir, "media-staging"))
	}
	if tmp := strings.TrimSpace(os.TempDir()); tmp != "" {
		dirs = append(dirs, tmp)
	}
	return dirs
}

func removeStagedTempFile(tempPath string, allowedDirs ...string) {
	if isSafeStagedTempFilePath(tempPath, allowedDirs...) {
		_ = os.Remove(tempPath)
	}
}

func localObjectKey(userID string, kind string, fileName string, mimeType string, now time.Time) string {
	ext := resourceFileExtension(fileName, mimeType, kind)
	return path.Join("users", safeObjectSegment(userID), kind, now.Format("2006/01/02"), newID()+ext)
}

func (s *Service) persistGeneratedMediaResult(userID string, result map[string]interface{}) (map[string]interface{}, error) {
	return s.persistGeneratedMediaResultContext(context.Background(), userID, result)
}

func (s *Service) persistGeneratedMediaResultContext(ctx context.Context, userID string, result map[string]interface{}) (map[string]interface{}, error) {
	return s.persistGeneratedMediaResultModeContext(ctx, userID, result, false, true, true)
}

func (s *Service) persistLegacyGeneratedMediaResult(userID string, result map[string]interface{}) (map[string]interface{}, error) {
	return s.persistGeneratedMediaResultModeContext(context.Background(), userID, result, true, false, false)
}

func extractStagedGeneratedMediaFiles(value interface{}, markerKey string, stagedByToken map[string]string) {
	switch item := value.(type) {
	case []interface{}:
		for _, child := range item {
			extractStagedGeneratedMediaFiles(child, markerKey, stagedByToken)
		}
	case []map[string]interface{}:
		for _, child := range item {
			extractStagedGeneratedMediaFiles(child, markerKey, stagedByToken)
		}
	case map[string]interface{}:
		if staged, ok := item[generatedMediaTempFileKey].(stagedGeneratedMediaFile); ok {
			delete(item, generatedMediaTempFileKey)
			if strings.TrimSpace(staged.path) != "" {
				token := newID()
				stagedByToken[token] = staged.path
				item[markerKey] = token
			}
		}
		for _, child := range item {
			extractStagedGeneratedMediaFiles(child, markerKey, stagedByToken)
		}
	}
}

func (s *Service) persistGeneratedMediaResultMode(userID string, result map[string]interface{}, skipInvalidDataURL bool, enforceQuota bool, allowStagedFiles bool) (map[string]interface{}, error) {
	return s.persistGeneratedMediaResultModeContext(context.Background(), userID, result, skipInvalidDataURL, enforceQuota, allowStagedFiles)
}

func (s *Service) persistGeneratedMediaResultModeContext(ctx context.Context, userID string, result map[string]interface{}, skipInvalidDataURL bool, enforceQuota bool, allowStagedFiles bool) (map[string]interface{}, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if result == nil {
		return map[string]interface{}{}, nil
	}
	defer cleanupGeneratedMediaTempFiles(result)
	allowedDirs := s.allowedStagedMediaDirs()
	var stagedMarkerKey string
	var stagedByToken map[string]string
	if allowStagedFiles {
		stagedMarkerKey = "__yingce_staged_media_" + newID()
		stagedByToken = make(map[string]string)
		extractStagedGeneratedMediaFiles(result, stagedMarkerKey, stagedByToken)
		defer func() {
			for _, tempPath := range stagedByToken {
				removeStagedTempFile(tempPath, allowedDirs...)
			}
		}()
	}
	normalized, err := cloneAndNormalizeGeneratedValue(result)
	if err != nil {
		return nil, err
	}
	normalizedMap, ok := normalized.(map[string]interface{})
	if !ok {
		return nil, errors.New("生成结果格式无效")
	}
	// RunningHub 的单数主结果与列表首项相同。深拷贝后只落库列表，避免重复扣额度或消费同一个暂存文件。
	var primaryKinds []string
	for _, kind := range []string{"video", "audio"} {
		items, _ := normalizedMap[kind+"s"].([]any)
		if len(items) > 1 && normalizedMap[kind] != nil && reflect.DeepEqual(normalizedMap[kind], items[0]) {
			delete(normalizedMap, kind)
			primaryKinds = append(primaryKinds, kind)
		}
	}
	var created []*model.Resource
	value, err := s.persistGeneratedMediaValueModeContext(ctx, userID, normalizedMap, skipInvalidDataURL, enforceQuota, stagedMarkerKey, stagedByToken, &created)
	if err != nil {
		if len(created) > 0 {
			s.cleanupCopiedDiscoverResources(userID, created)
		}
		return nil, err
	}
	stored := value.(map[string]interface{})
	for _, kind := range primaryKinds {
		stored[kind] = stored[kind+"s"].([]any)[0]
	}
	return stored, nil
}

func cloneAndNormalizeGeneratedValue(value interface{}) (interface{}, error) {
	switch item := value.(type) {
	case nil, bool, string, float64, float32, int, int64, int32, uint, uint64, uint32:
		return item, nil
	case map[string]interface{}:
		out := make(map[string]interface{}, len(item))
		for k, v := range item {
			cloned, err := cloneAndNormalizeGeneratedValue(v)
			if err != nil {
				return nil, err
			}
			out[k] = cloned
		}
		return out, nil
	case map[string]string:
		out := make(map[string]interface{}, len(item))
		for k, v := range item {
			out[k] = v
		}
		return out, nil
	case []interface{}:
		out := make([]interface{}, len(item))
		for i, v := range item {
			cloned, err := cloneAndNormalizeGeneratedValue(v)
			if err != nil {
				return nil, err
			}
			out[i] = cloned
		}
		return out, nil
	case []map[string]interface{}:
		out := make([]interface{}, len(item))
		for i, v := range item {
			cloned, err := cloneAndNormalizeGeneratedValue(v)
			if err != nil {
				return nil, err
			}
			out[i] = cloned
		}
		return out, nil
	case []map[string]string:
		out := make([]interface{}, len(item))
		for i, v := range item {
			cloned, err := cloneAndNormalizeGeneratedValue(v)
			if err != nil {
				return nil, err
			}
			out[i] = cloned
		}
		return out, nil
	case []string:
		out := make([]interface{}, len(item))
		for i, v := range item {
			out[i] = v
		}
		return out, nil
	default:
		encoded, err := json.Marshal(item)
		if err != nil {
			return nil, err
		}
		var normalized interface{}
		if err := json.Unmarshal(encoded, &normalized); err != nil {
			return nil, err
		}
		return normalized, nil
	}
}

func cleanupGeneratedMediaTempFiles(value interface{}) {
	switch item := value.(type) {
	case []interface{}:
		for _, child := range item {
			cleanupGeneratedMediaTempFiles(child)
		}
	case []map[string]interface{}:
		for _, child := range item {
			cleanupGeneratedMediaTempFiles(child)
		}
	case map[string]interface{}:
		if staged, ok := item[generatedMediaTempFileKey].(stagedGeneratedMediaFile); ok {
			removeStagedTempFile(staged.path)
			delete(item, generatedMediaTempFileKey)
		}
		for _, child := range item {
			cleanupGeneratedMediaTempFiles(child)
		}
	}
}

func (s *Service) persistGeneratedMediaValue(userID string, value interface{}) (interface{}, error) {
	return s.persistGeneratedMediaValueModeContext(context.Background(), userID, value, false, true, "", nil, nil)
}

func (s *Service) persistGeneratedMediaValueModeContext(ctx context.Context, userID string, value interface{}, skipInvalidDataURL bool, enforceQuota bool, stagedMarkerKey string, stagedByToken map[string]string, created *[]*model.Resource) (interface{}, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch item := value.(type) {
	case []interface{}:
		for index, child := range item {
			stored, err := s.persistGeneratedMediaValueModeContext(ctx, userID, child, skipInvalidDataURL, enforceQuota, stagedMarkerKey, stagedByToken, created)
			if err != nil {
				return nil, err
			}
			item[index] = stored
		}
		return item, nil
	case map[string]interface{}:
		var stagedTempPath string
		if stagedMarkerKey != "" && len(stagedByToken) > 0 {
			if token, ok := item[stagedMarkerKey].(string); ok {
				delete(item, stagedMarkerKey)
				if candidate, found := stagedByToken[token]; found {
					delete(stagedByToken, token)
					stagedTempPath = candidate
				}
			}
		}
		if stagedTempPath != "" {
			if err := s.persistGeneratedMediaTempFileContext(ctx, userID, item, stagedTempPath, enforceQuota, created); err != nil {
				return nil, err
			}
		} else if raw := inlineMediaValue(item); raw != "" {
			mimeType, data, err := s.decodeDataURL(raw)
			if err != nil && !skipInvalidDataURL {
				return nil, err
			}
			if err == nil {
				kind := normalizeResourceKind("", mimeType)
				width, height := intValue(item["width"]), intValue(item["height"])
				if kind == "image" && (width <= 0 || height <= 0) {
					width, height = imageDimensions(data)
				}
				duration := int64(intValue(item["durationMs"]))
				if kind == "audio" {
					// Keep display metadata when measuring fails. Billing verifies the original independently.
					if measured, err := measureAudioReader(bytes.NewReader(data), int64(len(data))); err == nil && measured > 0 {
						duration = measured
						item["durationMs"] = duration
					}
				}
				quotaID := ""
				if enforceQuota {
					quotaID, err = s.reserveGeneratedResourceQuota(userID, int64(len(data)))
					if err != nil {
						return nil, err
					}
				}
				resource, _, err := s.storeResourceContext(ctx, userID, kind, "generated."+extensionFromMimeType(mimeType), mimeType, int64(len(data)), width, height, duration, bytes.NewReader(data), nil, false, quotaID)
				if err != nil {
					if enforceQuota {
						s.releaseUserUploadQuota(userID, quotaID)
					}
					return nil, fmt.Errorf("生成内容写入资源存储失败：%w", err)
				}
				if created != nil && resource != nil {
					*created = append(*created, resource)
				}
				resourceURL := resourceFileURL(resource.ID)
				for _, key := range []string{"dataUrl", "content", "url", "coverUrl"} {
					if text, ok := item[key].(string); ok && (text == raw || strings.HasPrefix(text, "blob:")) {
						item[key] = resourceURL
					}
				}
				if _, ok := item["dataUrl"]; ok {
					item["dataUrl"] = resourceURL
				}
				item["url"] = resourceURL
				item["storageKey"] = "resource:" + resource.ID
				item["resourceId"] = resource.ID
				item["bytes"] = resource.Size
				item["mimeType"] = resource.MimeType
				item["width"] = resource.Width
				item["height"] = resource.Height
			}
		}
		for key, child := range item {
			stored, err := s.persistGeneratedMediaValueModeContext(ctx, userID, child, skipInvalidDataURL, enforceQuota, stagedMarkerKey, stagedByToken, created)
			if err != nil {
				return nil, err
			}
			item[key] = stored
		}
		return item, nil
	default:
		return value, nil
	}
}

func (s *Service) persistGeneratedMediaTempFileContext(ctx context.Context, userID string, item map[string]interface{}, tempPath string, enforceQuota bool, created *[]*model.Resource) error {
	allowedDirs := s.allowedStagedMediaDirs()
	if !isSafeStagedTempFilePath(tempPath, allowedDirs...) {
		return errors.New("生成媒体临时文件路径非法")
	}
	defer removeStagedTempFile(tempPath, allowedDirs...)
	file, err := os.Open(tempPath)
	if err != nil {
		return fmt.Errorf("打开生成媒体临时文件失败：%w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("读取生成媒体临时文件信息失败：%w", err)
	}
	size := info.Size()
	policy, err := s.RuntimePolicy()
	if err != nil {
		return err
	}
	if size > megabytes(policy.Resource.GeneratedFileMB) {
		return fmt.Errorf("单个生成资源超过 %dMB", policy.Resource.GeneratedFileMB)
	}
	head := make([]byte, min(size, 512))
	if len(head) > 0 {
		if _, err := io.ReadFull(file, head); err != nil {
			return fmt.Errorf("读取生成媒体文件头失败：%w", err)
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf("重置生成媒体文件偏移失败：%w", err)
		}
	}
	mimeType := normalizedMediaMimeType(stringField(item, "mimeType"), head)
	kind := normalizeResourceKind("", mimeType)
	width, height := intValue(item["width"]), intValue(item["height"])
	if kind == "image" && (width <= 0 || height <= 0) {
		if cfg, _, decodeErr := image.DecodeConfig(file); decodeErr == nil {
			width, height = cfg.Width, cfg.Height
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf("重置生成媒体文件偏移失败：%w", err)
		}
	}
	duration := int64(intValue(item["durationMs"]))
	if kind == "audio" {
		if measured, measureErr := measureAudioReader(file, size); measureErr == nil && measured > 0 {
			duration = measured
			item["durationMs"] = duration
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf("重置生成媒体文件偏移失败：%w", err)
		}
	}
	quotaID := ""
	if enforceQuota {
		quotaID, err = s.reserveGeneratedResourceQuota(userID, size)
		if err != nil {
			return err
		}
	}
	resource, _, err := s.storeResourceContext(ctx, userID, kind, "generated."+extensionFromMimeType(mimeType), mimeType, size, width, height, duration, file, nil, false, quotaID)
	if err != nil {
		if enforceQuota {
			s.releaseUserUploadQuota(userID, quotaID)
		}
		return fmt.Errorf("生成内容写入资源存储失败：%w", err)
	}
	if created != nil && resource != nil {
		*created = append(*created, resource)
	}
	resourceURL := resourceFileURL(resource.ID)
	item["dataUrl"] = resourceURL
	item["url"] = resourceURL
	item["storageKey"] = "resource:" + resource.ID
	item["resourceId"] = resource.ID
	item["bytes"] = resource.Size
	item["mimeType"] = resource.MimeType
	item["width"] = resource.Width
	item["height"] = resource.Height
	return nil
}

func inlineMediaValue(item map[string]interface{}) string {
	for _, key := range []string{"dataUrl", "content", "url", "coverUrl"} {
		if text, ok := item[key].(string); ok && (strings.HasPrefix(text, "data:image/") || strings.HasPrefix(text, "data:video/") || strings.HasPrefix(text, "data:audio/")) {
			return text
		}
	}
	return ""
}

func (s *Service) decodeDataURL(value string) (string, []byte, error) {
	header, encoded, ok := strings.Cut(value, ",")
	if !ok || !strings.HasPrefix(header, "data:") || !strings.HasSuffix(strings.ToLower(header), ";base64") {
		return "", nil, fmt.Errorf("%w：格式无效", errInvalidGeneratedDataURL)
	}
	mimeType := strings.TrimSuffix(strings.TrimPrefix(header, "data:"), ";base64")
	policy, err := s.RuntimePolicy()
	if err != nil {
		return "", nil, err
	}
	maxBytes := megabytes(policy.Resource.GeneratedFileMB)
	estimated := int64(base64.StdEncoding.DecodedLen(len(encoded)))
	if estimated > maxBytes {
		return "", nil, fmt.Errorf("单个生成资源超过 %dMB", policy.Resource.GeneratedFileMB)
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", nil, fmt.Errorf("%w：base64 解码失败：%v", errInvalidGeneratedDataURL, err)
	}
	if int64(len(data)) > maxBytes {
		return "", nil, fmt.Errorf("单个生成资源超过 %dMB", policy.Resource.GeneratedFileMB)
	}
	return mimeType, data, nil
}

func intValue(value interface{}) int {
	switch number := value.(type) {
	case float64:
		return int(number)
	case int:
		return number
	case int64:
		return int(number)
	default:
		return 0
	}
}

var errRemoteResourceSizeExceeded = errors.New("remote resource size exceeded")

type remoteResourcePayload struct {
	url      string
	endpoint string
	fileName string
	mimeType string
	data     []byte
}

func downloadRemoteResource(rawURL string, maxBytes int64) (remoteResourcePayload, error) {
	parsed, err := validateRemoteResourceURL(rawURL)
	if err != nil {
		return remoteResourcePayload{}, err
	}
	client := UserMediaHTTPClient(3 * time.Minute)
	req, err := http.NewRequest(http.MethodGet, parsed.String(), nil)
	if err != nil {
		return remoteResourcePayload{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		// 把下载层网络错误统一映射为可公开的 502/504 文案，避免在恢复接口上被 failService
		// 折叠成通用的“系统处理失败”。同时保留真实原因在 Cause 里供诊断日志追踪。
		if errors.Is(err, context.DeadlineExceeded) {
			return remoteResourcePayload{}, WrapAppError(http.StatusGatewayTimeout, "远程资源下载超时，请检查地址是否可访问或稍后重试", err)
		}
		return remoteResourcePayload{}, WrapAppError(http.StatusBadGateway, "远程资源下载失败，请检查地址是否可访问", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return remoteResourcePayload{}, WrapAppError(http.StatusBadGateway, fmt.Sprintf("远程资源下载失败：%s", resp.Status), nil)
	}
	if maxBytes <= 0 {
		return remoteResourcePayload{}, BadAuthRequest("远程资源超过允许大小")
	}
	if resp.ContentLength >= maxBytes {
		return remoteResourcePayload{}, BadAuthRequest(fmt.Sprintf("远程资源必须小于 %s", formatStorageLimit(maxBytes)))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return remoteResourcePayload{}, WrapAppError(http.StatusGatewayTimeout, "远程资源下载超时，请检查地址是否可访问或稍后重试", err)
		}
		return remoteResourcePayload{}, WrapAppError(http.StatusBadGateway, "远程资源读取失败，请检查地址是否可访问", err)
	}
	if int64(len(data)) >= maxBytes {
		return remoteResourcePayload{}, BadAuthRequest(fmt.Sprintf("远程资源必须小于 %s", formatStorageLimit(maxBytes)))
	}
	mimeType := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if idx := strings.Index(mimeType, ";"); idx >= 0 {
		mimeType = strings.TrimSpace(mimeType[:idx])
	}
	if mimeType == "" || mimeType == "application/octet-stream" {
		mimeType = http.DetectContentType(data)
	}
	fileName := path.Base(parsed.Path)
	if fileName == "" || fileName == "." || !strings.Contains(fileName, ".") {
		fileName = "resource." + extensionFromMimeType(mimeType)
	}
	return remoteResourcePayload{url: parsed.String(), endpoint: parsed.Host, fileName: fileName, mimeType: mimeType, data: data}, nil
}

// downloadRemoteResourceToTempFile 将远程大文件流式落盘到临时文件，避免大视频拉取时将整文件读入 RAM 并做 Base64 放大。
func downloadRemoteResourceToTempFile(rawURL string, maxBytes int64) (string, string, int64, error) {
	return downloadRemoteResourceToTempFileInDir("", rawURL, maxBytes)
}

func downloadRemoteResourceToTempFileInDir(dir string, rawURL string, maxBytes int64) (string, string, int64, error) {
	tempPath, _, mimeType, written, err := downloadRemoteResourceToTempFileWithContext(context.Background(), dir, rawURL, maxBytes)
	return tempPath, mimeType, written, err
}

// probeRemoteResourceIdentityWithContext fetches at most the first 512 bytes using
// Range: bytes=0-511 so idempotent retries of already-ready resources verify MIME/size
// without downloading multi-MB files again.
func probeRemoteResourceIdentityWithContext(ctx context.Context, rawURL string) (string, string, int64, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	parsed, err := validateRemoteResourceURL(rawURL)
	if err != nil {
		return "", "", 0, false, err
	}
	client := UserMediaHTTPClient(30 * time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return "", "", 0, false, err
	}
	req.Header.Set("Range", "bytes=0-511")
	resp, err := client.Do(req)
	if err != nil {
		return "", "", 0, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
		return "", "", 0, false, nil
	}
	prefix, err := io.ReadAll(io.LimitReader(resp.Body, 512))
	if err != nil {
		return "", "", 0, false, err
	}
	var totalSize int64 = -1
	if resp.StatusCode == http.StatusPartialContent {
		if cr := strings.TrimSpace(resp.Header.Get("Content-Range")); cr != "" {
			if slash := strings.LastIndexByte(cr, '/'); slash >= 0 {
				if parsedSize, parseErr := strconv.ParseInt(strings.TrimSpace(cr[slash+1:]), 10, 64); parseErr == nil && parsedSize >= 0 {
					totalSize = parsedSize
				}
			}
		}
	} else if resp.ContentLength >= 0 {
		totalSize = resp.ContentLength
	}
	mimeType, err := detectUploadedMimeType(bytes.NewReader(prefix))
	if err != nil {
		return "", "", totalSize, true, err
	}
	return uploadedResourceKind(mimeType), mimeType, totalSize, true, nil
}

func downloadRemoteResourceToTempFileWithContext(ctx context.Context, dir string, rawURL string, maxBytes int64) (string, string, string, int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	parsed, err := validateRemoteResourceURL(rawURL)
	if err != nil {
		return "", "", "", 0, err
	}
	client := UserMediaHTTPClient(10 * time.Minute)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return "", "", "", 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return "", "", "", 0, WrapAppError(http.StatusGatewayTimeout, "远程资源下载超时，请检查地址是否可访问或稍后重试", err)
		}
		if errors.Is(err, context.Canceled) {
			return "", "", "", 0, err
		}
		return "", "", "", 0, WrapAppError(http.StatusBadGateway, "远程资源下载失败，请检查地址是否可访问", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", "", 0, WrapAppError(http.StatusBadGateway, fmt.Sprintf("远程资源下载失败：%s", resp.Status), nil)
	}
	if maxBytes <= 0 {
		return "", "", "", 0, WrapAppError(http.StatusBadRequest, "远程资源超过允许大小", errRemoteResourceSizeExceeded)
	}
	if resp.ContentLength >= maxBytes {
		return "", "", "", 0, WrapAppError(http.StatusBadRequest, fmt.Sprintf("远程资源必须小于 %s", formatStorageLimit(maxBytes)), errRemoteResourceSizeExceeded)
	}
	reserve := resp.ContentLength
	if reserve <= 0 {
		reserve = min(maxBytes, mediaStagingChunkedInitialReserve)
	}
	tmpFile, stagingRes, err := createMediaStagingTempInDirWithReservation(dir, "canvas-remote-resource-*", reserve, mediaStagingBudget)
	if err != nil {
		return "", "", "", 0, err
	}
	tempPath := tmpFile.Name()
	var written int64
	cleanupTemp := true
	defer func() {
		_ = tmpFile.Close()
		if cleanupTemp {
			stagingRes.release()
			_ = os.Remove(tempPath)
		} else {
			stagingRes.handoffToBaseline(written)
		}
	}()
	var dst io.Writer = tmpFile
	if stagingRes != nil {
		dst = &budgetedStagingWriter{file: tmpFile, res: stagingRes}
	}
	var sniffBuf [512]byte
	sniffN, sniffErr := io.ReadFull(io.LimitReader(resp.Body, maxBytes), sniffBuf[:])
	if sniffErr != nil && !errors.Is(sniffErr, io.EOF) && !errors.Is(sniffErr, io.ErrUnexpectedEOF) {
		if errors.Is(sniffErr, context.DeadlineExceeded) {
			return "", "", "", 0, WrapAppError(http.StatusGatewayTimeout, "远程资源下载超时，请检查地址是否可访问或稍后重试", sniffErr)
		}
		if errors.Is(sniffErr, context.Canceled) {
			return "", "", "", 0, sniffErr
		}
		return "", "", "", 0, WrapAppError(http.StatusBadGateway, "远程资源读取失败，请检查地址是否可访问", sniffErr)
	}
	if sniffN > 0 {
		if _, err := dst.Write(sniffBuf[:sniffN]); err != nil {
			return "", "", "", 0, err
		}
	}
	written = int64(sniffN)
	if sniffErr == nil {
		remaining := maxBytes - written
		if remaining > 0 {
			copied, copyErr := io.Copy(dst, io.LimitReader(resp.Body, remaining))
			written += copied
			if copyErr != nil {
				if errors.Is(copyErr, context.DeadlineExceeded) {
					return "", "", "", 0, WrapAppError(http.StatusGatewayTimeout, "远程资源下载超时，请检查地址是否可访问或稍后重试", copyErr)
				}
				if errors.Is(copyErr, context.Canceled) {
					return "", "", "", 0, copyErr
				}
				return "", "", "", 0, WrapAppError(http.StatusBadGateway, "远程资源读取失败，请检查地址是否可访问", copyErr)
			}
		}
	}
	if written >= maxBytes {
		return "", "", "", 0, WrapAppError(http.StatusBadRequest, fmt.Sprintf("远程资源必须小于 %s", formatStorageLimit(maxBytes)), errRemoteResourceSizeExceeded)
	}
	if err := tmpFile.Close(); err != nil {
		return "", "", "", 0, err
	}
	mimeType := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if idx := strings.Index(mimeType, ";"); idx >= 0 {
		mimeType = strings.TrimSpace(mimeType[:idx])
	}
	if mimeType == "" || mimeType == "application/octet-stream" {
		mimeType = http.DetectContentType(sniffBuf[:sniffN])
	}
	fileName := path.Base(parsed.Path)
	if fileName == "" || fileName == "." || !strings.Contains(fileName, ".") {
		fileName = "resource." + extensionFromMimeType(mimeType)
	}
	cleanupTemp = false
	return tempPath, fileName, mimeType, written, nil
}

func openRemoteResource(rawURL string) (io.ReadCloser, error) {
	parsed, err := validateRemoteResourceURL(rawURL)
	if err != nil {
		return nil, err
	}
	// 流式读取大资源不套用 90s 整请求超时，由专用流式 Transport 的 30s ResponseHeaderTimeout 控制建连/首包超时。
	client := UserMediaStreamingHTTPClient()
	resp, err := client.Get(parsed.String())
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		return nil, fmt.Errorf("远程资源读取失败：%s", resp.Status)
	}
	return resp.Body, nil
}

func validateRemoteResourceURL(rawURL string) (*url.URL, error) {
	return ValidateUserMediaURL(rawURL)
}

func extensionFromMimeType(mimeType string) string {
	if strings.Contains(mimeType, "png") {
		return "png"
	}
	if strings.Contains(mimeType, "jpeg") {
		return "jpg"
	}
	if strings.Contains(mimeType, "webp") {
		return "webp"
	}
	if strings.Contains(mimeType, "gif") {
		return "gif"
	}
	if strings.Contains(mimeType, "mp4") {
		return "mp4"
	}
	if strings.Contains(mimeType, "webm") {
		return "webm"
	}
	if strings.Contains(mimeType, "mpeg") {
		return "mp3"
	}
	if strings.Contains(mimeType, "wav") {
		return "wav"
	}
	return "bin"
}

func resourceFileExtension(fileName string, mimeType string, kind string) string {
	if ext := strings.ToLower(filepath.Ext(strings.TrimSpace(fileName))); ext != "" && ext != "." {
		return ext
	}
	cleanMimeType := strings.TrimSpace(strings.Split(mimeType, ";")[0])
	if extensions, err := mime.ExtensionsByType(cleanMimeType); err == nil && len(extensions) > 0 {
		return strings.ToLower(extensions[0])
	}
	switch kind {
	case "image":
		return ".png"
	case "video":
		return ".mp4"
	case "audio":
		return ".mp3"
	default:
		return ".bin"
	}
}

func imageDimensions(data []byte) (int, int) {
	return imageDimensionsFromReader(bytes.NewReader(data))
}

func imageDimensionsFromReader(reader io.Reader) (int, int) {
	config, _, err := image.DecodeConfig(reader)
	if err != nil {
		return 0, 0
	}
	return config.Width, config.Height
}
