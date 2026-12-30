package app

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gabriel-vasile/mimetype"
	"gorm.io/gorm"

	"yingce/backend/internal/assets"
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
	IdempotencyKey  string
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
	FileName                string
	Kind                    string
	MimeType                string
	Size                    int64
	Width                   int
	Height                  int
	DurationMs              int64
	IdempotencyKey          string
	Purpose                 string
	StorageSettingID        string
	Provider                string
	Endpoint                string
	Bucket                  string
	ObjectKey               string
	Multipart               bool
	S3UploadID              string
	ExpectedPartCount       int
	Parts                   []DirectS3CompletedPart
	RequirePersistedSession bool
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
		normalizedResourceUploadKey([]string{spec.IdempotencyKey}),
	)
	return uploadReservationError(err)
}

func normalizeDirectUploadMimeType(raw string) string {
	return strings.ToLower(strings.TrimSpace(strings.Split(raw, ";")[0]))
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
	mimeType := normalizeDirectUploadMimeType(spec.MimeType)
	if mimeType == "" {
		mimeType = fallbackMimeForKind(spec.Kind)
	}
	kind := normalizeResourceKind(spec.Kind, mimeType)
	presignMimeType := mimeType
	if !assets.InlineMediaType(presignMimeType) {
		presignMimeType = "application/octet-stream"
	}
	objectKey := ossObjectKey(setting, userID, kind, spec.FileName, mimeType, time.Now())
	plan, err := storage.InitDirectS3Upload(ctx, setting, objectKey, presignMimeType, spec.Size, ttl)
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
	if uploadID != "" {
		if abortErr := storage.AbortDirectS3Upload(ctx, setting, objectKey, uploadID); abortErr != nil && !storage.IsNoSuchUploadError(abortErr) {
			return abortErr
		}
	}
	// 无论单片直传还是分片直传（包含已完成合并后出现 NoSuchUpload 的残留对象），
	// 删除前先确认该对象未被已提交的 Resource 引用，避免误删正式素材。
	referenced, refErr := s.repo.HasActiveResourceForObjectKey(provider, endpoint, bucket, objectKey)
	if refErr != nil {
		return refErr
	}
	if referenced {
		return nil
	}
	return storage.DeleteS3ObjectContext(ctx, setting, objectKey)
}

func (s *Service) RecordDirectS3UploadSession(sess *model.DirectUploadSession) error {
	return s.repo.CreateDirectUploadSession(sess)
}

func (s *Service) DirectS3UploadSession(userID, id string) (*model.DirectUploadSession, error) {
	return s.repo.DirectUploadSessionForUser(userID, id)
}

func (s *Service) ReadyResourceByUploadKey(userID, idempotencyKey string) (*model.Resource, error) {
	uploadKey := normalizedResourceUploadKey([]string{idempotencyKey})
	if uploadKey == nil {
		return nil, nil
	}
	existing, err := s.resourceForUploadKey(userID, uploadKey)
	if err != nil || existing == nil || existing.Status != model.ResourceStatusReady {
		return nil, err
	}
	return existing, nil
}

func (s *Service) ClearDirectS3UploadSession(id string) {
	if err := s.repo.DeleteDirectUploadSession(id); err != nil {
		log.Printf("clear direct-s3 upload session failed: id=%s err=%v", id, err)
	}
}

