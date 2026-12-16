package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gabriel-vasile/mimetype"

	"yingce/backend/internal/model"
	"yingce/backend/internal/storage"
)

const (
	UploadPurposeResource           = "resource"
	UploadPurposeCommunityWorkVideo = "community_work_video"

	communityWorkMinVideoDurationMs = 30_000
	communityWorkMaxSessionsPerUser = 2
)

type UploadSessionSpec struct {
	Purpose         string
	CanvasProjectID string
	IsTeamWorkspace bool
	Kind            string
	FileName        string
	MimeType        string
	Size            int64
	DurationMs      int64
}

type DirectS3UploadInit struct {
	Plan             *storage.DirectS3UploadPlan
	StorageSettingID string
	Provider         string
	Endpoint         string
	Bucket           string
	ObjectKey        string
	MimeType         string
}

type DirectS3CompletedPart = storage.DirectS3CompletedPart

type DirectS3CompleteInput struct {
	FileName          string
	Kind              string
	MimeType          string
	Size              int64
	Width             int
	Height            int
	DurationMs        int64
	IdempotencyKey    string
	Purpose           string
	StorageSettingID  string
	Provider          string
	Endpoint          string
	Bucket            string
	ObjectKey         string
	Multipart         bool
	S3UploadID        string
	ExpectedPartCount int
	Parts             []DirectS3CompletedPart
}

func NormalizeUploadPurpose(raw string) (string, error) {
	switch strings.TrimSpace(raw) {
	case "", UploadPurposeResource:
		return UploadPurposeResource, nil
	case UploadPurposeCommunityWorkVideo:
		return UploadPurposeCommunityWorkVideo, nil
	default:
		return "", BadAuthRequest("无效的上传用途")
	}
}

func IsResourceObjectWriteError(err error) bool {
	var writeErr *resourceObjectWriteError
	return errors.As(err, &writeErr)
}

func (s *Service) ReserveUploadSessionWithSpec(userID, id string, spec UploadSessionSpec, expires time.Time, maxSessions int) error {
	purpose, err := NormalizeUploadPurpose(spec.Purpose)
	if err != nil {
		return err
	}
	policy, err := s.RuntimePolicy()
	if err != nil {
		return err
	}
	if !expires.After(time.Now()) || maxSessions <= 0 {
		return BadAuthRequest("上传会话参数无效")
	}
	if spec.Size <= 0 {
		return BadAuthRequest("上传文件不能为空")
	}

	var communityDailyLimit int64
	sessionLimit := maxSessions
	if purpose == UploadPurposeCommunityWorkVideo {
		if spec.IsTeamWorkspace {
			return BadAuthRequest("当前版本暂不支持发布团队画布")
		}
		if strings.TrimSpace(spec.Kind) != "video" {
			return BadAuthRequest("社区作品视频通道仅支持上传视频文件")
		}
		if spec.DurationMs < communityWorkMinVideoDurationMs {
			return BadAuthRequest("社区作品视频时长不能少于 30 秒")
		}
		projectID := strings.TrimSpace(spec.CanvasProjectID)
		if projectID == "" {
			return BadAuthRequest("请先选择要绑定的画布项目后再上传作品视频")
		}
		if _, projectErr := s.repo.CanvasProjectMetadataForUser(userID, projectID); projectErr != nil {
			return NotFound("画布不存在或无权访问")
		}
		hasActive, activeErr := s.repo.HasActiveCommunityWorkForCanvas(userID, projectID)
		if activeErr != nil {
			return activeErr
		}
		if hasActive {
			return BadAuthRequest("该画布已有审核中或已发布的社区作品，无需重复上传视频")
		}
		if spec.Size > megabytes(policy.Resource.CommunityWorkVideoUploadMB) {
			return BadAuthRequest(fmt.Sprintf("社区作品视频不能超过 %dMB", policy.Resource.CommunityWorkVideoUploadMB))
		}
		communityDailyLimit = megabytes(policy.Resource.CommunityWorkDailyUploadMB)
		sessionLimit = min(maxSessions, communityWorkMaxSessionsPerUser)
	} else {
		if spec.Size >= megabytes(policy.Resource.ResourceUploadMB) {
			return BadAuthRequest(fmt.Sprintf("单个上传文件必须小于 %dMB", policy.Resource.ResourceUploadMB))
		}
	}

	storedLimit, err := s.storedFileLimit(userID, policy)
	if err != nil {
		return err
	}
	err = s.repo.ReserveUploadSessionWithCommunityQuota(
		&model.UploadReservation{
			ID:        id,
			UserID:    userID,
			Size:      spec.Size,
			Day:       time.Now().UTC().Format("2006-01-02"),
			ExpiresAt: expires,
		},
		megabytes(policy.Resource.DailyUploadMB),
		storedLimit,
		sessionLimit,
		communityDailyLimit,
	)
	return uploadReservationError(err)
}

