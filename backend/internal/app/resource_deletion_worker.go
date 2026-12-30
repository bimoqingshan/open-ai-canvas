package app

import (
	"context"
	"encoding/json"
	"errors"
	"gorm.io/gorm"
	"log"
	"log/slog"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

const resourceDeletionLease = 2 * time.Minute
const resourceDeletionAlertAttempts = 30
const resourceDeletionSlowRetryInterval = 24 * time.Hour
const incompleteResourceRetention = time.Hour
const detachedReadyResourceRetention = 24 * time.Hour

func (s *Service) withMaintenanceLease(ctx context.Context, scope string, ttl time.Duration, fn func(context.Context)) {
	cycleCtx := ctx
	if s.coordinator != nil && s.coordinator.HasRedis() {
		lease, acquired, err := s.coordinator.AcquireLease(ctx, "maintenance:"+scope, 1, ttl)
		if err != nil || !acquired {
			return
		}
		defer lease.Release()
		var cancelCycle context.CancelFunc
		cycleCtx, cancelCycle = context.WithCancel(ctx)
		defer cancelCycle()
		renewInterval := ttl / 3
		if renewInterval < 5*time.Second {
			renewInterval = 5 * time.Second
		}
		stopRenew := make(chan struct{})
		renewDone := make(chan struct{})
		go func() {
			defer close(renewDone)
			ticker := time.NewTicker(renewInterval)
			defer ticker.Stop()
			for {
				select {
				case <-stopRenew:
					return
				case <-cycleCtx.Done():
					return
				case <-ticker.C:
					renewCtx, cancelRenew := context.WithTimeout(cycleCtx, 5*time.Second)
					renewErr := lease.Renew(renewCtx)
					cancelRenew()
					if renewErr != nil {
						slog.Warn("maintenance lease renewal failed, cancelling cycle", "scope", scope, "error", renewErr)
						cancelCycle()
						return
					}
				}
			}
		}()
		defer func() {
			close(stopRenew)
			<-renewDone
		}()
	}
	fn(cycleCtx)
}

func (s *Service) startResourceDeletionWorker(ctx context.Context) {
	s.runWorkerLoop(func(ctx context.Context) {
		var afterTaskID string
		fastCleanup := func(ctx context.Context) {
			nextID, err := s.repo.WithContext(ctx).BackfillTaskResourceReferences(afterTaskID, 50)
			afterTaskID = nextID
			if err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "task resource reference backfill failed", "error", err)
			}
			s.drainResourceDeletionJobsContext(ctx, 32)
			s.cleanupExpiredTeamAssetPublications()
		}
		s.withMaintenanceLease(ctx, "resource-cleanup-fast", 2*time.Minute, fastCleanup)
		s.withMaintenanceLease(ctx, "resource-cleanup-direct-upload", 5*time.Minute, func(ctx context.Context) {
			s.cleanupExpiredDirectS3UploadSessions(ctx)
		})
		s.withMaintenanceLease(ctx, "resource-cleanup-hourly", 10*time.Minute, func(ctx context.Context) {
			s.cleanupCanvasTransferSessions()
			s.cleanupStaleAnnouncementImageDrafts()
			s.cleanupExpiredArchivedAssetsContext(ctx)
			s.cleanupDetachedResourcesContext(ctx)
			s.cleanupOrphanResourceObjectsContext(ctx)
		})
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		lastPeriodicCleanup := time.Now()
		lastDirectUploadCleanup := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.withMaintenanceLease(ctx, "resource-cleanup-fast", 2*time.Minute, fastCleanup)
				if time.Since(lastDirectUploadCleanup) >= 5*time.Minute {
					s.withMaintenanceLease(ctx, "resource-cleanup-direct-upload", 5*time.Minute, func(ctx context.Context) {
						s.cleanupExpiredDirectS3UploadSessions(ctx)
					})
					lastDirectUploadCleanup = time.Now()
				}
				if time.Since(lastPeriodicCleanup) >= time.Hour {
					s.withMaintenanceLease(ctx, "resource-cleanup-hourly", 10*time.Minute, func(ctx context.Context) {
						s.cleanupCanvasTransferSessions()
						s.cleanupStaleAnnouncementImageDrafts()
						s.cleanupExpiredArchivedAssetsContext(ctx)
						s.cleanupDetachedResourcesContext(ctx)
						s.cleanupOrphanResourceObjectsContext(ctx)
					})
					lastPeriodicCleanup = time.Now()
				}
			}
		}
	})
}