func (s *Service) AbortAndClearPersistedDirectS3Upload(ctx context.Context, userID, id string) error {
	if id == "" {
		return nil
	}
	unlockLocal := s.directUploadCompleteMu.Lock(id)
	defer unlockLocal()
	if s.coordinator != nil && s.coordinator.HasRedis() {
		releaseCoord, acquired, coordErr := s.coordinator.Acquire(ctx, "direct-upload:complete:"+id, 1, 2*time.Minute)
		if coordErr != nil {
			return WrapAppError(http.StatusServiceUnavailable, "上传协调服务暂时不可用，请稍后重试", coordErr)
		}
		if !acquired {
			return resourceUploadInProgress()
		}
		defer releaseCoord()
	}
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

// ConsumeDirectUploadFallback 校验并原子中止一条属于该用户且用途匹配的未过期直传会话，
// 释放对应的对象存储残留与 upload_reservations 配额预留。
// 仅当被中止的会话创建于当前 UTC 自然日时返回 true，允许客户端在直传失败降级到
// server-chunks 时免除社区作品视频日次数/突发限流的重复扣减。
func (s *Service) ConsumeDirectUploadFallback(ctx context.Context, userID, uploadID, expectedPurpose string) bool {
	uploadID = strings.TrimSpace(uploadID)
	if uploadID == "" || strings.TrimSpace(userID) == "" {
		return false
	}
	unlockLocal := s.directUploadCompleteMu.Lock(uploadID)
	defer unlockLocal()
	if s.coordinator != nil && s.coordinator.HasRedis() {
		releaseCoord, acquired, coordErr := s.coordinator.Acquire(ctx, "direct-upload:complete:"+uploadID, 1, 2*time.Minute)
		if coordErr != nil || !acquired {
			return false
		}
		defer releaseCoord()
	}
	sess, err := s.repo.DirectUploadSessionForUser(userID, uploadID)
	if err != nil || sess == nil {
		return false
	}
	now := time.Now()
	if now.After(sess.ExpiresAt) {
		return false
	}
	if expectedPurpose != "" && sess.Purpose != expectedPurpose {
		return false
	}
	// 严禁复用到跨自然日（UTC）的直传会话回退免扣当日社区作品上传额度与突发限流，但仍须释放预留避免泄漏并发槽位。
	sameUTCDay := sess.CreatedAt.UTC().Format("2006-01-02") == now.UTC().Format("2006-01-02")
	uploadIDToAbort := ""
	if sess.Multipart {
		uploadIDToAbort = sess.S3UploadID
	}
	if abortErr := s.AbortDirectS3Upload(ctx, sess.UserID, sess.StorageSettingID, sess.Provider, sess.Endpoint, sess.Bucket, sess.ObjectKey, uploadIDToAbort); abortErr != nil {
		log.Printf("abort direct upload during fallback failed (preserving session for cleanup retry): id=%s err=%v", sess.ID, abortErr)
		return false
	}
	s.ClearDirectS3UploadSession(sess.ID)
	_ = s.ReleaseChunkUploadSession(userID, sess.ID)
	return sameUTCDay
}

func directUploadCleanupBackoff(attempts int) time.Duration {
	delay := time.Minute
	for i := 1; i < attempts && delay < 2*time.Hour; i++ {
		delay *= 2
	}
	if delay > 2*time.Hour {
		return 2 * time.Hour
	}
	return delay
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
		func(sess model.DirectUploadSession) {
			unlockLocal := s.directUploadCompleteMu.Lock(sess.ID)
			defer unlockLocal()
			if s.coordinator != nil && s.coordinator.HasRedis() {
				releaseCoord, acquired, coordErr := s.coordinator.Acquire(ctx, "direct-upload:complete:"+sess.ID, 1, 2*time.Minute)
				if coordErr != nil || !acquired {
					return
				}
				defer releaseCoord()
			}
			// 拿锁后复检会话仍存在，防止刚好被其他实例完成提交后误删对象。
			fresh, lookupErr := s.repo.DirectUploadSessionForUser(sess.UserID, sess.ID)
			if lookupErr != nil || fresh == nil {
				return
			}
			uploadID := ""
			if fresh.Multipart {
				uploadID = fresh.S3UploadID
			}
			abortCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			abortErr := s.AbortDirectS3Upload(abortCtx, fresh.UserID, fresh.StorageSettingID, fresh.Provider, fresh.Endpoint, fresh.Bucket, fresh.ObjectKey, uploadID)
			cancel()
			if abortErr != nil && now.Sub(fresh.ExpiresAt) < 24*time.Hour {
				attempts := fresh.CleanupAttempts + 1
				nextAttempt := now.Add(directUploadCleanupBackoff(attempts))
				_ = s.repo.DeferDirectUploadSessionCleanup(fresh.ID, attempts, nextAttempt)
				log.Printf("cleanup expired direct-s3 session failed (will retry at %s): id=%s key=%s err=%v", nextAttempt.Format(time.RFC3339), fresh.ID, fresh.ObjectKey, abortErr)
				return
			}
			if abortErr != nil {
				log.Printf("dropping stale expired direct-s3 session after 24h retries: id=%s key=%s err=%v", fresh.ID, fresh.ObjectKey, abortErr)
			}
			s.ClearDirectS3UploadSession(fresh.ID)
			_ = s.ReleaseChunkUploadSession(fresh.UserID, fresh.ID)
		}(sess)
	}
}

