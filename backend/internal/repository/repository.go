package repository

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"yingce/backend/internal/database"
	"yingce/backend/internal/model"
)

var ErrDailyUploadLimitExceeded = errors.New("今日上传额度已用完，请明天再试")

var ErrTaskProviderRecoveryConflict = errors.New("任务正在恢复中，请稍后查看")

var ErrTaskProviderCancellationConflict = errors.New("任务正在取消中，请稍后查看")

var ErrTaskStateConflict = errors.New("任务状态已变化，请刷新后重试")

var ErrTaskLeaseLost = errors.New("任务租约已失效")

var ErrTextReplayQuotaExceeded = errors.New("文本回放额度已用完")

var ErrTextReplayClosed = errors.New("该文本任务已结束")

var ErrEmailVerificationCodeInvalid = errors.New("邮箱验证码已失效，请重新获取")

var ErrProjectAssetFolderNotEmpty = errors.New("资产文件夹不为空，无法删除")

var ErrProjectHasActiveTasks = errors.New("项目中还有进行中的任务，请等待完成后再操作")

var ErrProjectUnitShotsChanged = errors.New("镜头已被修改，请刷新后重试")

var ErrCanvasRevisionConflict = errors.New("画布已被更新，请刷新后重试")

type Repository struct {
	db                   *gorm.DB
	canvasEditProofs     []model.CanvasEditProof
	canvasChangeNotifier func(string, string)
	canvasChanges        map[canvasChange]struct{}
}

type UserStorageUsage struct {
	AssetCount      int64 `json:"assetCount"`
	AssetBytes      int64 `json:"assetBytes"`
	CanvasCount     int64 `json:"canvasCount"`
	CanvasBytes     int64 `json:"canvasBytes"`
	TaskCount       int64 `json:"taskCount"`
	TaskBytes       int64 `json:"taskBytes"`
	APICallCount    int64 `json:"apiCallCount"`
	AgentBytes      int64 `json:"agentBytes"`
	AgentLimitBytes int64 `json:"agentLimitBytes"`
	MCPBytes        int64 `json:"mcpBytes"`
	MCPLimitBytes   int64 `json:"mcpLimitBytes"`
}

var registeredAgentQuotaCallbacks sync.Map

func New(db *gorm.DB) *Repository {
	r := &Repository{db: db}
	r.registerAgentQuotaCallbacks()
	return r
}

func (r *Repository) registerAgentQuotaCallbacks() {
	if r == nil || r.db == nil {
		return
	}
	cb := r.db.Callback()
	if cb == nil {
		return
	}
	if _, loaded := registeredAgentQuotaCallbacks.LoadOrStore(cb, struct{}{}); loaded {
		return
	}
	notify := func(tx *gorm.DB) {
		if tx == nil || tx.Statement == nil {
			return
		}
		if tx.Statement.Table == "system_settings" || (tx.Statement.Schema != nil && tx.Statement.Schema.Table == "system_settings") {
			invalidateAgentHistoryQuotaCache()
		}
	}
	notifyRaw := func(tx *gorm.DB) {
		if tx == nil || tx.Statement == nil {
			return
		}
		if isRawWriteToSystemSettings(tx.Statement.SQL.String()) {
			invalidateAgentHistoryQuotaCache()
		}
	}
	if cb.Create().Get("yingce:agent_history_quota_create") == nil {
		_ = cb.Create().After("gorm:create").Register("yingce:agent_history_quota_create", notify)
	}
	if cb.Update().Get("yingce:agent_history_quota_update") == nil {
		_ = cb.Update().After("gorm:update").Register("yingce:agent_history_quota_update", notify)
	}
	if cb.Delete().Get("yingce:agent_history_quota_delete") == nil {
		_ = cb.Delete().After("gorm:delete").Register("yingce:agent_history_quota_delete", notify)
	}
	if cb.Raw().Get("yingce:agent_history_quota_raw") == nil {
		_ = cb.Raw().After("gorm:raw").Register("yingce:agent_history_quota_raw", notifyRaw)
	}
}

func isRawWriteToSystemSettings(sql string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(sql))
	if !strings.Contains(trimmed, "system_settings") {
		return false
	}
	for _, prefix := range []string{"insert", "update", "delete", "replace"} {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}

