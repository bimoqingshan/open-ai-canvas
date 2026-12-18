package repository

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"yingce/backend/internal/kernel"
	"yingce/backend/internal/model"
)

const DefaultAgentMaxRunsPerUser = 5

// Release a carrier whose first checkpoint could not fit. A concurrent successful
// initializer wins: its execution/ready marker prevents this terminal update.
func (r *Repository) FailCloudAgentReservation(userID, id, message string) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := New(tx).beginAgentStorageWrite(userID); err != nil {
			return err
		}
		return tx.Model(&model.Task{}).
			Where("id = ? AND user_id = ? AND operation = 'cloud_agent' AND agent_execution_ready = false", id, userID).
			Where("NOT EXISTS (SELECT 1 FROM cloud_agent_executions e WHERE e.id = tasks.id AND e.user_id = tasks.user_id)").
			Updates(map[string]any{"status": model.TaskStatusFailed, "error": message, "updated_at": time.Now()}).Error
	})
}

func enforceAgentRunLimit(tx *gorm.DB, task *model.Task, configured []int) error {
	if task.Operation != "cloud_agent" {
		return nil
	}
	limit := DefaultAgentMaxRunsPerUser
	if len(configured) > 0 {
		limit = configured[0]
	}
	if task.UserID == "" || limit < 1 || limit > 64 {
		return gorm.ErrInvalidData
	}
	if err := lockAgentRunAdmissions(tx, task.UserID); err != nil {
		return err
	}
	var count int64
	err := tx.Raw(`SELECT COUNT(*) FROM tasks t
		LEFT JOIN cloud_agent_executions e ON e.id = t.id AND e.user_id = t.user_id
		WHERE t.user_id = ? AND t.operation = 'cloud_agent' AND (
		(e.id IS NOT NULL AND (e.status NOT IN ('completed', 'failed', 'cancelled', 'rejected') OR e.cleanup_pending = true))
		OR (e.id IS NULL AND t.agent_execution_ready = false AND t.status NOT IN ('succeeded', 'failed', 'cancelled'))
		)`, task.UserID).Scan(&count).Error
	if err != nil {
		return err
	}
	if count >= int64(limit) {
		return kernel.QuotaExceeded(fmt.Sprintf("每个账号最多保留 %d 个进行中的 Agent 对话（含排队和等待确认），请先完成或停止已有对话", limit))
	}
	return nil
}

func lockAgentRunAdmissions(tx *gorm.DB, userID string) error {
	switch tx.Dialector.Name() {
	case "postgres":
		return tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?)::bigint)", "agent-runs:"+userID).Error
	case "sqlite":
		return tx.Exec("UPDATE tasks SET progress = progress WHERE 1 = 0").Error
	default:
		return gorm.ErrInvalidData
	}
}

// beginAgentStorageWrite must run inside the write transaction, before changing
// payloads. PostgreSQL locks per user across backend instances; SQLite obtains its write
// lock before taking a read snapshot. Global pruning takes a global lock only on overflow.
func (r *Repository) beginAgentStorageWrite(userID string) error {
	if userID == "" {
		return gorm.ErrInvalidData
	}
	switch r.Dialect() {
	case "postgres":
		if err := r.db.Exec("SELECT pg_advisory_xact_lock(hashtext(?)::bigint)", "agent-storage:"+userID).Error; err != nil {
			return err
		}
	case "sqlite":
		if err := r.db.Exec("UPDATE agent_storage_usages SET stored_bytes = stored_bytes WHERE 1 = 0").Error; err != nil {
			return err
		}
	default:
		return gorm.ErrInvalidData
	}
	return r.ensureAgentStorageUsage(userID)
}

func (r *Repository) ensureAgentStorageUsage(userID string) error {
	var usage model.AgentStorageUsage
	err := r.db.First(&usage, "user_id = ?", userID).Error
	if err == nil {
		return nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	used, err := r.agentPayloadBytes(userID)
	if err != nil {
		return err
	}
	return r.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}},
		DoNothing: true,
	}).Create(&model.AgentStorageUsage{UserID: userID, StoredBytes: used, UpdatedAt: time.Now()}).Error
}