func (s *Service) CompleteDirectS3ResourceUpload(ctx context.Context, userID, reservationID string, input DirectS3CompleteInput) (*model.Resource, error) {
	if reservationID == "" {
		return nil, BadAuthRequest("上传会话不存在")
	}
	unlockLocal := s.directUploadCompleteMu.Lock(reservationID)
	defer unlockLocal()
	var leaseLost atomic.Bool
	if s.coordinator != nil && s.coordinator.HasRedis() {
		const completeLeaseTTL = 2 * time.Minute
		lease, acquired, coordErr := s.coordinator.AcquireLease(ctx, "direct-upload:complete:"+reservationID, 1, completeLeaseTTL)
		if coordErr != nil {
			return nil, WrapAppError(http.StatusServiceUnavailable, "上传确认协调服务暂时不可用，请稍后重试", coordErr)
		}
		if !acquired {
			return nil, resourceUploadInProgress()
		}
		var completeCancel context.CancelFunc
		ctx, completeCancel = context.WithCancel(ctx)
		done := make(chan struct{})
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-done:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					renewCtx, renewCancel := context.WithTimeout(ctx, 5*time.Second)
					err := lease.Renew(renewCtx)
					renewCancel()
					if err != nil {
						leaseLost.Store(true)
						completeCancel()
						return
					}
				}
			}
		}()
		defer func() {
			completeCancel()
			close(done)
			<-stopped
			lease.Release()
		}()
	}
	if input.RequirePersistedSession {
		// 拿锁后复查持久化直传会话仍存在，防止并发 /complete、DELETE 或回退清理竞态重复绑定同一 S3 ObjectKey。
		fresh, lookupErr := s.repo.DirectUploadSessionForUser(userID, reservationID)
		if lookupErr != nil {
			if !errors.Is(lookupErr, gorm.ErrRecordNotFound) {
				return nil, lookupErr
			}
			fresh = nil
		}
		if fresh == nil {
			if uploadKey := normalizedResourceUploadKey([]string{input.IdempotencyKey}); uploadKey != nil {
				if existing, err := s.resourceForUploadKey(userID, uploadKey); err == nil && existing != nil && existing.Status == model.ResourceStatusReady {
					return existing, nil
				}
			}
			return nil, BadAuthRequest("上传会话不存在或已过期")
		}
		// 拿锁后用最新持久化状态覆盖入参中的分片标志与 UploadID，防止前一个并发请求已合并
		// 分片并清空 s3_upload_id 后，后到请求仍按 Multipart=true 触发 NoSuchUpload 并误删已合并对象。
		input.Multipart = fresh.Multipart
		input.S3UploadID = fresh.S3UploadID
		input.ExpectedPartCount = fresh.ExpectedPartCount
	}
	clearSession := false
	defer func() {
		if clearSession {
			s.ClearDirectS3UploadSession(reservationID)
			if err := s.ReleaseChunkUploadSession(userID, reservationID); err != nil {
				log.Printf("release direct upload session failed: %v", err)
			}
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
		// 防止跨实例并发 /complete 时，后到冲突请求误删先到请求刚刚提交生效的线上对象。
		active, checkErr := s.repo.HasActiveResourceForObjectKey(input.Provider, input.Endpoint, input.Bucket, input.ObjectKey)
		if checkErr != nil {
			log.Printf("check active resource before direct-s3 cleanup failed: key=%s err=%v", input.ObjectKey, checkErr)
			return
		}
		if active {
			clearSession = true
			return
		}
		cleanupCtx, cancelCleanup := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		delErr := storage.DeleteS3ObjectContext(cleanupCtx, setting, input.ObjectKey)
		cancelCleanup()
		if delErr != nil {
			log.Printf("cleanup invalid direct-s3 object failed: key=%s err=%v", input.ObjectKey, delErr)
			return
		}
		clearSession = true
	}

	var etag string
	if input.Multipart {
		if _, valErr := storage.ValidateDirectS3CompleteParts(input.S3UploadID, input.ExpectedPartCount, input.Parts); valErr != nil {
			return nil, BadAuthRequest(valErr.Error())
		}
		completedETag, compErr := storage.CompleteDirectS3Upload(ctx, setting, input.ObjectKey, input.S3UploadID, input.ExpectedPartCount, input.Parts)
		if compErr != nil {
			// 若服务端/网络超时前 S3 已经完成合并，HeadS3Object 会命中已定型对象；此时绝不能回滚删除对象。
			headCtx, headCancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			_, headETagOnErr, _, headErr := storage.HeadS3Object(headCtx, setting, input.ObjectKey)
			headCancel()
			if headErr == nil {
				etag = headETagOnErr
			} else {
				if storage.IsNoSuchUploadError(compErr) {
					clearSession = true
				}
				return nil, &resourceObjectWriteError{provider: input.Provider, err: compErr}
			}
		} else {
			etag = completedETag
		}
		// 分片一经合并完成，立即清空持久化会话中的 multipart/upload_id，避免后续校验或入库失败后
		// 过期清理任务仅调 AbortMultipartUpload 而遗漏已定型的孤儿对象。
		if markErr := s.repo.MarkDirectUploadSessionFinalized(reservationID); markErr != nil {
			log.Printf("mark direct-s3 upload session finalized failed: id=%s key=%s err=%v", reservationID, input.ObjectKey, markErr)
		}
	}

	// 分片合并或客户端直传完成后，使用脱离客户端断连的短超时上下文校验对象元数据；
	// 仅在对象明确不存在（404/NoSuchKey）或内容校验不通过时清理，瞬时网络/5xx 保留会话以便客户端安全重试。
	verifyCtx, verifyCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer verifyCancel()

	actualSize, headETag, headContentType, headErr := storage.HeadS3Object(verifyCtx, setting, input.ObjectKey)
	if headErr != nil {
		if storage.IsNoSuchKeyError(headErr) {
			cleanupObject()
		}
		return nil, &resourceObjectWriteError{provider: input.Provider, err: headErr}
	}
	if etag == "" {
		etag = headETag
	}
	if actualSize != input.Size {
		cleanupObject()
		return nil, BadAuthRequest("上传文件大小与声明不一致，请重新上传")
	}

	prefix, sniffErr := storage.ReadS3ObjectPrefix(verifyCtx, setting, input.ObjectKey, 512)
	if sniffErr != nil {
		if storage.IsNoSuchKeyError(sniffErr) {
			cleanupObject()
		}
		return nil, &resourceObjectWriteError{provider: input.Provider, err: sniffErr}
	}
	sniffedMime := normalizeDirectUploadMimeType(mimetype.Detect(prefix).String())
	mimeType := sniffedMime
	if input.Purpose == UploadPurposeCommunityWorkVideo {
		if sniffedMime == "" || sniffedMime == "application/octet-stream" || uploadedResourceKind(sniffedMime) != "video" {
			cleanupObject()
			return nil, BadAuthRequest("社区作品视频文件格式无效，请上传有效视频")
		}
	} else if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	// Never trust client-declared Content-Type on direct uploads when it diverges from sniffed MIME
	// or carries a non-inline/active type (e.g. text/html, image/svg+xml).
	storedMime := normalizeDirectUploadMimeType(headContentType)
	desiredStoredMime := mimeType
	desiredDisposition := ""
	if !assets.InlineMediaType(mimeType) {
		desiredStoredMime = "application/octet-stream"
		desiredDisposition = "attachment"
	}
	if storedMime != desiredStoredMime || desiredDisposition != "" {
		if rewriteErr := storage.RewriteS3ObjectMetadata(verifyCtx, setting, input.ObjectKey, desiredStoredMime, desiredDisposition); rewriteErr != nil {
			if !errors.Is(rewriteErr, context.DeadlineExceeded) && !errors.Is(rewriteErr, context.Canceled) {
				cleanupObject()
			}
			return nil, &resourceObjectWriteError{provider: input.Provider, err: rewriteErr}
		}
	}
	kind := uploadedResourceKind(mimeType)
	durationMs := input.DurationMs
	if input.Purpose == UploadPurposeCommunityWorkVideo {
		probedDurationMs, ok := probeDirectS3CommunityVideoDurationMs(verifyCtx, setting, input.ObjectKey, actualSize, prefix)
		if !ok {
			cleanupObject()
			return nil, BadAuthRequest("无法核实社区作品视频时长，请使用标准 MP4 格式重新上传")
		}
		if probedDurationMs < communityWorkMinVideoDurationMs {
			cleanupObject()
			return nil, BadAuthRequest("社区作品视频时长不能少于 30 秒")
		}
		durationMs = probedDurationMs
	}

	if leaseLost.Load() {
		return nil, WrapAppError(http.StatusServiceUnavailable, "上传确认租约已失效，请稍后重试", errors.New("direct upload complete lease lost"))
	}
	uploadKey := normalizedResourceUploadKey([]string{input.IdempotencyKey})
	existing, lookupErr := s.resourceForUploadKey(userID, uploadKey)
	if lookupErr != nil {
		return nil, lookupErr
	}
	if uploadKey != nil && (existing == nil || existing.Status == model.ResourceStatusFailed) {
		if _, err := s.repo.ActiveUploadReservation(userID, reservationID, input.Size, time.Now()); err != nil {
			cleanupObject()
			return nil, uploadReservationError(err)
		}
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
		DurationMs:       durationMs,
		ETag:             etag,
		UploadKey:        uploadKey,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	var supersededResource *model.Resource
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
			if existing.ObjectKey == input.ObjectKey {
				clearSession = true
			} else {
				cleanupObject()
			}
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
			copied := *existing
			supersededResource = &copied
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
				if raced.ObjectKey == input.ObjectKey {
					clearSession = true
				} else {
					cleanupObject()
				}
				return raced, nil
			}
		}
		cleanupObject()
		return nil, err
	}
	clearSession = true
	s.invalidateStorageStatus(userID)
	if supersededResource != nil {
		if delErr := s.deleteSupersededFailedObject(userID, supersededResource); delErr != nil {
			log.Printf("cleanup superseded failed direct-s3 object failed: key=%s provider=%s err=%v", supersededResource.ObjectKey, supersededResource.Provider, delErr)
			if strings.TrimSpace(supersededResource.ObjectKey) != "" {
				outboxTarget := *supersededResource
				outboxTarget.ObjectID = ""
				if strings.TrimSpace(outboxTarget.Provider) == "" || strings.EqualFold(strings.TrimSpace(outboxTarget.Provider), "local") {
					// Avoid deleting fallback local playback (<resourceID>.mp4) now owned by the reused ready resource.
					outboxTarget.ID = ""
				}
				deletionJob := resourceObjectDeletionJob(userID, &outboxTarget, outboxTarget.ObjectKey, time.Now())
				deletionJob.LastError = delErr.Error()
				if enqueueErr := s.repo.EnqueueResourceDeletionJob(&deletionJob); enqueueErr != nil {
					log.Printf("enqueue superseded failed direct-s3 deletion job failed: key=%s provider=%s err=%v", outboxTarget.ObjectKey, outboxTarget.Provider, enqueueErr)
				}
			}
		}
	}
	s.recordActivity(userID, "resource", 1)
	s.maybeStartPlaybackTranscode(&resource)
	return &resource, nil
}

