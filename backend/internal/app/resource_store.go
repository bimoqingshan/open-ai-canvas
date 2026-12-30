// 资源写入：上传、URL 导入、生成结果落盘与失败重试。
//
// 写入先落对象存储再登记 Resource 行；对象存储失败时明确报错，不静默降级到本地盘。

package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gabriel-vasile/mimetype"
	"gorm.io/gorm"
	"yingce/backend/internal/assets"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

func (s *Service) UploadResource(userID string, header *multipart.FileHeader, kind string, width int, height int, durationMs int64, uploadIdentity ...string) (*model.Resource, error) {
	return s.uploadResource(userID, header, kind, width, height, durationMs, false, uploadIdentity...)
}

// uploadLocalResource keeps small system-owned assets on the server even when
// the uploader or platform has enabled object storage. The resource still uses
// the normal database record and persistent data directory lifecycle.
func (s *Service) uploadLocalResource(userID string, header *multipart.FileHeader, kind string, width int, height int, durationMs int64, uploadIdentity ...string) (*model.Resource, error) {
	return s.uploadResource(userID, header, kind, width, height, durationMs, true, uploadIdentity...)
}

func (s *Service) uploadLocalResourceFile(userID, fileName string, size int64, kind, mimeType string, file io.ReadSeeker) (*model.Resource, error) {
	quotaID, err := s.reserveUserUploadQuota(userID, size)
	if err != nil {
		return nil, err
	}
	resource, stored, err := s.storeResource(userID, kind, fileName, mimeType, size, 0, 0, 0, file, nil, true, quotaID)
	if err != nil || !stored {
		s.releaseUserUploadQuota(userID, quotaID)
	}
	return resource, err
}

func (s *Service) uploadResource(userID string, header *multipart.FileHeader, kind string, width int, height int, durationMs int64, forceLocal bool, uploadIdentity ...string) (*model.Resource, error) {
	if header == nil {
		return nil, BadAuthRequest("请选择要上传的文件")
	}
	uploadKey := normalizedResourceUploadKey(uploadIdentity)
	existing, err := s.resourceForUploadKey(userID, uploadKey)
	if err != nil {
		return nil, err
	}
	if existing != nil && existing.Status == model.ResourceStatusPending {
		return nil, resourceUploadInProgress()
	}
	file, err := header.Open()
	if err != nil {
		return nil, err
	}
	defer file.Close()

	mimeType, err := detectUploadedMimeType(file)
	if err != nil {
		return nil, err
	}
	if !(forceLocal && (kind == "live2d" || kind == "agent-avatar-bundle")) {
		kind = uploadedResourceKind(mimeType)
	}
	if existing != nil {
		return s.retryStoredResource(userID, existing, kind, mimeType, header.Size, file)
	}
	quotaID, err := s.reserveUserUploadQuota(userID, header.Size)
	if err != nil {
		return nil, err
	}
	resource, stored, err := s.storeResource(userID, kind, header.Filename, mimeType, header.Size, width, height, durationMs, file, uploadKey, forceLocal, quotaID)
	if err != nil || !stored {
		s.releaseUserUploadQuota(userID, quotaID)
	}
	return resource, err
}

// UploadResourceFile 接收已完整落盘的本地文件（分片上传合并后调用）。
// 它与 UploadResource 共享资源幂等、媒体探测、配额和持久化语义。
func (s *Service) UploadResourceFile(userID string, fileName string, size int64, kind string, width int, height int, durationMs int64, file io.ReadSeeker, uploadIdentity ...string) (*model.Resource, error) {
	return s.uploadResourceFile(userID, "", fileName, size, kind, width, height, durationMs, file, uploadIdentity...)
}

func (s *Service) UploadReservedResourceFile(userID, reservationID, fileName string, size int64, kind string, width, height int, durationMs int64, file io.ReadSeeker, uploadIdentity ...string) (*model.Resource, error) {
	return s.UploadReservedResourceFileWithPurpose(userID, reservationID, "", fileName, size, kind, width, height, durationMs, file, uploadIdentity...)
}

