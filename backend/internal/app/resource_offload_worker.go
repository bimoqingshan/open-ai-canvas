package app

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"yingce/backend/internal/assets"
	"yingce/backend/internal/model"

	"github.com/gofrs/flock"
	"gorm.io/gorm"
)

// 补传 worker：把本地兜底的生成作品上传到原定对象存储，成功后切换资源行。
// 资源 ID 和访问链接不变；本地文件在切换后保留一段时间再删，避免打断正在进行的读取。
const (
	resourceOffloadInterval       = 30 * time.Second
	resourceOffloadBatch          = 10
	resourceOffloadLease          = 15 * time.Minute
	resourceOffloadUploadTimeout  = 10 * time.Minute
	resourceOffloadLocalRetention = 15 * time.Minute
)

var resourceOffloadDelays = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour}

func resourceOffloadRetryDelay(attempts int) time.Duration {
	if attempts >= 1 && attempts <= len(resourceOffloadDelays) {
		return resourceOffloadDelays[attempts-1]
	}
	if attempts < 1 {
		return resourceOffloadDelays[0]
	}
	return 2 * time.Hour
}

func (s *Service) startResourceOffloadWorker() {
	s.runWorkerLoop(func(ctx context.Context) {
		ticker := time.NewTicker(resourceOffloadInterval)
		defer ticker.Stop()
		for {
			s.drainResourceOffloadJobs(ctx, resourceOffloadBatch)
			s.cleanupOffloadedLocalFiles()
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
}

// resourceOffloadLocalOwner 返回与当前 dataDir/resources 卷绑定的持久化归属标识，
// 确保服务重启后仍能认领本卷重启前落盘的离线补传与本地清理任务，而不会被临时 workerID 孤儿化。
func (s *Service) resourceOffloadLocalOwner() string {
	s.offloadLocalOwnerOnce.Do(func() {
		s.offloadLocalOwner = s.loadOrCreateResourceOffloadLocalOwner()
	})
	if s.offloadLocalOwner != "" {
		return s.offloadLocalOwner
	}
	return s.workerID
}

func (s *Service) loadOrCreateResourceOffloadLocalOwner() string {
	if s == nil || strings.TrimSpace(s.dataDir) == "" {
		return ""
	}
	dir := filepath.Join(s.dataDir, "resources")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		slog.Warn("resource offload owner directory create failed", "error", err)
		return s.workerID
	}
	filename := filepath.Join(dir, ".owner")
	lock := flock.New(filename + ".lock")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	locked, err := lock.TryLockContext(ctx, 20*time.Millisecond)
	if err != nil || !locked {
		slog.Warn("resource offload owner lock busy", "error", err)
		return s.workerID
	}
	defer func() { _ = lock.Unlock() }()
	if info, statErr := os.Lstat(filename); statErr == nil {
		if info.Mode().IsRegular() && info.Size() <= 80 {
			if data, readErr := os.ReadFile(filename); readErr == nil {
				owner := strings.TrimSpace(string(data))
				if databaseBackupOwnerPattern.MatchString(owner) {
					return owner
				}
			}
		}
	}
	owner := newID()
	file, openErr := os.OpenFile(filename, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if openErr != nil {
		if errors.Is(openErr, os.ErrExist) {
			if data, readErr := os.ReadFile(filename); readErr == nil {
				if existing := strings.TrimSpace(string(data)); databaseBackupOwnerPattern.MatchString(existing) {
					return existing
				}
			}
		}
		slog.Warn("resource offload owner file create failed", "error", openErr)
		return s.workerID
	}
	_, writeErr := file.WriteString(owner + "\n")
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(filename)
		return s.workerID
	}
	return owner
}

func (s *Service) drainResourceOffloadJobs(ctx context.Context, limit int) {
	leaseOwner := s.workerID
	if leaseOwner == "" {
		leaseOwner = newID()
	}
	localOwner := s.resourceOffloadLocalOwner()
	// 同一轮里某个存储位置写入失败后，不再对它发起新的上传，只顺延剩余任务。
	blocked := map[string]bool{}
	for index := 0; index < limit && ctx.Err() == nil; index++ {
		job, err := s.repo.ClaimNextResourceOffloadJobForLocalOwner(localOwner, leaseOwner, resourceOffloadLease)
		if err != nil {
			slog.Warn("resource offload claim failed", "error", err)
			return
		}
		if job == nil {
			return
		}
		s.processResourceOffloadJob(ctx, job, leaseOwner, blocked)
	}
}

func offloadTargetKey(job *model.ResourceOffloadJob) string {
	return storageBreakerKey(&model.Resource{Provider: job.TargetProvider, Endpoint: job.TargetEndpoint, Bucket: job.TargetBucket})
}

func resourceOffloadErrorMessage(message string) string {
	// 先隐藏签名链接，避免长链接占满字段而截掉失败原因。
	return truncateRunes(redactUpstreamAddress(message), 1000)
}

func (s *Service) retryResourceOffload(job *model.ResourceOffloadJob, owner, code, message string) {
	if err := s.repo.RetryResourceOffloadJob(job.ID, owner, code, resourceOffloadErrorMessage(message), time.Now().Add(resourceOffloadRetryDelay(job.Attempts))); err != nil {
		slog.Warn("resource offload retry update failed", "jobId", job.ID, "error", err)
	}
}

func (s *Service) processResourceOffloadJob(ctx context.Context, job *model.ResourceOffloadJob, owner string, blocked map[string]bool) {
	resource, err := s.repo.Resource(job.ResourceID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		s.retryResourceOffload(job, owner, job.LastErrorCode, "读取资源失败："+err.Error())
		return
	}
	if err != nil || resource.UserID != job.UserID || resource.Status != model.ResourceStatusReady || resource.Provider != "local" || resource.ObjectKey != job.LocalObjectKey {
		if err != nil {
			resource = nil
		}
		s.cancelResourceOffload(job, owner, resource, "资源已删除或已不使用这份本地文件")
		return
	}
	if resource.ObjectID != "" {
		// 正常路径会在迁移及领取前排除待补传文件；异常旧任务保留重试，不能取消原补传。
		s.retryResourceOffload(job, owner, "shared_object", "共享对象仍有存储迁移冲突，请稍后重试")
		return
	}
	// 转码会把播放副本状态写回资源行，等转码结束再切换，避免远端资源带上本地播放副本。
	if resource.PlaybackStatus == model.PlaybackStatusProcessing {
		s.retryResourceOffload(job, owner, job.LastErrorCode, "等待播放副本转码完成")
		return
	}
	key := offloadTargetKey(job)
	if blocked[key] {
		s.retryResourceOffload(job, owner, job.LastErrorCode, job.LastError)
		return
	}
	file, err := os.Open(filepath.Join(s.dataDir, "resources", filepath.FromSlash(job.LocalObjectKey)))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// 本地唯一副本丢失，无法自动恢复，保留记录供人工处理。
			slog.Error("resource offload local file missing", "jobId", job.ID, "resourceId", job.ResourceID)
			if finishErr := s.repo.FinishResourceOffloadJob(job.ID, owner, model.ResourceOffloadStatusFailed, map[string]any{"last_error_code": "local_missing", "last_error": "本地兜底文件不存在"}); finishErr != nil {
				slog.Warn("resource offload finish failed", "jobId", job.ID, "error", finishErr)
			}
			return
		}
		s.retryResourceOffload(job, owner, "local_open_failed", err.Error())
		return
	}
	target := &model.Resource{ID: resource.ID, UserID: resource.UserID, Kind: resource.Kind, Provider: job.TargetProvider, Endpoint: job.TargetEndpoint, Bucket: job.TargetBucket, StorageSettingID: job.TargetStorageSettingID, ObjectKey: job.TargetObjectKey, MimeType: resource.MimeType, Size: resource.Size}
	setting, err := s.ossSettingForResource(job.UserID, target)
	if err != nil {
		_ = file.Close()
		s.retryResourceOffload(job, owner, "storage_config", err.Error())
		return
	}
	started := time.Now()
	uploadCtx, cancel := context.WithTimeout(ctx, resourceOffloadUploadTimeout)
	etag, err := putMediaObjectContext(uploadCtx, s.storageSettingWithRuntimePolicy(setting), job.TargetObjectKey, resource.MimeType, resource.Size, file)
	cancel()
	_ = file.Close()
	mediaStorageBreaker.record(key, err)
	if err != nil {
		blocked[key] = true
		failure := classifyStorageError(err)
		s.retryResourceOffload(job, owner, failure.Label(), err.Error())
		s.logResourceOffload(job, resource, started, err)
		return
	}
	deleteAfter := time.Now().Add(resourceOffloadLocalRetention)
	switched, err := s.repo.CompleteResourceOffloadSwitch(job, owner, etag, deleteAfter)
	if err != nil {
		s.retryResourceOffload(job, owner, "switch_failed", err.Error())
		return
	}
	if !switched {
		latest, readErr := s.repo.Resource(job.ResourceID)
		if readErr != nil && !errors.Is(readErr, gorm.ErrRecordNotFound) {
			s.retryResourceOffload(job, owner, "switch_check_failed", readErr.Error())
			return
		}
		if readErr == nil && latest != nil &&
			latest.UserID == job.UserID &&
			latest.Status == model.ResourceStatusReady &&
			latest.Provider == "local" &&
			latest.ObjectKey == job.LocalObjectKey &&
			(latest.ObjectID != "" || latest.PlaybackStatus == model.PlaybackStatusProcessing) {
			s.retryResourceOffload(job, owner, job.LastErrorCode, "等待资源冲突或播放副本转码完成后重试")
			return
		}
		if readErr != nil {
			latest = nil
		}
		s.cancelResourceOffload(job, owner, latest, "上传完成时资源已变化")
		return
	}
	if err := s.repo.ExpediteResourceOffloadJobs(job.TargetProvider, job.TargetEndpoint, job.TargetBucket, time.Now()); err != nil {
		slog.Warn("resource offload expedite failed", "error", err)
	}
	s.logResourceOffload(job, resource, started, nil)
}