func (s *Service) TryInitDirectS3Upload(ctx context.Context, userID string, spec UploadSessionSpec, ttl time.Duration) (*DirectS3UploadInit, error) {
	setting, storageSettingID, useOSS, err := s.activeResourceOSSSetting(userID)
	if err != nil {
		return nil, err
	}
	if !useOSS || !storage.SupportsDirectS3Upload(setting) {
		return nil, nil
	}
	setting = s.storageSettingWithRuntimePolicy(setting)
	mimeType := strings.TrimSpace(spec.MimeType)
	if mimeType == "" {
		mimeType = fallbackMimeForKind(spec.Kind)
	}
	kind := normalizeResourceKind(spec.Kind, mimeType)
	objectKey := ossObjectKey(setting, userID, kind, spec.FileName, mimeType, time.Now())
	plan, err := storage.InitDirectS3Upload(ctx, setting, objectKey, mimeType, spec.Size, ttl)
	if err != nil {
		return nil, &resourceObjectWriteError{provider: setting.Provider, err: err}
	}
	return &DirectS3UploadInit{
		Plan:             plan,
		StorageSettingID: storageSettingID,
		Provider:         setting.Provider,
		Endpoint:         setting.Endpoint,
		Bucket:           setting.Bucket,
		ObjectKey:        objectKey,
		MimeType:         plan.ContentType,
	}, nil
}

func (s *Service) AbortDirectS3Upload(ctx context.Context, userID, storageSettingID, provider, endpoint, bucket, objectKey, uploadID string) error {
	if objectKey == "" {
		return nil
	}
	setting, err := s.ossSettingForResource(userID, &model.Resource{
		UserID:           userID,
		StorageSettingID: storageSettingID,
		Provider:         provider,
		Endpoint:         endpoint,
		Bucket:           bucket,
		ObjectKey:        objectKey,
	})
	if err != nil {
		return err
	}
	setting = s.storageSettingWithRuntimePolicy(setting)
	if uploadID == "" {
		// 单片直传没有 S3 UploadID：删除前先确认该对象未被已提交的 Resource 引用，避免误删正式素材。
		referenced, refErr := s.repo.HasActiveResourceForObjectKey(provider, endpoint, bucket, objectKey)
		if refErr != nil {
			return refErr
		}
		if referenced {
			return nil
		}
		return storage.DeleteS3Object(setting, objectKey)
	}
	return storage.AbortDirectS3Upload(ctx, setting, objectKey, uploadID)
}

func (s *Service) RecordDirectS3UploadSession(sess *model.DirectUploadSession) error {
	return s.repo.CreateDirectUploadSession(sess)
}

func (s *Service) ClearDirectS3UploadSession(id string) {
	if err := s.repo.DeleteDirectUploadSession(id); err != nil {
		log.Printf("clear direct-s3 upload session failed: id=%s err=%v", id, err)
	}
}

func (s *Service) AbortAndClearPersistedDirectS3Upload(ctx context.Context, userID, id string) error {
	sess, err := s.repo.DirectUploadSessionForUser(userID, id)
	if err != nil {
		return nil
	}
	uploadID := ""
	if sess.Multipart {
		uploadID = sess.S3UploadID
	}
	abortErr := s.AbortDirectS3Upload(ctx, sess.UserID, sess.StorageSettingID, sess.Provider, sess.Endpoint, sess.Bucket, sess.ObjectKey, uploadID)
	if abortErr == nil {
		s.ClearDirectS3UploadSession(sess.ID)
	}
	return abortErr
}