func (s *Service) UploadReservedResourceFileWithPurpose(userID, reservationID, purpose, fileName string, size int64, kind string, width, height int, durationMs int64, file io.ReadSeeker, uploadIdentity ...string) (*model.Resource, error) {
	return s.UploadReservedResourceFileWithPurposeContext(context.Background(), userID, reservationID, purpose, fileName, size, kind, width, height, durationMs, file, uploadIdentity...)
}

func (s *Service) UploadReservedResourceFileWithPurposeContext(ctx context.Context, userID, reservationID, purpose, fileName string, size int64, kind string, width, height int, durationMs int64, file io.ReadSeeker, uploadIdentity ...string) (*model.Resource, error) {
	if reservationID == "" {
		return nil, BadAuthRequest("上传会话不存在")
	}
	defer func() {
		if err := s.ReleaseChunkUploadSession(userID, reservationID); err != nil {
			log.Printf("release upload session failed: %v", err)
		}
	}()
	return s.uploadResourceFileWithPurposeContext(ctx, userID, reservationID, purpose, fileName, size, kind, width, height, durationMs, file, uploadIdentity...)
}

func (s *Service) uploadResourceFile(userID, reservationID, fileName string, size int64, kind string, width int, height int, durationMs int64, file io.ReadSeeker, uploadIdentity ...string) (*model.Resource, error) {
	return s.uploadResourceFileWithPurposeContext(context.Background(), userID, reservationID, "", fileName, size, kind, width, height, durationMs, file, uploadIdentity...)
}

func (s *Service) uploadResourceFileWithPurpose(userID, reservationID, purpose, fileName string, size int64, kind string, width int, height int, durationMs int64, file io.ReadSeeker, uploadIdentity ...string) (*model.Resource, error) {
	return s.uploadResourceFileWithPurposeContext(context.Background(), userID, reservationID, purpose, fileName, size, kind, width, height, durationMs, file, uploadIdentity...)
}

func (s *Service) uploadResourceFileWithPurposeContext(ctx context.Context, userID, reservationID, purpose, fileName string, size int64, kind string, width int, height int, durationMs int64, file io.ReadSeeker, uploadIdentity ...string) (*model.Resource, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if file == nil || size <= 0 {
		return nil, BadAuthRequest("请选择要上传的文件")
	}
	uploadKey := normalizedResourceUploadKey(uploadIdentity)
	existing, err := s.resourceForUploadKey(userID, uploadKey)
	if err != nil {
		return nil, err
	}
	if existing != nil && existing.Status == model.ResourceStatusPending {
		return nil, resourceUploadInProgress()
	}
	// 会话创建后原资源可能被删除或失效。写入新对象或认领失败记录前必须有足额预留。
	if reservationID != "" && uploadKey != nil && (existing == nil || existing.Status == model.ResourceStatusFailed) {
		if _, err := s.repo.ActiveUploadReservation(userID, reservationID, size, time.Now()); err != nil {
			return nil, uploadReservationError(err)
		}
	}
	mimeType, err := detectUploadedMimeType(file)
	if err != nil {
		return nil, err
	}
	kind = uploadedResourceKind(mimeType)
	if strings.TrimSpace(purpose) == UploadPurposeCommunityWorkVideo {
		if kind != "video" {
			return nil, BadAuthRequest("社区作品视频文件格式无效，请上传有效视频")
		}
		probed, ok := probeLocalCommunityVideoDurationMsContext(ctx, file, size)
		if !ok {
			return nil, BadAuthRequest("无法核实社区作品视频时长，请使用标准 MP4 格式重新上传")
		}
		if probed < communityWorkMinVideoDurationMs {
			return nil, BadAuthRequest("社区作品视频时长不能少于 30 秒")
		}
		durationMs = probed
		if _, seekErr := file.Seek(0, io.SeekStart); seekErr != nil {
			return nil, seekErr
		}
	}
	if existing != nil {
		if reservationID != "" {
			if err := s.ReleaseChunkUploadSession(userID, reservationID); err != nil {
				return nil, err
			}
		}
		return s.retryStoredResourceWithPurposeContext(ctx, userID, existing, purpose, kind, mimeType, size, durationMs, file)
	}
	if reservationID != "" {
		resource, _, err := s.storeResourceContext(ctx, userID, kind, fileName, mimeType, size, width, height, durationMs, file, uploadKey, false, reservationID)
		return resource, err
	}
	quotaID, err := s.reserveChunkedUploadQuota(userID, size)
	if err != nil {
		return nil, err
	}
	resource, stored, err := s.storeResourceContext(ctx, userID, kind, fileName, mimeType, size, width, height, durationMs, file, uploadKey, false, quotaID)
	if err != nil || !stored {
		s.releaseUserUploadQuota(userID, quotaID)
	}
	return resource, err
}