func (s *Service) cleanupCanvasTransferSessions() {
	if err := s.repo.CleanupCanvasTransfers(time.Now().Add(-7 * 24 * time.Hour)); err != nil {
		log.Printf("canvas transfer cleanup failed: %v", err)
	}
}

func (s *Service) cleanupDetachedResources() {
	s.cleanupDetachedResourcesContext(context.Background())
}

func (s *Service) cleanupDetachedResourcesContext(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	now := time.Now()
	const batchLimit = 500
	incomplete, err := s.repo.ResourceCleanupIncompleteCandidates(now.Add(-incompleteResourceRetention), batchLimit)
	if err != nil {
		log.Printf("detached incomplete resource cleanup query failed: %v", err)
	}
	s.detachedCleanupMu.Lock()
	afterAt := s.detachedCleanupAfterAt
	afterID := s.detachedCleanupAfterID
	s.detachedCleanupMu.Unlock()
	if s.coordinator != nil && s.coordinator.HasRedis() {
		if raw, ok, getErr := s.coordinator.GetValue(ctx, "maintenance:resource-cleanup-cursor"); getErr == nil && ok {
			var persisted struct {
				AfterAt time.Time `json:"afterAt"`
				AfterID string    `json:"afterID"`
			}
			if json.Unmarshal([]byte(raw), &persisted) == nil {
				afterAt, afterID = persisted.AfterAt, persisted.AfterID
			}
		}
	}

	ready, readyErr := s.repo.ResourceCleanupReadyCandidatesAfter(now.Add(-detachedReadyResourceRetention), afterAt, afterID, batchLimit)
	if readyErr != nil {
		log.Printf("detached ready resource cleanup query failed: %v", readyErr)
	}

	candidates := make([]model.Resource, 0, len(incomplete)+len(ready))
	seen := make(map[string]struct{}, len(incomplete)+len(ready))
	for _, r := range incomplete {
		seen[r.ID] = struct{}{}
		candidates = append(candidates, r)
	}
	for _, r := range ready {
		if _, dup := seen[r.ID]; dup {
			continue
		}
		seen[r.ID] = struct{}{}
		candidates = append(candidates, r)
	}
	allUsersSucceeded := true
	if len(candidates) > 0 {
		byUser := map[string][]model.Resource{}
		candidateIDs := make([]string, 0, len(candidates))
		for _, resource := range candidates {
			byUser[resource.UserID] = append(byUser[resource.UserID], resource)
			candidateIDs = append(candidateIDs, resource.ID)
		}
		globalProtected := map[string]struct{}{}
		if retained, err := s.repo.OfficialRecommendationResourceIDs(candidateIDs...); err != nil {
			log.Printf("detached resource cleanup skipped: official recommendations lookup failed: %v", err)
			return
		} else {
			for resourceID := range retained {
				globalProtected[resourceID] = struct{}{}
			}
		}
		if discoverRetained, err := s.repo.DiscoverProtectedResourceIDs(candidateIDs...); err != nil {
			log.Printf("detached resource cleanup skipped: discover protected lookup failed: %v", err)
			return
		} else {
			for resourceID := range discoverRetained {
				globalProtected[resourceID] = struct{}{}
			}
		}
		if arkRetained, err := s.repo.ArkPortraitProtectedResourceIDs(candidateIDs); err != nil {
			log.Printf("detached resource cleanup skipped: ark portrait lookup failed: %v", err)
			return
		} else {
			for resourceID := range arkRetained {
				globalProtected[resourceID] = struct{}{}
			}
		}
		for userID, resources := range byUser {
			if ctx.Err() != nil {
				allUsersSucceeded = false
				break
			}
			if err := s.cleanupDetachedUserResourcesWithGlobalProtectedContext(ctx, userID, resources, globalProtected); err != nil {
				if errors.Is(err, repository.ErrResourceCleanupStillReferenced) || errors.Is(err, repository.ErrResourceCleanupSetChanged) {
					log.Printf("detached resource cleanup skipped contended batch for user %s: %v", userID, err)
					continue
				}
				allUsersSucceeded = false
				log.Printf("detached resource cleanup failed for user %s: %v", userID, err)
			}
		}
	}
	if readyErr == nil && allUsersSucceeded {
		var nextAt time.Time
		var nextID string
		if len(ready) >= batchLimit {
			last := ready[len(ready)-1]
			nextAt = last.CreatedAt
			nextID = last.ID
		}
		s.detachedCleanupMu.Lock()
		s.detachedCleanupAfterAt = nextAt
		s.detachedCleanupAfterID = nextID
		s.detachedCleanupMu.Unlock()
		if s.coordinator != nil && s.coordinator.HasRedis() {
			encoded, _ := json.Marshal(struct {
				AfterAt time.Time `json:"afterAt"`
				AfterID string    `json:"afterID"`
			}{AfterAt: nextAt, AfterID: nextID})
			_ = s.coordinator.SetValue(ctx, "maintenance:resource-cleanup-cursor", string(encoded), 24*time.Hour)
		}
	}
}