// cancelResourceOffload 结束不再需要的补传。只要资源已删除或不再引用本次补传的目标对象，
// 且对象存储路径不再被其他活跃资源/对象/快照引用，才删除可能已上传的孤儿远端对象。
func (s *Service) cancelResourceOffload(job *model.ResourceOffloadJob, owner string, resource *model.Resource, reason string) {
	pointsToJobTarget := resource != nil &&
		resource.Status != model.ResourceStatusDeleted &&
		resource.Provider == job.TargetProvider &&
		resource.Endpoint == job.TargetEndpoint &&
		resource.Bucket == job.TargetBucket &&
		resource.StorageSettingID == job.TargetStorageSettingID &&
		resource.ObjectKey == job.TargetObjectKey
	if !pointsToJobTarget {
		referenced, refErr := s.repo.HasActiveReferenceToStorageObject(job.TargetProvider, job.TargetEndpoint, job.TargetBucket, job.TargetStorageSettingID, job.TargetObjectKey)
		if refErr != nil {
			s.retryResourceOffload(job, owner, "reference_check_failed", refErr.Error())
			return
		}
		if !referenced && strings.TrimSpace(job.TargetObjectKey) != "" {
			target := &model.Resource{ID: job.ResourceID, UserID: job.UserID, Provider: job.TargetProvider, Endpoint: job.TargetEndpoint, Bucket: job.TargetBucket, StorageSettingID: job.TargetStorageSettingID, ObjectKey: job.TargetObjectKey}
			enqueueTargetDeletion := func(logMsg string, err error) {
				slog.Warn(logMsg, "jobId", job.ID, "error", err)
				deletionJob := resourceObjectDeletionJob(job.UserID, target, job.TargetObjectKey, time.Now())
				deletionJob.LastError = err.Error()
				if enqueueErr := s.repo.EnqueueResourceDeletionJob(&deletionJob); enqueueErr != nil {
					slog.Warn("resource offload target deletion outbox enqueue failed", "jobId", job.ID, "error", enqueueErr)
				}
			}
			if setting, err := s.ossSettingForResource(job.UserID, target); err != nil {
				enqueueTargetDeletion("resource offload target setting lookup failed", err)
			} else if err := deleteOSSObject(s.storageSettingWithRuntimePolicy(setting), job.TargetObjectKey); err != nil {
				enqueueTargetDeletion("resource offload target cleanup failed", err)
			}
		}
	}
	s.removeUnreferencedLocalObject(job.LocalObjectKey, "")
	if err := s.repo.FinishResourceOffloadJob(job.ID, owner, model.ResourceOffloadStatusCancelled, map[string]any{"last_error": reason}); err != nil {
		slog.Warn("resource offload cancel failed", "jobId", job.ID, "error", err)
	}
}