func detectUploadedMimeType(file io.ReadSeeker) (string, error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	detected, err := mimetype.DetectReader(file)
	_, seekErr := file.Seek(0, io.SeekStart)
	if err != nil || seekErr != nil {
		return "", errors.Join(err, seekErr)
	}
	return strings.TrimSpace(strings.Split(detected.String(), ";")[0]), nil
}

func uploadedResourceKind(mimeType string) string {
	if !assets.InlineMediaType(mimeType) {
		return "file"
	}
	return normalizeResourceKind("", mimeType)
}

// resourceImageProbeBytes 限制原图尺寸探测只读取文件头，避免为取宽高把大文件整体读入内存。
const resourceImageProbeBytes = 1 << 20

// probeImageDimensions 以原始图片字节为准解码宽高，并把已读头部与剩余内容重新拼接，
// 保证落盘仍是完整原图。无法解码时返回 0（未知），不回退调用方声明的预览尺寸。
func probeImageDimensions(body io.Reader) (int, int, io.Reader, error) {
	if body == nil {
		return 0, 0, nil, nil
	}
	head, err := io.ReadAll(io.LimitReader(body, resourceImageProbeBytes))
	if err != nil {
		return 0, 0, nil, fmt.Errorf("读取原图文件头失败：%w", err)
	}
	width, height := imageDimensions(head)
	return width, height, io.MultiReader(bytes.NewReader(head), body), nil
}

func (s *Service) ImportResourceURL(userID string, rawURL string, kind string, width int, height int, durationMs int64, uploadIdentity ...string) (*model.Resource, error) {
	return s.ImportResourceURLContext(context.Background(), userID, rawURL, kind, width, height, durationMs, uploadIdentity...)
}

func (s *Service) ImportResourceURLContext(ctx context.Context, userID string, rawURL string, kind string, width int, height int, durationMs int64, uploadIdentity ...string) (*model.Resource, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	uploadKey := normalizedResourceUploadKey(uploadIdentity)
	existing, err := s.resourceForUploadKey(userID, uploadKey)
	if err != nil {
		return nil, err
	}
	if existing != nil && existing.Status == model.ResourceStatusPending {
		return nil, resourceUploadInProgress()
	}
	if existing != nil && existing.Status == model.ResourceStatusReady {
		probeKind, probeMime, probeSize, ok, probeErr := probeRemoteResourceIdentityWithContext(ctx, rawURL)
		if probeErr != nil {
			return nil, probeErr
		}
		if ok {
			checkSize := probeSize
			if checkSize < 0 {
				checkSize = existing.Size
			}
			if idErr := validateResourceUploadIdentity(existing, probeKind, probeMime, checkSize); idErr != nil {
				return nil, idErr
			}
			return existing, nil
		}
	}
	policy, err := s.RuntimePolicy()
	if err != nil {
		return nil, err
	}
	uploadLimitBytes := megabytes(policy.Resource.ResourceUploadMB)
	maxDownloadBytes := uploadLimitBytes
	var storedLimit int64
	clampedByStorage := false
	// 下载前先预检剩余存储空间，防止无配额账号并发拉取远程大文件打满磁盘/带宽。
	if existing == nil {
		var limitErr error
		storedLimit, limitErr = s.storedFileLimit(userID, policy)
		if limitErr != nil {
			return nil, limitErr
		}
		storedBytes, storedErr := s.repo.UserStoredFileBytes(userID)
		if storedErr != nil {
			return nil, storedErr
		}
		reservedBytes, resErr := s.repo.UserPendingUploadReservationBytes(userID)
		if resErr != nil {
			return nil, resErr
		}
		remainingCapacity := storedLimit - storedBytes - reservedBytes - s.pendingStorageBytes(userID)
		if remainingCapacity <= 0 {
			return nil, StorageCapacityExceeded(fmt.Sprintf("账号资源和会话附件已达到 %s 上限，请清理素材或购买存储空间", formatStorageLimit(storedLimit)))
		}
		if remainingCapacity < maxDownloadBytes {
			maxDownloadBytes = remainingCapacity
			clampedByStorage = true
		}
	}
	tempPath, fileName, _, size, err := downloadRemoteResourceToTempFileWithContext(ctx, s.mediaStagingDir(), rawURL, maxDownloadBytes+1)
	if err != nil {
		if errors.Is(err, errRemoteResourceSizeExceeded) {
			if clampedByStorage {
				return nil, StorageCapacityExceeded(fmt.Sprintf("账号资源和会话附件已达到 %s 上限，请清理素材或购买存储空间", formatStorageLimit(storedLimit)))
			}
			return nil, BadAuthRequest(fmt.Sprintf("远程资源必须小于 %s", formatStorageLimit(uploadLimitBytes)))
		}
		return nil, err
	}
	defer os.Remove(tempPath)
	return s.storeFetchedResourceFile(ctx, userID, existing, uploadKey, fileName, tempPath, size, width, height, durationMs)
}