// OnSystemSettingMutation registers fixed-name GORM callbacks on the underlying *gorm.DB
// so writes to system_settings (including direct db.Save/Create/Update/Delete calls)
// immediately invalidate in-process read caches without leaking callback entries.
func (r *Repository) OnSystemSettingMutation(fn func()) {
	if r == nil || r.db == nil || fn == nil {
		return
	}
	cb := r.db.Callback()
	if cb == nil {
		return
	}
	notify := func(tx *gorm.DB) {
		if tx == nil || tx.Statement == nil {
			return
		}
		if tx.Statement.Table == "system_settings" || (tx.Statement.Schema != nil && tx.Statement.Schema.Table == "system_settings") {
			fn()
		}
	}
	notifyRaw := func(tx *gorm.DB) {
		if tx == nil || tx.Statement == nil {
			return
		}
		if isRawWriteToSystemSettings(tx.Statement.SQL.String()) {
			fn()
		}
	}
	// 使用固定回调名覆盖，防止多次构造 platform.Service 时无限追加 GORM 回调。
	if cb.Create().Get("yingce:system_setting_create") != nil {
		_ = cb.Create().Replace("yingce:system_setting_create", notify)
	} else {
		_ = cb.Create().After("gorm:create").Register("yingce:system_setting_create", notify)
	}
	if cb.Update().Get("yingce:system_setting_update") != nil {
		_ = cb.Update().Replace("yingce:system_setting_update", notify)
	} else {
		_ = cb.Update().After("gorm:update").Register("yingce:system_setting_update", notify)
	}
	if cb.Delete().Get("yingce:system_setting_delete") != nil {
		_ = cb.Delete().Replace("yingce:system_setting_delete", notify)
	} else {
		_ = cb.Delete().After("gorm:delete").Register("yingce:system_setting_delete", notify)
	}
	if cb.Raw().Get("yingce:system_setting_raw") != nil {
		_ = cb.Raw().Replace("yingce:system_setting_raw", notifyRaw)
	} else {
		_ = cb.Raw().After("gorm:raw").Register("yingce:system_setting_raw", notifyRaw)
	}
}

func (r *Repository) WithContext(ctx context.Context) *Repository {
	copy := *r
	copy.db = r.db.WithContext(ctx)
	return &copy
}

// Transaction exposes a repository scoped to one database transaction. Domain
// services use it when a canvas mutation and its receipt must commit together.
func (r *Repository) Transaction(fn func(*Repository) error) error {
	changes := make(map[canvasChange]struct{})
	err := r.db.Transaction(func(tx *gorm.DB) error {
		return fn(&Repository{db: tx, canvasEditProofs: r.canvasEditProofs, canvasChangeNotifier: r.canvasChangeNotifier, canvasChanges: changes})
	})
	if err == nil {
		for change := range changes {
			r.canvasChanged(change.userID, change.canvasID)
		}
	}
	return err
}

func (r *Repository) Dialect() string {
	return r.db.Dialector.Name()
}

func (r *Repository) ReleaseTaskLease(id string, owner string) error {
	return r.db.Model(&model.Task{}).
		Where("id = ? AND status = ? AND lease_owner = ?", id, model.TaskStatusRunning, owner).
		Updates(map[string]any{"lease_owner": "", "lease_expires_at": nil, "updated_at": time.Now()}).Error
}

// NextPrefixedID 在数据库事务中递增序列，避免 UUID/父子字符串拼接导致的不可读和不可排序 ID。
// prefix 只决定展示前缀，关联关系仍由独立外键维护。
func (r *Repository) NextPrefixedID(prefix string) (string, error) {
	return database.AllocatePrefixedID(r.db, prefix)
}

func (r *Repository) rewriteLengthSQL(query string) string {
	if r.Dialect() == "postgres" {
		query = strings.ReplaceAll(query, "length(CAST(COALESCE(", "octet_length(COALESCE(")
		query = strings.ReplaceAll(query, ", '') AS BLOB))", ", ''))")
	}
	return query
}