func (s *Service) removeUnreferencedLocalObject(objectKey, playbackKey string) bool {
	referenced, err := s.repo.LocalObjectReferenced(objectKey)
	if err != nil || referenced {
		return false
	}
	if err := s.deleteLocalResourceObject(objectKey); err != nil {
		slog.Warn("resource offload local cleanup failed", "error", err)
		return false
	}
	if err := s.deleteLocalResourceObject(assets.ThumbnailObjectKey(objectKey)); err != nil {
		slog.Warn("resource offload thumbnail cleanup failed", "error", err)
		return false
	}
	if playbackKey != "" {
		if err := os.Remove(filepath.Join(s.dataDir, playbackDirName, filepath.Base(playbackKey))); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("resource offload playback cleanup failed", "error", err)
		}
	}
	return true
}

func (s *Service) cleanupOffloadedLocalFiles() {
	jobs, err := s.repo.DueResourceOffloadCleanupsForOwner(s.resourceOffloadLocalOwner(), time.Now(), 50)
	if err != nil {
		slog.Warn("resource offload cleanup query failed", "error", err)
		return
	}
	for _, job := range jobs {
		referenced, err := s.repo.LocalObjectReferenced(job.LocalObjectKey)
		if err != nil {
			continue
		}
		// 仍有资源行引用本地文件时保留文件，只结束清理，避免反复检查。
		if referenced || s.removeUnreferencedLocalObject(job.LocalObjectKey, job.LocalPlaybackKey) {
			if err := s.repo.MarkResourceOffloadLocalDeleted(job.ID); err != nil {
				slog.Warn("resource offload cleanup mark failed", "jobId", job.ID, "error", err)
			}
		}
	}
}

func (s *Service) logResourceOffload(job *model.ResourceOffloadJob, resource *model.Resource, started time.Time, err error) {
	entry := model.ApiCallLog{UserID: job.UserID, TaskID: job.TaskID, Source: "backend-task", Capability: resource.Kind, RequestKind: "offload", Method: "INTERNAL", Path: "resource/offload", Status: model.ApiCallStatusSucceeded, DurationMs: time.Since(started).Milliseconds()}
	if err != nil {
		entry.Status, entry.ErrorCode, entry.Error = model.ApiCallStatusFailed, "media_offload_failed", mediaStageLabel("offload")
		if label := classifyStorageError(err).Label(); label != "" {
			entry.Error += "（存储返回 " + label + "）"
		}
	}
	if logErr := s.LogAPICall(entry); logErr != nil {
		slog.Warn("resource offload log failed", "jobId", job.ID, "error", logErr)
	}
}
