package app

import (
	"sync"
	"time"

	"yingce/backend/internal/repository"
)

const (
	storageUsageCacheTTL          = 20 * time.Second
	storageUsageNearLimitCacheTTL = 4 * time.Second
	storageUsageCacheMaxEntries   = 4096
)

type cachedTaskStorageEntry struct {
	usage     repository.UserStorageUsage
	scannedAt time.Time
	expiresAt time.Time
}

type cachedStructuredStorageEntry struct {
	usage     repository.UserStorageUsage
	scannedAt time.Time
	expiresAt time.Time
}

// userStorageUsageCache 在用户远未逼近存储配额上限（<85%）时缓存最近 20s 的
// 任务与结构化数据统计并做增量累加，避免每次 LogAPICall / CreateTask / 画布保存
// 都对 5-7 张大表执行全量 SUM(octet_length(...)) TOAST 解压扫描。
// 接近上限（>=85%）、单次写入占比过大（>=10%）或策略限额极小时（如单测）自动回退精确 DB 扫描。
type userStorageUsageCache struct {
	mu         sync.Mutex
	task       map[string]cachedTaskStorageEntry
	structured map[string]cachedStructuredStorageEntry
}

func (c *userStorageUsageCache) clearAndCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	count := len(c.task) + len(c.structured)
	c.task = nil
	c.structured = nil
	return count
}

func (c *userStorageUsageCache) getTask(userID string, now time.Time) (repository.UserStorageUsage, bool) {
	usage, _, ok := c.getTaskWithMeta(userID, now)
	return usage, ok
}

func (c *userStorageUsageCache) getTaskWithMeta(userID string, now time.Time) (repository.UserStorageUsage, time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.task == nil {
		return repository.UserStorageUsage{}, time.Time{}, false
	}
	entry, ok := c.task[userID]
	if !ok || now.After(entry.expiresAt) {
		if ok {
			delete(c.task, userID)
		}
		return repository.UserStorageUsage{}, time.Time{}, false
	}
	return entry.usage, entry.scannedAt, true
}

func (c *userStorageUsageCache) setTask(userID string, usage repository.UserStorageUsage, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.task == nil {
		c.task = make(map[string]cachedTaskStorageEntry)
	}
	if len(c.task) >= storageUsageCacheMaxEntries {
		for k, v := range c.task {
			if now.After(v.expiresAt) {
				delete(c.task, k)
			}
		}
		target := storageUsageCacheMaxEntries * 3 / 4
		for k := range c.task {
			if len(c.task) < target {
				break
			}
			delete(c.task, k)
		}
	}
	c.task[userID] = cachedTaskStorageEntry{usage: usage, scannedAt: now, expiresAt: now.Add(storageUsageCacheTTL)}
}

func (c *userStorageUsageCache) bumpTask(userID string, taskCountDelta, apiCallCountDelta, taskBytesDelta int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.task == nil {
		return
	}
	entry, ok := c.task[userID]
	if !ok {
		return
	}
	if time.Now().After(entry.expiresAt) {
		delete(c.task, userID)
		return
	}
	entry.usage.TaskCount += taskCountDelta
	if entry.usage.TaskCount < 0 {
		entry.usage.TaskCount = 0
	}
	entry.usage.APICallCount += apiCallCountDelta
	if entry.usage.APICallCount < 0 {
		entry.usage.APICallCount = 0
	}
	entry.usage.TaskBytes += taskBytesDelta
	if entry.usage.TaskBytes < 0 {
		entry.usage.TaskBytes = 0
	}
	c.task[userID] = entry
}

func (c *userStorageUsageCache) getStructured(userID string, now time.Time) (repository.UserStorageUsage, bool) {
	usage, _, ok := c.getStructuredWithMeta(userID, now)
	return usage, ok
}

func (c *userStorageUsageCache) getStructuredWithMeta(userID string, now time.Time) (repository.UserStorageUsage, time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.structured == nil {
		return repository.UserStorageUsage{}, time.Time{}, false
	}
	entry, ok := c.structured[userID]
	if !ok || now.After(entry.expiresAt) {
		if ok {
			delete(c.structured, userID)
		}
		return repository.UserStorageUsage{}, time.Time{}, false
	}
	return entry.usage, entry.scannedAt, true
}

func (c *userStorageUsageCache) setStructured(userID string, usage repository.UserStorageUsage, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.structured == nil {
		c.structured = make(map[string]cachedStructuredStorageEntry)
	}
	if len(c.structured) >= storageUsageCacheMaxEntries {
		for k, v := range c.structured {
			if now.After(v.expiresAt) {
				delete(c.structured, k)
			}
		}
		target := storageUsageCacheMaxEntries * 3 / 4
		for k := range c.structured {
			if len(c.structured) < target {
				break
			}
			delete(c.structured, k)
		}
	}
	c.structured[userID] = cachedStructuredStorageEntry{usage: usage, scannedAt: now, expiresAt: now.Add(storageUsageCacheTTL)}
}