func (s *Service) findDetachedCandidates(userID string, candidates []model.Resource) ([]model.Resource, error) {
	return s.findDetachedCandidatesWithGlobalProtected(userID, candidates, nil)
}

func (s *Service) findDetachedCandidatesWithGlobalProtected(userID string, candidates []model.Resource, preloadedGlobalProtected map[string]struct{}) ([]model.Resource, error) {
	if len(candidates) == 0 {
		return []model.Resource{}, nil
	}
	resourceIDs := make([]string, 0, len(candidates))
	candidateSet := make(map[string]struct{}, len(candidates))
	for _, resource := range candidates {
		resourceIDs = append(resourceIDs, resource.ID)
		candidateSet[resource.ID] = struct{}{}
	}
	snapshot, err := s.repo.ResourceReferenceSnapshot(userID, "", resourceIDs)
	if err != nil {
		return nil, err
	}
	referenced := map[string]struct{}{}
	if preloadedGlobalProtected != nil {
		for _, resourceID := range resourceIDs {
			if _, exists := preloadedGlobalProtected[resourceID]; exists {
				referenced[resourceID] = struct{}{}
			}
		}
	} else {
		retained, err := s.repo.OfficialRecommendationResourceIDs(resourceIDs...)
		if err != nil {
			return nil, err
		}
		for resourceID := range retained {
			referenced[resourceID] = struct{}{}
		}
		discoverRetained, err := s.repo.DiscoverProtectedResourceIDs(resourceIDs...)
		if err != nil {
			return nil, err
		}
		for resourceID := range discoverRetained {
			referenced[resourceID] = struct{}{}
		}
		arkRetained, err := s.repo.ArkPortraitProtectedResourceIDs(resourceIDs)
		if err != nil {
			return nil, err
		}
		for resourceID := range arkRetained {
			referenced[resourceID] = struct{}{}
		}
	}
	// Site assets are global references and are not part of a user's canvas snapshot.
	// ProtectedLinghuaResourceIDs is already included in snapshot.Direct by ResourceReferenceSnapshot.
	for resourceID := range s.appearanceResourceReferences(resourceIDs) {
		referenced[resourceID] = struct{}{}
	}
	for _, reference := range snapshot.Direct {
		if _, exists := candidateSet[reference.ResourceID]; exists {
			referenced[reference.ResourceID] = struct{}{}
		}
	}
	for _, document := range snapshot.Documents {
		for resourceID := range documentReferencedResourceIDs(document.PrimaryJSON, candidateSet) {
			referenced[resourceID] = struct{}{}
		}
		for resourceID := range documentReferencedResourceIDs(document.SecondaryJSON, candidateSet) {
			referenced[resourceID] = struct{}{}
		}
	}
	detached := make([]model.Resource, 0, len(candidates))
	for _, resource := range candidates {
		if resource.Kind == "live2d" || resource.Kind == agentAvatarBundleResourceKind {
			continue
		}
		if _, exists := referenced[resource.ID]; !exists {
			detached = append(detached, resource)
		}
	}
	return detached, nil
}