func (s *Service) cleanupExpiredDirectS3UploadSessions(ctx context.Context) {
	now := time.Now()
	sessions, err := s.repo.ExpiredDirectUploadSessions(now, 50)
	if err != nil {
		log.Printf("expired direct-s3 upload session query failed: %v", err)
		return
	}
	for _, sess := range sessions {
		if ctx.Err() != nil {
			return
		}
		uploadID := ""
		if sess.Multipart {
			uploadID = sess.S3UploadID
		}
		abortCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		abortErr := s.AbortDirectS3Upload(abortCtx, sess.UserID, sess.StorageSettingID, sess.Provider, sess.Endpoint, sess.Bucket, sess.ObjectKey, uploadID)
		cancel()
		if abortErr != nil && now.Sub(sess.ExpiresAt) < 24*time.Hour {
			log.Printf("cleanup expired direct-s3 session failed (will retry): id=%s key=%s err=%v", sess.ID, sess.ObjectKey, abortErr)
			continue
		}
		if abortErr != nil {
			log.Printf("dropping stale expired direct-s3 session after 24h retries: id=%s key=%s err=%v", sess.ID, sess.ObjectKey, abortErr)
		}
		s.ClearDirectS3UploadSession(sess.ID)
		_ = s.ReleaseChunkUploadSession(sess.UserID, sess.ID)
	}
}