func (r *Repository) UserStorageUsage(userID string) (UserStorageUsage, error) {
	usage, err := r.UserCoreStorageUsage(userID)
	if err != nil {
		return usage, err
	}
	usage.MCPLimitBytes = MCPStorageLimitBytes
	if usage.AgentBytes, err = r.AgentStoredBytes(userID); err != nil {
		return usage, err
	}
	usage.MCPBytes, err = r.MCPStoredBytes(userID)
	return usage, err
}

// UserCoreStorageUsage computes asset, canvas, task and API call log storage
// counters in a single scan per table (avoiding duplicate COUNT/SUM passes and
// skipping unrelated agent/MCP storage tables).
func (r *Repository) UserCoreStorageUsage(userID string) (UserStorageUsage, error) {
	var usage UserStorageUsage
	if hasTableCached(r.db, "storage_usage_totals") {
		err := r.db.Raw(`SELECT
			COALESCE(SUM(CASE WHEN source='assets' THEN rows_used ELSE 0 END),0) AS asset_count,
			COALESCE(SUM(CASE WHEN source='assets' THEN bytes_used ELSE 0 END),0) AS asset_bytes,
			COALESCE(SUM(CASE WHEN source='canvas_projects' THEN rows_used ELSE 0 END),0) AS canvas_count,
			COALESCE(SUM(CASE WHEN source='canvas_projects' THEN bytes_used ELSE 0 END),0) AS canvas_bytes,
			COALESCE(SUM(CASE WHEN source='tasks' THEN rows_used ELSE 0 END),0) AS task_count,
			COALESCE(SUM(CASE WHEN source IN ('tasks','task_logs','task_text_delta','results','api_call_logs') THEN bytes_used ELSE 0 END),0) AS task_bytes,
			COALESCE(SUM(CASE WHEN source='api_call_logs' THEN rows_used ELSE 0 END),0) AS api_call_count
			FROM storage_usage_totals WHERE user_id = ?`, userID).Scan(&usage).Error
		return usage, err
	}
	query := r.rewriteLengthSQL(`
		SELECT
			a.asset_count,
			a.asset_bytes,
			c.canvas_count,
			c.canvas_bytes,
			t.task_count,
			(t.task_bytes + tl.log_bytes + res.result_bytes + td.delta_bytes + acl.api_bytes) AS task_bytes,
			acl.api_call_count
		FROM
			(SELECT COUNT(*) AS asset_count, COALESCE(SUM(length(CAST(COALESCE(payload_json, '') AS BLOB))), 0) AS asset_bytes FROM assets WHERE user_id = ?) a,
			(SELECT COUNT(*) AS canvas_count, COALESCE(SUM(length(CAST(COALESCE(payload_json, '') AS BLOB))), 0) AS canvas_bytes FROM canvas_projects WHERE user_id = ?) c,
			(SELECT COUNT(*) AS task_count, COALESCE(SUM(length(CAST(COALESCE(prompt, '') AS BLOB)) + length(CAST(COALESCE(input_json, '') AS BLOB)) + length(CAST(COALESCE(result_json, '') AS BLOB)) + length(CAST(COALESCE(media_recovery_json, '') AS BLOB)) + length(CAST(COALESCE(text_draft, '') AS BLOB)) + length(CAST(COALESCE(error, '') AS BLOB))), 0) AS task_bytes FROM tasks WHERE user_id = ?) t,
			(SELECT COALESCE(SUM(length(CAST(COALESCE(message, '') AS BLOB)) + length(CAST(COALESCE(payload, '') AS BLOB))), 0) AS log_bytes FROM task_logs WHERE user_id = ?) tl,
			(SELECT COALESCE(SUM(length(CAST(COALESCE(url, '') AS BLOB)) + length(CAST(COALESCE(payload, '') AS BLOB))), 0) AS result_bytes FROM results WHERE user_id = ?) res,
			(SELECT COALESCE(SUM(byte_count), 0) AS delta_bytes FROM task_text_delta WHERE user_id = ?) td,
			(SELECT COUNT(*) AS api_call_count, COALESCE(SUM(length(CAST(COALESCE(path, '') AS BLOB)) + length(CAST(COALESCE(model, '') AS BLOB)) + length(CAST(COALESCE(provider_request_id, '') AS BLOB)) + length(CAST(COALESCE(error_code, '') AS BLOB)) + length(CAST(COALESCE(error, '') AS BLOB)) + length(CAST(COALESCE(upstream_url, '') AS BLOB)) + length(CAST(COALESCE(request_body, '') AS BLOB)) + length(CAST(COALESCE(response_body, '') AS BLOB)) + length(CAST(COALESCE(generation_content_json, '') AS BLOB))
				+ length(CAST(COALESCE(protocol_plugin_id, '') AS BLOB)) + length(CAST(COALESCE(protocol_plugin_name, '') AS BLOB)) + length(CAST(COALESCE(protocol_plugin_version, '') AS BLOB)) + length(CAST(COALESCE(protocol_provider_id, '') AS BLOB))), 0) AS api_bytes FROM api_call_logs WHERE user_id = ?) acl
	`)
	err := r.db.Raw(query, userID, userID, userID, userID, userID, userID, userID).Scan(&usage).Error
	return usage, err
}