func (r *Repository) changeAgentStoredBytes(userID string, delta int64) error {
	if delta == 0 {
		return nil
	}
	q := r.db.Model(&model.AgentStorageUsage{}).Where("user_id = ?", userID)
	var limit int64
	var globalLimit int64
	if delta > 0 {
		quota, err := r.storedAgentHistoryQuota()
		if err != nil {
			return err
		}
		limit, err = quota.LimitBytes()
		if err != nil {
			return err
		}
		globalLimit, err = quota.GlobalLimitBytes()
		if err != nil {
			return err
		}
		q = q.Where("stored_bytes <= ?", limit-delta)
	} else {
		q = q.Where("stored_bytes >= ?", -delta)
	}
	result := q.Updates(map[string]any{"stored_bytes": gorm.Expr("stored_bytes + ?", delta), "updated_at": time.Now()})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		if delta < 0 {
			return fmt.Errorf("Agent storage accounting is inconsistent")
		}
		// Make room from old terminal runs before rejecting a new write. The
		// current run is excluded by the age cutoff, so its checkpoint transaction
		// cannot compact its own rows while they are still being assembled.
		if _, compactErr := r.compactOldestCloudAgentHistoryLocked(userID, time.Now().Add(-time.Minute), delta); compactErr != nil {
			return compactErr
		} else {
			result = q.Updates(map[string]any{"stored_bytes": gorm.Expr("stored_bytes + ?", delta), "updated_at": time.Now()})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected == 1 {
				return r.enforceGlobalAgentStorageLimit(userID, delta, globalLimit)
			}
		}
		return &kernel.AppError{Status: kernel.CodeForbidden, Code: kernel.CodeQuotaExceeded, Reason: kernel.ReasonAgentHistoryCapacityExceeded,
			Message: fmt.Sprintf("本次写入将超过账号 Agent 历史的 %d MiB 上限。请联系管理员调高 Agent 历史额度或清理历史；购买文件空间不会增加此额度。", limit>>20)}
	}
	if delta > 0 {
		return r.enforceGlobalAgentStorageLimit(userID, delta, globalLimit)
	}
	return nil
}

const (
	agentHistoryQuotaCacheTTL   = 2 * time.Second
	agentGlobalStorageCacheTTL  = 10 * time.Second
	agentGlobalCacheMinLimit    = 16 << 20
	agentGlobalCacheSafePercent = 85
	maxAgentQuotaCacheEntries   = 256
)

type cachedAgentHistoryQuota struct {
	quota     model.AgentHistoryQuota
	expiresAt time.Time
}

type cachedAgentGlobalStorage struct {
	total     int64
	expiresAt time.Time
}

var (
	agentHistoryQuotaCacheMu sync.Mutex
	agentHistoryQuotaCache   = map[gorm.ConnPool]cachedAgentHistoryQuota{}

	agentGlobalStorageCacheMu sync.Mutex
	agentGlobalStorageCache   = map[gorm.ConnPool]cachedAgentGlobalStorage{}
)

func invalidateAgentHistoryQuotaCache() {
	agentHistoryQuotaCacheMu.Lock()
	clear(agentHistoryQuotaCache)
	agentHistoryQuotaCacheMu.Unlock()
}

func invalidateAgentGlobalStorageCache(db *gorm.DB) {
	if db == nil || db.Config == nil || db.Config.ConnPool == nil {
		return
	}
	agentGlobalStorageCacheMu.Lock()
	delete(agentGlobalStorageCache, db.Config.ConnPool)
	agentGlobalStorageCacheMu.Unlock()
}

func (r *Repository) enforceGlobalAgentStorageLimit(callerUserID string, delta int64, globalLimit int64) error {
	var pool gorm.ConnPool
	if r.db != nil && r.db.Config != nil {
		pool = r.db.Config.ConnPool
	}
	if pool != nil && globalLimit >= agentGlobalCacheMinLimit && delta > 0 && delta < globalLimit/10 {
		now := time.Now()
		agentGlobalStorageCacheMu.Lock()
		if cached, ok := agentGlobalStorageCache[pool]; ok && now.Before(cached.expiresAt) {
			if (cached.total+delta)*100 < globalLimit*agentGlobalCacheSafePercent {
				cached.total += delta
				agentGlobalStorageCache[pool] = cached
				agentGlobalStorageCacheMu.Unlock()
				return nil
			}
		}
		agentGlobalStorageCacheMu.Unlock()
	}

	var total int64
	if err := r.db.Model(&model.AgentStorageUsage{}).Select("COALESCE(SUM(stored_bytes), 0)").Scan(&total).Error; err != nil {
		return err
	}
	if total <= globalLimit {
		if pool != nil {
			agentGlobalStorageCacheMu.Lock()
			if len(agentGlobalStorageCache) >= maxAgentQuotaCacheEntries {
				clear(agentGlobalStorageCache)
			}
			agentGlobalStorageCache[pool] = cachedAgentGlobalStorage{total: total, expiresAt: time.Now().Add(agentGlobalStorageCacheTTL)}
			agentGlobalStorageCacheMu.Unlock()
		}
		return nil
	}
	if r.Dialect() == "postgres" {
		var locked bool
		if err := r.db.Raw("SELECT pg_try_advisory_xact_lock(hashtext(?)::bigint)", "agent-storage:global").Scan(&locked).Error; err != nil {
			return err
		}
		if !locked {
			return &kernel.AppError{Status: kernel.CodeForbidden, Code: kernel.CodeQuotaExceeded, Reason: kernel.ReasonAgentHistoryCapacityExceeded,
				Message: fmt.Sprintf("平台 Agent 热历史池已达到 %d MiB 上限，请整理或删除历史", globalLimit>>20)}
		}
		if err := r.db.Model(&model.AgentStorageUsage{}).Select("COALESCE(SUM(stored_bytes), 0)").Scan(&total).Error; err != nil {
			return err
		}
		if total <= globalLimit {
			return nil
		}
	}
	if _, err := r.compactOldestCloudAgentHistoryGlobalLocked(callerUserID, time.Now().Add(-time.Minute), total-globalLimit); err != nil {
		return err
	}
	invalidateAgentGlobalStorageCache(r.db)
	if err := r.db.Model(&model.AgentStorageUsage{}).Select("COALESCE(SUM(stored_bytes), 0)").Scan(&total).Error; err != nil {
		return err
	}
	if total <= globalLimit {
		if pool != nil {
			agentGlobalStorageCacheMu.Lock()
			agentGlobalStorageCache[pool] = cachedAgentGlobalStorage{total: total, expiresAt: time.Now().Add(agentGlobalStorageCacheTTL)}
			agentGlobalStorageCacheMu.Unlock()
		}
		return nil
	}
	return &kernel.AppError{Status: kernel.CodeForbidden, Code: kernel.CodeQuotaExceeded, Reason: kernel.ReasonAgentHistoryCapacityExceeded,
		Message: fmt.Sprintf("平台 Agent 热历史池已达到 %d MiB 上限，请整理或删除历史", globalLimit>>20)}
}