func (c *userStorageUsageCache) bumpStructured(userID, kind string, countDelta, bytesDelta int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.structured == nil {
		return
	}
	entry, ok := c.structured[userID]
	if !ok {
		return
	}
	if time.Now().After(entry.expiresAt) {
		delete(c.structured, userID)
		return
	}
	switch kind {
	case "asset":
		entry.usage.AssetCount += countDelta
		if entry.usage.AssetCount < 0 {
			entry.usage.AssetCount = 0
		}
		entry.usage.AssetBytes += bytesDelta
		if entry.usage.AssetBytes < 0 {
			entry.usage.AssetBytes = 0
		}
	case "canvas":
		entry.usage.CanvasCount += countDelta
		if entry.usage.CanvasCount < 0 {
			entry.usage.CanvasCount = 0
		}
		entry.usage.CanvasBytes += bytesDelta
		if entry.usage.CanvasBytes < 0 {
			entry.usage.CanvasBytes = 0
		}
	}
	c.structured[userID] = entry
}

func (c *userStorageUsageCache) invalidate(userID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.task != nil {
		delete(c.task, userID)
	}
	if c.structured != nil {
		delete(c.structured, userID)
	}
}

func (s *Service) cachedTaskStorageUsage(repo *repository.Repository, userID string, incomingBytes int64, policy RuntimeResourcePolicy) (repository.UserStorageUsage, error) {
	now := time.Now()
	taskBytesLimit := gigabytes(policy.TaskDataGB)
	positiveBytes := max(incomingBytes, int64(0))
	hasRedis := s != nil && s.coordinator != nil && s.coordinator.HasRedis()
	if s != nil && !hasRedis && policy.TaskCount >= 20 && policy.APICallLogCount >= 20 && taskBytesLimit > 0 && positiveBytes < taskBytesLimit/10 {
		if usage, scannedAt, ok := s.storageUsageCache.getTaskWithMeta(userID, now); ok {
			below85 := (usage.TaskCount+1)*100 < policy.TaskCount*85 &&
				(usage.APICallCount+1)*100 < policy.APICallLogCount*85 &&
				(usage.TaskBytes+positiveBytes)*100 < taskBytesLimit*85
			nearLimitFresh :=
				positiveBytes < taskBytesLimit/20 &&
					now.Sub(scannedAt) < storageUsageNearLimitCacheTTL &&
					(usage.TaskCount+1)*100 < policy.TaskCount*98 &&
					(usage.APICallCount+1)*100 < policy.APICallLogCount*98 &&
					(usage.TaskBytes+positiveBytes)*100 < taskBytesLimit*98
			if below85 || nearLimitFresh {
				return usage, nil
			}
		}
	}
	usage, err := repo.UserTaskStorageUsage(userID)
	if err != nil {
		return usage, err
	}
	if s != nil && !hasRedis {
		s.storageUsageCache.setTask(userID, usage, now)
	}
	return usage, nil
}

func (s *Service) cachedStructuredStorageUsage(repo *repository.Repository, userID string, deltaBytes int64, policy RuntimeResourcePolicy) (repository.UserStorageUsage, error) {
	usage, _, err := s.cachedStructuredStorageUsageWithPopulate(repo, userID, deltaBytes, policy, true)
	return usage, err
}

func (s *Service) cachedStructuredStorageUsageTx(repo *repository.Repository, userID string, deltaBytes int64, policy RuntimeResourcePolicy) (repository.UserStorageUsage, error) {
	usage, _, err := s.cachedStructuredStorageUsageWithPopulate(repo, userID, deltaBytes, policy, false)
	return usage, err
}

func (s *Service) cachedStructuredStorageUsageTxWithMeta(repo *repository.Repository, userID string, deltaBytes int64, policy RuntimeResourcePolicy) (repository.UserStorageUsage, bool, error) {
	return s.cachedStructuredStorageUsageWithPopulate(repo, userID, deltaBytes, policy, false)
}

func (s *Service) cachedStructuredStorageUsageWithPopulate(repo *repository.Repository, userID string, deltaBytes int64, policy RuntimeResourcePolicy, populateCache bool) (repository.UserStorageUsage, bool, error) {
	now := time.Now()
	structuredLimit := megabytes(policy.StructuredDataMB)
	positiveDelta := max(deltaBytes, int64(0))
	hasRedis := s != nil && s.coordinator != nil && s.coordinator.HasRedis()
	if s != nil && !hasRedis && policy.AssetCount >= 20 && policy.CanvasCount >= 20 && policy.StructuredDataMB >= 10 && structuredLimit > 0 && positiveDelta < structuredLimit/10 {
		if usage, scannedAt, ok := s.storageUsageCache.getStructuredWithMeta(userID, now); ok {
			below85 := (usage.AssetCount+1)*100 < policy.AssetCount*85 &&
				(usage.CanvasCount+1)*100 < policy.CanvasCount*85 &&
				(structuredBytes(usage)+positiveDelta)*100 < structuredLimit*85
			nearLimitFresh :=
				positiveDelta < structuredLimit/20 &&
					now.Sub(scannedAt) < storageUsageNearLimitCacheTTL &&
					(usage.AssetCount+1)*100 < policy.AssetCount*98 &&
					(usage.CanvasCount+1)*100 < policy.CanvasCount*98 &&
					(structuredBytes(usage)+positiveDelta)*100 < structuredLimit*98
			if below85 || nearLimitFresh {
				return usage, true, nil
			}
		}
	}
	usage, err := repo.UserStructuredStorageUsage(userID)
	if err != nil {
		return usage, false, err
	}
	if s != nil && !hasRedis && populateCache {
		s.storageUsageCache.setStructured(userID, usage, now)
	}
	return usage, false, nil
}