// UserTaskStorageUsage computes only task and API call log quota metrics
// (single pass per table), avoiding scans of assets, canvas_projects, agent and MCP tables.
func (r *Repository) UserTaskStorageUsage(userID string) (UserStorageUsage, error) {
	var usage UserStorageUsage
	if hasTableCached(r.db, "storage_usage_totals") {
		err := r.db.Raw(`SELECT COALESCE(SUM(CASE WHEN source='tasks' THEN rows_used ELSE 0 END),0) AS task_count,
 COALESCE(SUM(CASE WHEN source='api_call_logs' THEN rows_used ELSE 0 END),0) AS api_call_count, COALESCE(SUM(bytes_used),0) AS task_bytes
 FROM storage_usage_totals WHERE user_id = ? AND source IN ('tasks','task_logs','task_text_delta','results','api_call_logs')`, userID).Scan(&usage).Error
		return usage, err
	}
	query := r.rewriteLengthSQL(`
		SELECT
			t.task_count,
			(t.task_bytes + tl.log_bytes + res.result_bytes + td.delta_bytes + acl.api_bytes) AS task_bytes,
			acl.api_call_count
		FROM
			(SELECT COUNT(*) AS task_count, COALESCE(SUM(length(CAST(COALESCE(prompt, '') AS BLOB)) + length(CAST(COALESCE(input_json, '') AS BLOB)) + length(CAST(COALESCE(result_json, '') AS BLOB)) + length(CAST(COALESCE(media_recovery_json, '') AS BLOB)) + length(CAST(COALESCE(text_draft, '') AS BLOB)) + length(CAST(COALESCE(error, '') AS BLOB))), 0) AS task_bytes FROM tasks WHERE user_id = ?) t,
			(SELECT COALESCE(SUM(length(CAST(COALESCE(message, '') AS BLOB)) + length(CAST(COALESCE(payload, '') AS BLOB))), 0) AS log_bytes FROM task_logs WHERE user_id = ?) tl,
			(SELECT COALESCE(SUM(length(CAST(COALESCE(url, '') AS BLOB)) + length(CAST(COALESCE(payload, '') AS BLOB))), 0) AS result_bytes FROM results WHERE user_id = ?) res,
			(SELECT COALESCE(SUM(byte_count), 0) AS delta_bytes FROM task_text_delta WHERE user_id = ?) td,
			(SELECT COUNT(*) AS api_call_count, COALESCE(SUM(length(CAST(COALESCE(path, '') AS BLOB)) + length(CAST(COALESCE(model, '') AS BLOB)) + length(CAST(COALESCE(provider_request_id, '') AS BLOB)) + length(CAST(COALESCE(error_code, '') AS BLOB)) + length(CAST(COALESCE(error, '') AS BLOB)) + length(CAST(COALESCE(upstream_url, '') AS BLOB)) + length(CAST(COALESCE(request_body, '') AS BLOB)) + length(CAST(COALESCE(response_body, '') AS BLOB)) + length(CAST(COALESCE(generation_content_json, '') AS BLOB))
				+ length(CAST(COALESCE(protocol_plugin_id, '') AS BLOB)) + length(CAST(COALESCE(protocol_plugin_name, '') AS BLOB)) + length(CAST(COALESCE(protocol_plugin_version, '') AS BLOB)) + length(CAST(COALESCE(protocol_provider_id, '') AS BLOB))), 0) AS api_bytes FROM api_call_logs WHERE user_id = ?) acl
	`)
	err := r.db.Raw(query, userID, userID, userID, userID, userID).Scan(&usage).Error
	return usage, err
}