// deleteSupersededFailedObject 按原失败记录自身归属的存储渠道删除被覆盖的旧对象，避免跨桶/跨云错删或触发画布快照表查询。
func (s *Service) deleteSupersededFailedObject(userID string, resource *model.Resource) error {
	if resource == nil || strings.TrimSpace(resource.ObjectKey) == "" {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(resource.Provider)) {
	case "", "local":
		return s.deleteLocalResourceObject(resource.ObjectKey)
	case aliyunOSSProvider:
		oldSetting, err := s.ossSettingForResource(userID, resource)
		if err != nil {
			return err
		}
		return deleteAliyunOSSObject(s.storageSettingWithRuntimePolicy(oldSetting), resource.ObjectKey)
	case tencentCOSProvider:
		oldSetting, err := s.ossSettingForResource(userID, resource)
		if err != nil {
			return err
		}
		return deleteTencentCOSObject(s.storageSettingWithRuntimePolicy(oldSetting), resource.ObjectKey)
	case qiniuKodoProvider:
		oldSetting, err := s.ossSettingForResource(userID, resource)
		if err != nil {
			return err
		}
		return deleteQiniuObject(s.storageSettingWithRuntimePolicy(oldSetting), resource.ObjectKey)
	case volcengineTOSProvider, s3Provider:
		oldSetting, err := s.ossSettingForResource(userID, resource)
		if err != nil {
			return err
		}
		return deleteS3Object(s.storageSettingWithRuntimePolicy(oldSetting), resource.ObjectKey)
	default:
		return fmt.Errorf("不支持的旧存储渠道 %q", resource.Provider)
	}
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

type s3RangeReaderAt struct {
	ctx      context.Context
	setting  ossSettingValue
	key      string
	size     int64
	cacheOff int64
	cache    []byte
	fetches  int
	maxFetch int
}

func (r *s3RangeReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if off < 0 || off >= r.size {
		return 0, io.EOF
	}
	want := int64(len(p))
	if off+want > r.size {
		want = r.size - off
	}
	if len(r.cache) > 0 && off >= r.cacheOff && off+want <= r.cacheOff+int64(len(r.cache)) {
		n := copy(p[:want], r.cache[off-r.cacheOff:])
		if n < len(p) {
			return n, io.EOF
		}
		return n, nil
	}
	if r.fetches >= r.maxFetch {
		return 0, errors.New("mp4 probe exceeded range fetch limit")
	}
	r.fetches++
	fetchLen := max(want, int64(64<<10))
	if off+fetchLen > r.size {
		fetchLen = r.size - off
	}
	chunk, err := storage.ReadS3ObjectRange(r.ctx, r.setting, r.key, off, fetchLen)
	if err != nil {
		return 0, err
	}
	r.cacheOff = off
	r.cache = chunk
	n := copy(p[:want], chunk)
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func probeDirectS3CommunityVideoDurationMs(ctx context.Context, setting ossSettingValue, objectKey string, actualSize int64, prefix []byte) (int64, bool) {
	if actualSize <= 0 {
		return 0, false
	}
	reader := &s3RangeReaderAt{
		ctx:      ctx,
		setting:  setting,
		key:      objectKey,
		size:     actualSize,
		cacheOff: 0,
		cache:    prefix,
		maxFetch: 16,
	}
	if durationMs, ok := probeMP4DurationMs(reader, actualSize); ok {
		return durationMs, true
	}
	if !mediaProbeAvailable() {
		return 0, false
	}
	headLen := min(actualSize, mediaProbeRemoteHeadBytes)
	var data []byte
	if int64(len(prefix)) >= headLen {
		data = prefix[:headLen]
	} else {
		var err error
		data, err = storage.ReadS3ObjectRange(ctx, setting, objectKey, 0, headLen)
		if err != nil || len(data) == 0 {
			return 0, false
		}
	}
	tmp, err := os.CreateTemp("", "linghua-community-probe-*")
	if err != nil {
		return 0, false
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	_, writeErr := tmp.Write(data)
	closeErr := tmp.Close()
	if writeErr != nil || closeErr != nil {
		return 0, false
	}
	info, err := probeMediaFile(ctx, tmpPath)
	if err != nil || info.DurationMs <= 0 {
		return 0, false
	}
	return info.DurationMs, true
}

func readMP4BoxHeaderBounded(r io.ReaderAt, pos int64, limit int64) (string, int64, int64, error) {
	if pos < 0 || limit-pos < 8 {
		return "", 0, 0, io.EOF
	}
	var hdr [16]byte
	if _, err := r.ReadAt(hdr[:8], pos); err != nil {
		return "", 0, 0, err
	}
	raw32 := binary.BigEndian.Uint32(hdr[:4])
	boxType := string(hdr[4:8])
	hdrSize := int64(8)
	var size int64
	switch raw32 {
	case 0:
		size = limit - pos
	case 1:
		if limit-pos < 16 {
			return "", 0, 0, io.ErrUnexpectedEOF
		}
		if _, err := r.ReadAt(hdr[8:16], pos+8); err != nil {
			return "", 0, 0, err
		}
		raw64 := binary.BigEndian.Uint64(hdr[8:16])
		if raw64 < 16 || raw64 > uint64(limit-pos) {
			return "", 0, 0, fmt.Errorf("invalid extended box size %d", raw64)
		}
		size = int64(raw64)
		hdrSize = 16
	default:
		size = int64(raw32)
	}
	if size < hdrSize || size > limit-pos {
		return "", 0, 0, fmt.Errorf("invalid box size %d", size)
	}
	return boxType, size, hdrSize, nil
}

// probeMP4DurationMs parses top-level MP4/QuickTime boxes to locate moov/mvhd
// and compute media duration in milliseconds without downloading mdat payload.
func probeMP4DurationMs(r io.ReaderAt, fileSize int64) (int64, bool) {
	if r == nil || fileSize < 16 {
		return 0, false
	}
	pos := int64(0)
	for boxes := 0; boxes < 128 && pos < fileSize; boxes++ {
		boxType, size, hdrSize, err := readMP4BoxHeaderBounded(r, pos, fileSize)
		if err != nil {
			return 0, false
		}
		if boxType == "moov" {
			childPos := pos + hdrSize
			moovEnd := pos + size
			for children := 0; children < 128 && childPos < moovEnd; children++ {
				childType, childSize, childHdr, childErr := readMP4BoxHeaderBounded(r, childPos, moovEnd)
				if childErr != nil {
					return 0, false
				}
				if childType == "mvhd" {
					bodyLen := childSize - childHdr
					if bodyLen < 20 {
						return 0, false
					}
					var body [32]byte
					readLen := min(bodyLen, int64(len(body)))
					if _, err := r.ReadAt(body[:readLen], childPos+childHdr); err != nil && !errors.Is(err, io.EOF) {
						return 0, false
					}
					switch body[0] {
					case 0:
						timescale := uint64(binary.BigEndian.Uint32(body[12:16]))
						duration := uint64(binary.BigEndian.Uint32(body[16:20]))
						if timescale == 0 || duration == 0 || duration == math.MaxUint32 {
							return 0, false
						}
						return durationMsFromTimescale(duration, timescale), true
					case 1:
						if readLen < 32 {
							return 0, false
						}
						timescale := uint64(binary.BigEndian.Uint32(body[20:24]))
						duration := binary.BigEndian.Uint64(body[24:32])
						if timescale == 0 || duration == 0 || duration == math.MaxUint64 {
							return 0, false
						}
						return durationMsFromTimescale(duration, timescale), true
					default:
						return 0, false
					}
				}
				childPos += childSize
			}
			return 0, false
		}
		pos += size
	}
	return 0, false
}

func durationMsFromTimescale(duration, timescale uint64) int64 {
	if timescale == 0 || duration == 0 {
		return 0
	}
	secs := duration / timescale
	rem := duration % timescale
	ms := secs*1000 + uint64(math.Round(float64(rem)*1000.0/float64(timescale)))
	if ms > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(ms)
}