func (s *Service) storeFetchedResourceFile(ctx context.Context, userID string, existing *model.Resource, uploadKey *string, fileName string, tempPath string, size int64, width int, height int, durationMs int64) (*model.Resource, error) {
	file, err := os.Open(tempPath)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	mimeType, err := detectUploadedMimeType(file)
	if err != nil {
		return nil, err
	}
	kind := uploadedResourceKind(mimeType)
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if existing != nil {
		return s.retryStoredResourceWithPurposeContext(ctx, userID, existing, UploadPurposeResource, kind, mimeType, size, durationMs, file)
	}
	quotaID, err := s.reserveUserUploadQuota(userID, size)
	if err != nil {
		return nil, err
	}
	resource, stored, err := s.storeResourceContext(ctx, userID, kind, fileName, mimeType, size, width, height, durationMs, file, uploadKey, false, quotaID)
	if err != nil || !stored {
		s.releaseUserUploadQuota(userID, quotaID)
	}
	return resource, err
}

// storeFetchedResource 保存服务端已取得的字节（远程导入、姿势库选用），
// 与普通上传共用媒体探测、上传幂等键和每日上传额度。
func (s *Service) storeFetchedResource(userID string, existing *model.Resource, uploadKey *string, fileName string, data []byte, width int, height int, durationMs int64) (*model.Resource, error) {
	mimeType, err := detectUploadedMimeType(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	kind := uploadedResourceKind(mimeType)
	size := int64(len(data))
	if existing != nil {
		return s.retryStoredResource(userID, existing, kind, mimeType, size, bytes.NewReader(data))
	}
	quotaID, err := s.reserveUserUploadQuota(userID, size)
	if err != nil {
		return nil, err
	}
	resource, stored, err := s.storeResource(userID, kind, fileName, mimeType, size, width, height, durationMs, bytes.NewReader(data), uploadKey, false, quotaID)
	if err != nil || !stored {
		s.releaseUserUploadQuota(userID, quotaID)
	}
	return resource, err
}

func normalizedResourceUploadKey(values []string) *string {
	if len(values) == 0 || strings.TrimSpace(values[0]) == "" {
		return nil
	}
	digest := sha256.Sum256([]byte(strings.TrimSpace(values[0])))
	value := hex.EncodeToString(digest[:])
	return &value
}

func (s *Service) resourceForUploadKey(userID string, uploadKey *string) (*model.Resource, error) {
	if uploadKey == nil {
		return nil, nil
	}
	resource, err := s.repo.ResourceByUploadKey(userID, *uploadKey)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return resource, err
}

func resourceUploadInProgress() *AppError {
	err := NewAppError(http.StatusConflict, repository.ErrUploadInProgress.Error())
	err.Retryable = true
	return err
}

func (s *Service) OpenResource(userID string, id string) (*model.Resource, io.ReadCloser, error) {
	return s.OpenResourceContext(context.Background(), userID, id)
}

func (s *Service) OpenResourceContext(ctx context.Context, userID string, id string) (*model.Resource, io.ReadCloser, error) {
	stream, err := s.OpenResourceRangeContext(ctx, userID, id, "")
	if err != nil {
		return nil, nil, err
	}
	return stream.Resource, stream.Body, nil
}

func (s *Service) OpenResourceRange(userID string, id string, rangeHeader string) (*ResourceStream, error) {
	return s.OpenResourceRangeContext(context.Background(), userID, id, rangeHeader)
}

func (s *Service) OpenResourceRangeContext(ctx context.Context, userID string, id string, rangeHeader string) (*ResourceStream, error) {
	resource, err := s.repo.ResourceForUser(userID, id)
	if err != nil {
		return nil, err
	}
	return s.openResourceRangeContext(ctx, userID, resource, rangeHeader)
}

func (s *Service) openResourceRange(userID string, resource *model.Resource, rangeHeader string) (*ResourceStream, error) {
	return s.openResourceRangeContext(context.Background(), userID, resource, rangeHeader)
}

func (s *Service) openResourceRangeContext(ctx context.Context, userID string, resource *model.Resource, rangeHeader string) (*ResourceStream, error) {
	if resource.Status != model.ResourceStatusReady {
		return nil, BadAuthRequest("资源尚未上传完成")
	}
	if resource.Provider == "local" {
		body, err := os.Open(s.resourceObjectPath(resource.ObjectKey))
		if err != nil {
			return nil, err
		}
		return &ResourceStream{Resource: resource, Body: body, StatusCode: http.StatusOK, ContentLength: resource.Size, AcceptRanges: "bytes"}, nil
	}
	setting, err := s.ossSettingForResource(userID, resource)
	if err != nil {
		return nil, err
	}
	if setting.AccessKeyID == "" || setting.AccessKeySecret == "" {
		return nil, errors.New("对象存储访问密钥不可用")
	}
	setting.Provider = firstNonEmpty(resource.Provider, setting.Provider)
	setting.Endpoint = firstNonEmpty(resource.Endpoint, setting.Endpoint)
	setting.Bucket = firstNonEmpty(resource.Bucket, setting.Bucket)
	setting = s.storageSettingWithRuntimePolicy(setting)
	var stream *ossObjectStream
	if ctx != nil && ctx != context.Background() {
		stream, err = getOriginOSSObjectRangeContext(ctx, setting, resource.ObjectKey, normalizeSingleByteRange(rangeHeader))
	} else {
		stream, err = getOriginOSSObjectRange(setting, resource.ObjectKey, normalizeSingleByteRange(rangeHeader))
	}
	if err != nil {
		return nil, err
	}
	return &ResourceStream{Resource: resource, Body: stream.Body, ETag: stream.ETag, StatusCode: stream.StatusCode, ContentLength: stream.ContentLength, ContentRange: stream.ContentRange, AcceptRanges: stream.AcceptRanges}, nil
}

func (s *Service) storeResourceContext(ctx context.Context, userID string, kind string, fileName string, mimeType string, size int64, width int, height int, durationMs int64, body io.Reader, uploadKey *string, forceLocal bool, reservationIDs ...string) (*model.Resource, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	return s.storeResourceWithWriter(userID, kind, fileName, mimeType, size, width, height, durationMs, body, uploadKey, forceLocal, func(resource *model.Resource, name string, r io.Reader) (string, error) {
		return s.storeResourceObjectContext(ctx, resource, name, r)
	}, reservationIDs...)
}

func (s *Service) storeResource(userID string, kind string, fileName string, mimeType string, size int64, width int, height int, durationMs int64, body io.Reader, uploadKey *string, forceLocal bool, reservationIDs ...string) (*model.Resource, bool, error) {
	return s.storeResourceWithWriter(userID, kind, fileName, mimeType, size, width, height, durationMs, body, uploadKey, forceLocal, s.storeResourceObject, reservationIDs...)
}

// Preserve the storage boundary so callers can distinguish upload failures from database failures.
type resourceObjectWriteError struct {
	provider string
	err      error
}

func (e *resourceObjectWriteError) Error() string { return e.err.Error() }
func (e *resourceObjectWriteError) Unwrap() error { return e.err }

func (s *Service) storeResourceWithWriter(userID string, kind string, fileName string, mimeType string, size int64, width int, height int, durationMs int64, body io.Reader, uploadKey *string, forceLocal bool, writeObject func(*model.Resource, string, io.Reader) (string, error), reservationIDs ...string) (*model.Resource, bool, error) {
	reservationID := ""
	if len(reservationIDs) > 0 {
		reservationID = reservationIDs[0]
	}
	// Live2D is reserved for the administrator's validated local import path.
	if !(forceLocal && (kind == "live2d" || kind == "agent-avatar-bundle")) {
		kind = normalizeResourceKind(kind, mimeType)
	}
	if existing, err := s.resourceForUploadKey(userID, uploadKey); err != nil {
		return nil, false, err
	} else if existing != nil {
		if existing.Status == model.ResourceStatusReady {
			if err := validateResourceUploadIdentity(existing, kind, mimeType, size); err != nil {
				return nil, false, err
			}
			return existing, false, nil
		}
		return nil, false, resourceUploadInProgress()
	}
	var err error
	// 上传方携带的宽高可能只是画布预览尺寸，图片一律以实际字节解码结果为准。
	if kind == "image" {
		width, height, body, err = probeImageDimensions(body)
		if err != nil {
			return nil, false, err
		}
	}
	now := time.Now()
	var setting ossSettingValue
	var storageSettingID string
	var useOSS bool
	if !forceLocal {
		setting, storageSettingID, useOSS, err = s.activeResourceOSSSetting(userID)
		if err != nil {
			return nil, false, err
		}
	}
	provider := "local"
	objectKey := localObjectKey(userID, kind, fileName, mimeType, now)
	resource := model.Resource{ID: newID(), UserID: userID, Kind: kind, Status: model.ResourceStatusPending, Provider: provider, ObjectKey: objectKey, MimeType: mimeType, Size: size, Width: width, Height: height, DurationMs: durationMs, UploadKey: uploadKey, CreatedAt: now, UpdatedAt: now}
	if useOSS {
		provider = setting.Provider
		objectKey = ossObjectKey(setting, userID, kind, fileName, mimeType, now)
		resource.Provider = provider
		resource.Endpoint = setting.Endpoint
		resource.Bucket = setting.Bucket
		resource.StorageSettingID = storageSettingID
		resource.ObjectKey = objectKey
	}
	if err := s.repo.CreateResource(&resource); err != nil {
		if existing, lookupErr := s.resourceForUploadKey(userID, uploadKey); lookupErr == nil && existing != nil {
			if existing.Status == model.ResourceStatusReady {
				if err := validateResourceUploadIdentity(existing, kind, mimeType, size); err != nil {
					return nil, false, err
				}
				return existing, false, nil
			}
			return nil, false, resourceUploadInProgress()
		}
		return nil, false, err
	}
	var etag string
	etag, err = writeObject(&resource, fileName, body)
	resource.UpdatedAt = time.Now()
	if err != nil {
		err = &resourceObjectWriteError{provider: resource.Provider, err: err}
		resource.Status = model.ResourceStatusFailed
		resource.Error = err.Error()
		if saveErr := s.repo.SaveResource(&resource); saveErr != nil {
			return nil, true, errors.Join(err, fmt.Errorf("记录资源失败状态失败：%w", saveErr))
		}
		return nil, true, err
	}
	resource.Status = model.ResourceStatusReady
	resource.ETag = etag
	if err := s.saveResourceWithinStorageLimit(&resource, reservationID); err != nil {
		cleanupErr := s.deleteStoredResourceObject(userID, &resource)
		if cleanupErr == nil {
			if deleteErr := s.repo.DeleteResource(userID, resource.ID); deleteErr != nil {
				return nil, true, errors.Join(err, fmt.Errorf("清理资源记录失败：%w", deleteErr))
			}
			return nil, true, fmt.Errorf("保存资源就绪状态失败：%w", err)
		}

		resource.Status = model.ResourceStatusFailed
		resource.Error = fmt.Sprintf("保存资源就绪状态失败，物理对象清理失败：%v", cleanupErr)
		statusErr := s.repo.SaveResource(&resource)
		if statusErr != nil {
			return nil, true, errors.Join(err, cleanupErr, fmt.Errorf("记录资源失败状态失败：%w", statusErr))
		}
		return nil, true, errors.Join(err, fmt.Errorf("清理已上传资源对象失败：%w", cleanupErr))
	}
	s.invalidateStorageStatus(userID)
	s.recordActivity(userID, "resource", 1)
	s.maybeStartPlaybackTranscode(&resource)
	return &resource, true, nil
}

func writeLocalResourceObject(filePath string, body io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(filePath), 0o750); err != nil {
		return err
	}
	file, err := os.OpenFile(filePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(file, body)
	closeErr := file.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

// storeResourceObject writes to the configured origin. When object storage is
// enabled, a failed origin write must fail the resource instead of silently
// changing its storage location to local disk.
func (s *Service) storeResourceObject(resource *model.Resource, fileName string, body io.Reader) (string, error) {
	return s.storeResourceObjectContext(context.Background(), resource, fileName, body)
}

func (s *Service) storeResourceObjectContext(ctx context.Context, resource *model.Resource, fileName string, body io.Reader) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if resource == nil {
		return "", errors.New("资源不存在")
	}
	if resource.Provider == "local" {
		return "", writeLocalResourceObject(filepath.Join(s.dataDir, "resources", filepath.FromSlash(resource.ObjectKey)), body)
	}
	setting, settingErr := s.ossSettingForResource(resource.UserID, resource)
	if settingErr != nil {
		return "", settingErr
	}
	setting = s.storageSettingWithRuntimePolicy(setting)
	if resource.Size >= (6 << 20) {
		return putMediaObjectContext(ctx, setting, resource.ObjectKey, resource.MimeType, resource.Size, body)
	}
	return putOSSObjectContext(ctx, setting, resource.ObjectKey, resource.MimeType, resource.Size, body)
}

func (s *Service) retryStoredResource(userID string, resource *model.Resource, kind string, mimeType string, size int64, body io.Reader) (*model.Resource, error) {
	return s.retryStoredResourceWithPurpose(userID, resource, UploadPurposeResource, kind, mimeType, size, 0, body)
}

func (s *Service) retryStoredResourceWithPurpose(userID string, resource *model.Resource, purpose string, kind string, mimeType string, size int64, durationMs int64, body io.Reader) (*model.Resource, error) {
	return s.retryStoredResourceWithPurposeContext(context.Background(), userID, resource, purpose, kind, mimeType, size, durationMs, body)
}

func (s *Service) retryStoredResourceWithPurposeContext(ctx context.Context, userID string, resource *model.Resource, purpose string, kind string, mimeType string, size int64, durationMs int64, body io.Reader) (*model.Resource, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if resource == nil {
		return nil, errors.New("资源不存在")
	}
	if resource.Status != model.ResourceStatusFailed && resource.Status != model.ResourceStatusReady {
		return nil, resourceUploadInProgress()
	}
	kind = normalizeResourceKind(kind, mimeType)
	if err := validateResourceUploadIdentity(resource, kind, mimeType, size); err != nil {
		return nil, err
	}
	if resource.Status == model.ResourceStatusReady {
		return resource, nil
	}
	claimed, err := s.repo.ClaimFailedResourceUpload(userID, resource.ID)
	if err != nil {
		return nil, err
	}
	if !claimed {
		latest, latestErr := s.repo.ResourceForUser(userID, resource.ID)
		if latestErr == nil && latest.Status == model.ResourceStatusReady {
			if err := validateResourceUploadIdentity(latest, kind, mimeType, size); err != nil {
				return nil, err
			}
			return latest, nil
		}
		return nil, resourceUploadInProgress()
	}
	resource.Status = model.ResourceStatusPending
	resource.Error = ""
	resource.UpdatedAt = time.Now()
	day, err := s.reserveRetryUploadQuotaWithPurpose(userID, size, purpose)
	if err != nil {
		resource.Status = model.ResourceStatusFailed
		resource.Error = err.Error()
		resource.UpdatedAt = time.Now()
		if saveErr := s.repo.SaveResource(resource); saveErr != nil {
			return nil, errors.Join(err, fmt.Errorf("恢复资源重试失败状态失败：%w", saveErr))
		}
		return nil, err
	}
	var etag string
	if kind == "image" {
		resource.Width, resource.Height, body, err = probeImageDimensions(body)
	}
	if err == nil {
		etag, err = s.storeResourceObjectContext(ctx, resource, "", body)
	}
	resource.UpdatedAt = time.Now()
	if err != nil {
		s.releaseRetryUploadQuota(userID, day, size)
		resource.Status = model.ResourceStatusFailed
		resource.Error = err.Error()
		if saveErr := s.repo.SaveResource(resource); saveErr != nil {
			return nil, errors.Join(err, fmt.Errorf("记录资源重试失败状态失败：%w", saveErr))
		}
		return nil, err
	}
	now := time.Now()
	resource.Status = model.ResourceStatusReady
	resource.ETag = etag
	if durationMs > 0 {
		resource.DurationMs = durationMs
	}
	resource.CreatedAt = now
	resource.UpdatedAt = now
	if err := s.saveResourceWithinStorageLimit(resource, ""); err != nil {
		s.releaseRetryUploadQuota(userID, day, size)
		cleanupErr := s.deleteStoredResourceObject(userID, resource)
		resource.Status = model.ResourceStatusFailed
		if cleanupErr != nil {
			resource.Error = fmt.Sprintf("保存资源重试就绪状态失败，物理对象清理失败：%v", cleanupErr)
		} else {
			resource.Error = "保存资源重试就绪状态失败"
		}
		if saveErr := s.repo.SaveResource(resource); saveErr != nil {
			return nil, errors.Join(err, cleanupErr, fmt.Errorf("记录资源重试失败状态失败：%w", saveErr))
		}
		if cleanupErr != nil {
			return nil, errors.Join(err, fmt.Errorf("清理已上传重试资源对象失败：%w", cleanupErr))
		}
		return nil, fmt.Errorf("保存资源重试就绪状态失败：%w", err)
	}
	s.invalidateStorageStatus(userID)
	s.recordActivity(userID, "resource", 1)
	s.maybeStartPlaybackTranscode(resource)
	return resource, nil
}

func probeLocalCommunityVideoDurationMs(file io.ReadSeeker, size int64) (int64, bool) {
	return probeLocalCommunityVideoDurationMsContext(context.Background(), file, size)
}

func probeLocalCommunityVideoDurationMsContext(ctx context.Context, file io.ReadSeeker, size int64) (int64, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ra, ok := file.(io.ReaderAt); ok {
		if durationMs, parsed := probeMP4DurationMs(ra, size); parsed {
			return durationMs, true
		}
	}
	if osFile, ok := file.(*os.File); ok && mediaProbeAvailable() {
		if info, err := probeMediaFile(ctx, osFile.Name()); err == nil && info.DurationMs > 0 {
			return info.DurationMs, true
		}
	}
	return 0, false
}

func validateResourceUploadIdentity(resource *model.Resource, kind, mimeType string, size int64) error {
	if resource.Size != size || resource.Kind != kind || resource.MimeType != mimeType {
		return NewAppError(http.StatusConflict, repository.ErrUploadIdentityConflict.Error())
	}
	return nil
}