func (s *Service) CompleteDirectS3ResourceUpload(ctx context.Context, userID, reservationID string, input DirectS3CompleteInput) (*model.Resource, error) {
	if reservationID == "" {
		return nil, BadAuthRequest("上传会话不存在")
	}
	clearSession := false
	defer func() {
		if clearSession {
			s.ClearDirectS3UploadSession(reservationID)
		}
		if err := s.ReleaseChunkUploadSession(userID, reservationID); err != nil {
			log.Printf("release direct upload session failed: %v", err)
		}
	}()

	if input.Size <= 0 || strings.TrimSpace(input.ObjectKey) == "" {
		clearSession = true
		return nil, BadAuthRequest("上传会话参数无效")
	}
	setting, err := s.ossSettingForResource(userID, &model.Resource{
		UserID:           userID,
		StorageSettingID: input.StorageSettingID,
		Provider:         input.Provider,
		Endpoint:         input.Endpoint,
		Bucket:           input.Bucket,
		ObjectKey:        input.ObjectKey,
	})
	if err != nil {
		// 保留持久化会话记录，待配置恢复后由过期清理任务回收可能残留的 S3 对象/分片。
		return nil, err
	}
	setting = s.storageSettingWithRuntimePolicy(setting)

	cleanupObject := func() {
		if delErr := storage.DeleteS3Object(setting, input.ObjectKey); delErr != nil {
			log.Printf("cleanup invalid direct-s3 object failed: key=%s err=%v", input.ObjectKey, delErr)
			return
		}
		clearSession = true
	}

	var etag string
	if input.Multipart {
		completedETag, compErr := storage.CompleteDirectS3Upload(ctx, setting, input.ObjectKey, input.S3UploadID, input.ExpectedPartCount, input.Parts)
		if compErr != nil {
			if abortErr := storage.AbortDirectS3Upload(context.WithoutCancel(ctx), setting, input.ObjectKey, input.S3UploadID); abortErr == nil {
				clearSession = true
			}
			return nil, &resourceObjectWriteError{provider: input.Provider, err: compErr}
		}
		etag = completedETag
	}

	actualSize, headETag, headErr := storage.HeadS3Object(ctx, setting, input.ObjectKey)
	if headErr != nil {
		cleanupObject()
		return nil, &resourceObjectWriteError{provider: input.Provider, err: headErr}
	}
	if etag == "" {
		etag = headETag
	}
	if actualSize != input.Size {
		cleanupObject()
		return nil, BadAuthRequest("上传文件大小与声明不一致，请重新上传")
	}

	prefix, sniffErr := storage.ReadS3ObjectPrefix(ctx, setting, input.ObjectKey, 512)
	if sniffErr != nil {
		cleanupObject()
		return nil, &resourceObjectWriteError{provider: input.Provider, err: sniffErr}
	}
	mimeType := strings.TrimSpace(strings.Split(mimetype.Detect(prefix).String(), ";")[0])
	if (mimeType == "" || mimeType == "application/octet-stream") && strings.TrimSpace(input.MimeType) != "" {
		mimeType = strings.TrimSpace(strings.Split(input.MimeType, ";")[0])
	}
	kind := uploadedResourceKind(mimeType)
	if input.Purpose == UploadPurposeCommunityWorkVideo && kind != "video" {
		cleanupObject()
		return nil, BadAuthRequest("社区作品视频文件格式无效，请上传有效视频")
	}

	uploadKey := normalizedResourceUploadKey([]string{input.IdempotencyKey})
	existing, lookupErr := s.resourceForUploadKey(userID, uploadKey)
	if lookupErr != nil {
		cleanupObject()
		return nil, lookupErr
	}

	now := time.Now()
	resource := model.Resource{
		ID:               newID(),
		UserID:           userID,
		Kind:             kind,
		Status:           model.ResourceStatusReady,
		Provider:         input.Provider,
		Endpoint:         input.Endpoint,
		Bucket:           input.Bucket,
		StorageSettingID: input.StorageSettingID,
		ObjectKey:        input.ObjectKey,
		MimeType:         mimeType,
		Size:             input.Size,
		Width:            input.Width,
		Height:           input.Height,
		DurationMs:       input.DurationMs,
		ETag:             etag,
		UploadKey:        uploadKey,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	var supersededObjectKey string
	if existing != nil {
		if existing.Status == model.ResourceStatusPending {
			cleanupObject()
			return nil, resourceUploadInProgress()
		}
		if idErr := validateResourceUploadIdentity(existing, kind, mimeType, input.Size); idErr != nil {
			cleanupObject()
			return nil, idErr
		}
		if existing.Status == model.ResourceStatusReady {
			cleanupObject()
			return existing, nil
		}
		// 原子认领历史失败记录（failed -> pending），防止并发 /complete 同时覆盖并产生孤儿对象。
		claimed, claimErr := s.repo.ClaimFailedResourceUpload(userID, existing.ID)
		if claimErr != nil {
			cleanupObject()
			return nil, claimErr
		}
		if !claimed {
			cleanupObject()
			return nil, resourceUploadInProgress()
		}
		// 复用历史失败记录的 ID 与 upload_key，但 CreatedAt 使用本次完成时间，确保当日社区视频配额准确计入。
		if existing.ObjectKey != "" && existing.ObjectKey != input.ObjectKey {
			supersededObjectKey = existing.ObjectKey
		}
		resource.ID = existing.ID
		resource.CreatedAt = now
		resource.Error = ""
	}
	if err := s.saveResourceWithinStorageLimit(&resource, reservationID); err != nil {
		if existing != nil && existing.Status == model.ResourceStatusFailed {
			existing.Status = model.ResourceStatusFailed
			existing.Error = err.Error()
			existing.UpdatedAt = time.Now()
			_ = s.repo.SaveResource(existing)
		}
		if raced, raceErr := s.resourceForUploadKey(userID, uploadKey); raceErr == nil && raced != nil && raced.Status == model.ResourceStatusReady {
			if idErr := validateResourceUploadIdentity(raced, kind, mimeType, input.Size); idErr == nil {
				cleanupObject()
				return raced, nil
			}
		}
		cleanupObject()
		return nil, err
	}
	clearSession = true
	if supersededObjectKey != "" {
		if delErr := storage.DeleteS3Object(setting, supersededObjectKey); delErr != nil {
			log.Printf("cleanup superseded failed direct-s3 object failed: key=%s err=%v", supersededObjectKey, delErr)
		}
	}
	s.recordActivity(userID, "resource", 1)
	s.maybeStartPlaybackTranscode(&resource)
	return &resource, nil
}

func fallbackMimeForKind(kind string) string {
	switch strings.TrimSpace(kind) {
	case "video":
		return "video/mp4"
	case "image":
		return "image/png"
	case "audio":
		return "audio/mpeg"
	default:
		return "application/octet-stream"
	}
}

func StorageWriteFailureError(err error) *AppError {
	appErr := NewAppError(http.StatusBadGateway, "文件写入对象存储失败或超时，请稍后重试；若文件较大建议适当压缩后上传")
	appErr.Retryable = true
	appErr.Cause = err
	return appErr
}