func (s *Service) cleanupDetachedUserResources(userID string, candidates []model.Resource) error {
	return s.cleanupDetachedUserResourcesWithGlobalProtectedContext(context.Background(), userID, candidates, nil)
}

func (s *Service) cleanupDetachedUserResourcesWithGlobalProtected(userID string, candidates []model.Resource, preloadedGlobalProtected map[string]struct{}) error {
	return s.cleanupDetachedUserResourcesWithGlobalProtectedContext(context.Background(), userID, candidates, preloadedGlobalProtected)
}

func (s *Service) cleanupDetachedUserResourcesWithGlobalProtectedContext(ctx context.Context, userID string, candidates []model.Resource, preloadedGlobalProtected map[string]struct{}) error {
	if ctx == nil {
		ctx = context.Background()
	}
	key := storageLockUserKey(userID)
	entry, version := s.storageMu.observe(key)
	defer s.storageMu.dropRef(key, entry)
	detached, err := s.findDetachedCandidatesWithGlobalProtected(userID, candidates, preloadedGlobalProtected)
	if err != nil || len(detached) == 0 {
		return err
	}
	unlock := s.lockUserStorage(userID)
	defer unlock()
	if entry.version != version+1 {
		return repository.ErrResourceCleanupSetChanged
	}
	detachedIDs := make([]string, 0, len(detached))
	for _, resource := range detached {
		detachedIDs = append(detachedIDs, resource.ID)
	}
	sharedCounts, countErr := s.repo.ResourceStorageReferenceCounts(detached, detachedIDs)
	if countErr != nil {
		return countErr
	}
	physicalObjects := map[string]*model.Resource{}
	for index := range detached {
		resource := &detached[index]
		if strings.TrimSpace(resource.ObjectKey) == "" {
			continue
		}
		if resource.ObjectID != "" || sharedCounts[resource.ID] == 0 {
			physicalObjects[resourceStorageIdentity(resource)] = resource
		}
	}
	deletionJobs := resourceDeletionJobs(userID, physicalObjects)
	if err := s.repo.DeleteDetachedResources(detached, deletionJobs); err != nil {
		return err
	}
	s.invalidateStorageStatus(userID)
	slog.Info("detached resource cleanup", "removed", len(detached), "user", userID)
	if len(deletionJobs) > 0 {
		s.runWorkerTaskContext(func(workerCtx context.Context) { s.drainResourceDeletionJobsContext(workerCtx, len(deletionJobs)) })
	}
	return nil
}

func (s *Service) cleanupOrphanResourceObjectsContext(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	const batchSize = 100
	now := time.Now()
	orphans, err := s.repo.OrphanResourceObjects(now.Add(-10*time.Minute), batchSize)
	if err != nil {
		slog.Warn("orphan resource object scan failed", "error", err)
		return
	}
	if len(orphans) == 0 {
		return
	}
	queued := 0
	for index := range orphans {
		if ctx.Err() != nil {
			break
		}
		res := repository.ResourceFromObject(&orphans[index])
		if res == nil || strings.TrimSpace(res.ObjectKey) == "" {
			continue
		}
		job := resourceObjectDeletionJob("", res, res.ObjectKey, now)
		if err := s.repo.EnqueueResourceDeletionJob(&job); err != nil {
			slog.Warn("orphan resource object enqueue failed", "objectId", orphans[index].ID, "error", err)
			continue
		}
		queued++
	}
	if queued > 0 {
		slog.Info("orphan resource object cleanup queued", "count", queued)
		s.runWorkerTaskContext(func(workerCtx context.Context) { s.drainResourceDeletionJobsContext(workerCtx, queued) })
	}
}

func (s *Service) cleanupExpiredArchivedAssets() {
	s.cleanupExpiredArchivedAssetsContext(context.Background())
}