func (r *Repository) agentHistoryGlobalLimitBytes() (int64, error) {
	quota, err := r.storedAgentHistoryQuota()
	if err != nil {
		return 0, err
	}
	return quota.GlobalLimitBytes()
}

func (r *Repository) storedAgentHistoryQuota() (model.AgentHistoryQuota, error) {
	var pool gorm.ConnPool
	if r != nil && r.db != nil && r.db.Config != nil {
		pool = r.db.Config.ConnPool
	}
	if pool != nil {
		now := time.Now()
		agentHistoryQuotaCacheMu.Lock()
		if cached, ok := agentHistoryQuotaCache[pool]; ok && now.Before(cached.expiresAt) {
			agentHistoryQuotaCacheMu.Unlock()
			return cached.quota, nil
		}
		agentHistoryQuotaCacheMu.Unlock()
	}
	policy := struct{ Resource model.AgentHistoryQuota }{Resource: model.AgentHistoryQuota{AgentHistoryMB: model.DefaultAgentHistoryMB}}
	setting, err := r.SystemSettingOptional(model.RuntimePolicySettingKey)
	if err != nil {
		return policy.Resource, err
	}
	if setting != nil {
		if err := json.Unmarshal([]byte(setting.ValueJSON), &policy); err != nil {
			return model.AgentHistoryQuota{}, fmt.Errorf("读取 Agent 历史额度失败: %w", err)
		}
	}
	if pool != nil {
		agentHistoryQuotaCacheMu.Lock()
		if len(agentHistoryQuotaCache) >= maxAgentQuotaCacheEntries {
			clear(agentHistoryQuotaCache)
		}
		agentHistoryQuotaCache[pool] = cachedAgentHistoryQuota{quota: policy.Resource, expiresAt: time.Now().Add(agentHistoryQuotaCacheTTL)}
		agentHistoryQuotaCacheMu.Unlock()
	}
	return policy.Resource, nil
}

// AgentStoredBytes reads the ledger once initialized, including pre-upgrade
// payloads. A missing ledger is measured, never silently reported as zero.
func (r *Repository) AgentStoredBytes(userID string) (int64, error) {
	var usage model.AgentStorageUsage
	err := r.db.First(&usage, "user_id = ?", userID).Error
	if err == nil {
		return usage.StoredBytes, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, err
	}
	return r.agentPayloadBytes(userID)
}

func (r *Repository) agentPayloadBytes(userID string) (int64, error) {
	var total int64
	for _, field := range []struct{ table, column string }{
		{"cloud_agent_executions", "state_json"},
		{"cloud_agent_pi_sessions", "session_jsonl"},
		{"cloud_agent_event_records", "event_json"},
		{"cloud_agent_message_records", "message_json"},
		{"cloud_agent_canvas_mutations", "before_json"},
	} {
		length := "length(CAST(COALESCE(" + field.column + ", '') AS BLOB))"
		if r.Dialect() == "postgres" {
			length = "octet_length(COALESCE(" + field.column + ", ''))"
		}
		var size int64
		if err := r.db.Table(field.table).Select("COALESCE(SUM("+length+"), 0)").Where("user_id = ?", userID).Scan(&size).Error; err != nil {
			return 0, err
		}
		total += size
	}
	return total, nil
}