// UserStructuredStorageUsage reads only the counters and payload bytes used by
// asset/canvas structured-data quotas in a single pass per table.
func (r *Repository) UserStructuredStorageUsage(userID string) (UserStorageUsage, error) {
	var usage UserStorageUsage
	if hasTableCached(r.db, "storage_usage_totals") {
		err := r.db.Raw(`SELECT COALESCE(SUM(CASE WHEN source='assets' THEN rows_used ELSE 0 END),0) AS asset_count,
 COALESCE(SUM(CASE WHEN source='assets' THEN bytes_used ELSE 0 END),0) AS asset_bytes, COALESCE(SUM(CASE WHEN source='canvas_projects' THEN rows_used ELSE 0 END),0) AS canvas_count, COALESCE(SUM(CASE WHEN source='canvas_projects' THEN bytes_used ELSE 0 END),0) AS canvas_bytes
 FROM storage_usage_totals WHERE user_id = ? AND source IN ('assets','canvas_projects')`, userID).Scan(&usage).Error
		return usage, err
	}
	query := r.rewriteLengthSQL(`
		SELECT
			a.asset_count,
			a.asset_bytes,
			c.canvas_count,
			c.canvas_bytes
		FROM
			(SELECT COUNT(*) AS asset_count, COALESCE(SUM(length(CAST(COALESCE(payload_json, '') AS BLOB))), 0) AS asset_bytes FROM assets WHERE user_id = ?) a,
			(SELECT COUNT(*) AS canvas_count, COALESCE(SUM(length(CAST(COALESCE(payload_json, '') AS BLOB))), 0) AS canvas_bytes FROM canvas_projects WHERE user_id = ?) c
	`)
	err := r.db.Raw(query, userID, userID).Scan(&usage).Error
	return usage, err
}

// Create 是低层兼容入口；业务写路径应优先使用带领域约束的显式方法。
func (r *Repository) Create(value any) error {
	return r.db.Create(value).Error
}

// Save 是低层兼容入口；涉及状态机或权限边界的写入不得绕过显式事务方法。
func (r *Repository) Save(value any) error {
	return r.db.Save(value).Error
}

func (r *Repository) LegacyTasksAfter(after string) ([]model.Task, error) {
	var tasks []model.Task
	return tasks, r.db.Where("id > ?", after).Order("id").Limit(64).Find(&tasks).Error
}

func (r *Repository) LegacyAssetsAfter(after string) ([]model.Asset, error) {
	var assets []model.Asset
	return assets, r.db.Where("id > ?", after).Order("id").Limit(64).Find(&assets).Error
}

func (r *Repository) LegacyCanvasProjectsAfter(after string) ([]model.CanvasProject, error) {
	var projects []model.CanvasProject
	return projects, r.db.Where("id > ?", after).Order("id").Limit(64).Find(&projects).Error
}

func (r *Repository) CleanupDuplicateTaskPayloads() error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.TaskLog{}).Where("length(payload) > ?", 4000).Update("payload", "").Error; err != nil {
			return err
		}
		return nil
	})
}

func (r *Repository) BackupSQLite(path string) error {
	if r.Dialect() != "sqlite" {
		return errors.New("当前数据库不是 SQLite，不能执行 SQLite 备份")
	}
	escaped := strings.ReplaceAll(path, "'", "''")
	return r.db.Exec("VACUUM INTO '" + escaped + "'").Error
}

func (r *Repository) Vacuum() error {
	if r.Dialect() != "sqlite" {
		return nil
	}
	return r.db.Exec("VACUUM").Error
}

// Delete 是低层兼容入口；删除业务数据应使用带用户/项目作用域和关联清理的显式方法。
func (r *Repository) Delete(value any, query any, args ...any) error {
	conds := append([]any{query}, args...)
	return r.db.Delete(value, conds...).Error
}