func (s *Service) cleanupExpiredArchivedAssetsContext(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	policy, err := s.RuntimePolicy()
	if err != nil {
		return
	}
	retentionDays := policy.Resource.RecycleBinRetentionDays
	if retentionDays <= 0 {
		return
	}
	cutoff := time.Now().Add(-time.Duration(retentionDays) * 24 * time.Hour)
	var after *model.Asset
	deleted := 0
	for ctx.Err() == nil {
		expired, err := s.repo.WithContext(ctx).FindExpiredArchivedAssets(cutoff, after, 100)
		if err != nil {
			log.Printf("expired archived assets query failed: %v", err)
			return
		}
		byUser := make(map[string][]string)
		for _, asset := range expired {
			byUser[asset.UserID] = append(byUser[asset.UserID], asset.ID)
		}
		for user, ids := range byUser {
			if ctx.Err() != nil {
				return
			}
			if err := s.deleteAssetsBefore(user, ids, false, &cutoff); err == nil {
				deleted += len(ids)
			} else if len(ids) > 1 && (errors.As(err, new(*AppError)) || errors.Is(err, gorm.ErrRecordNotFound)) {
				// 被保护的素材不能阻塞同一批次中的其他素材。
				for _, id := range ids {
					if ctx.Err() != nil {
						return
					}
					if err := s.deleteAssetsBefore(user, []string{id}, false, &cutoff); err != nil {
						log.Printf("expired archived asset delete failed for %s: %v", id, err)
					} else {
						deleted++
					}
				}
			} else {
				log.Printf("expired archived asset batch failed for %s: %v", user, err)
			}
		}
		if len(expired) < 100 {
			break
		}
		after = &expired[len(expired)-1]
	}
	if deleted > 0 {
		slog.Info("recycle bin cleanup", "deleted", deleted, "retention_days", retentionDays)
	}
}

func (s *Service) drainResourceDeletionJobs(limit int) {
	s.drainResourceDeletionJobsContext(context.Background(), limit)
}

func (s *Service) drainResourceDeletionJobsContext(ctx context.Context, limit int) {
	if limit <= 0 || ctx.Err() != nil {
		return
	}
	drainCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	baseOwner := s.workerID
	if baseOwner == "" {
		baseOwner = newID()
	}
	workers := min(4, limit)
	if s.repo != nil && s.repo.Dialect() != "postgres" {
		workers = 1
	}
	var claimed atomic.Int64
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			owner := baseOwner + ":" + newID()
			for drainCtx.Err() == nil {
				if int(claimed.Add(1)) > limit {
					return
				}
				job, err := s.repo.WithContext(drainCtx).ClaimNextResourceDeletionJob(owner, resourceDeletionLease)
				if err != nil {
					if drainCtx.Err() == nil {
						log.Printf("resource deletion worker claim failed: %v", err)
					}
					return
				}
				if job == nil {
					return
				}
				resource := &model.Resource{
					ID: job.ResourceID, UserID: job.UserID, Provider: job.Provider,
					ObjectID: job.ObjectID,
					Endpoint: job.Endpoint, Bucket: job.Bucket, StorageSettingID: job.StorageSettingID,
					ObjectKey: job.ObjectKey,
				}
				if err := s.deleteStoredResourceObjectContext(drainCtx, job.UserID, resource); err != nil {
					delay := resourceDeletionRetryDelay(job.Attempts)
					if job.Attempts >= resourceDeletionAlertAttempts {
						// 物理删除尚未确认，保留待办供人工排查。对象路径和存储端原始错误不写入告警。
						delay = resourceDeletionSlowRetryInterval
						slog.ErrorContext(drainCtx, "resource deletion repeatedly failed; manual review needed",
							"job_id", job.ID, "resource_id", job.ResourceID, "attempts", job.Attempts, "retry_in", delay)
					}
					if retryErr := s.repo.RetryResourceDeletionJob(job.ID, owner, err.Error(), time.Now().Add(delay)); retryErr != nil {
						log.Printf("resource deletion worker retry update failed for %s: %v", job.ID, retryErr)
					}
					continue
				}
				if err := s.repo.CompleteResourceDeletionJob(job.ID, owner); err != nil {
					log.Printf("resource deletion worker completion failed for %s: %v", job.ID, err)
				}
			}
		}()
	}
	wg.Wait()
}

func resourceDeletionRetryDelay(attempts int) time.Duration {
	exponent := math.Min(float64(max(attempts-1, 0)), 8)
	return time.Duration(math.Pow(2, exponent)) * 15 * time.Second
}
