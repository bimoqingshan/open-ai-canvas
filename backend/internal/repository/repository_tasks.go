// 生成任务的持久化：领取、租约续期、Provider 进度与终态写回。
//
// 所有「执行中」写入都带租约校验（taskLeaseWriter）：进程被新执行者接管后，旧执行者的
// 迟到写入会因租约不匹配被丢弃，避免覆盖新结果或重复扣费。

package repository

import (
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"yingce/backend/internal/model"
)

func (r *Repository) Task(id string) (*model.Task, error) {
	var task model.Task
	if err := r.db.First(&task, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &task, nil
}

// TasksByIDs 按主键批量读取任务，分片查询以兼容 SQLite 参数上限。
func (r *Repository) TasksByIDs(ids []string) (map[string]*model.Task, error) {
	result := make(map[string]*model.Task, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	unique := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	const chunkSize = 500
	for start := 0; start < len(unique); start += chunkSize {
		end := min(start+chunkSize, len(unique))
		var tasks []model.Task
		if err := r.db.Where("id IN ?", unique[start:end]).Find(&tasks).Error; err != nil {
			return nil, err
		}
		for i := range tasks {
			task := tasks[i]
			result[task.ID] = &task
		}
	}
	return result, nil
}

// TaskStatus 避免等待循环反复读取大输入、文本草稿和结果正文。
func (r *Repository) TaskStatus(id string) (model.TaskStatus, error) {
	var task model.Task
	err := r.db.Select("status").First(&task, "id = ?", id).Error
	return task.Status, err
}

func (r *Repository) TaskForUser(userID string, id string) (*model.Task, error) {
	var task model.Task
	if err := r.db.First(&task, "id = ? AND user_id = ?", id, userID).Error; err != nil {
		return nil, err
	}
	return &task, nil
}

// 详情也供生成轮询使用。只关联任务当前绑定的订单，避免每次轮询多查一次或读到重试前的订单。
func (r *Repository) TaskWithBillingForUser(userID, id string) (*model.Task, *model.BillingOrder, error) {
	var row struct {
		model.Task
		Order *model.BillingOrder `gorm:"embedded;embeddedPrefix:linked_"`
	}
	err := r.db.Model(&model.Task{}).
		Select(`tasks.*, b.id AS linked_id, b.user_id AS linked_user_id, b.team_id AS linked_team_id,
			b.status AS linked_status, b.provider_request_id AS linked_provider_request_id,
			b.amount_microcredits AS linked_amount_microcredits, b.actual_amount_microcredits AS linked_actual_amount_microcredits,
			b.refunded_amount_microcredits AS linked_refunded_amount_microcredits`).
		Joins("LEFT JOIN billing_orders b ON b.id = tasks.billing_order_id AND b.task_id = tasks.id AND b.id <> ''").
		Where("tasks.id = ? AND tasks.user_id = ?", id, userID).Take(&row).Error
	if err != nil {
		return nil, nil, err
	}
	return &row.Task, row.Order, nil
}

func (r *Repository) ActiveTaskCountForUser(userID string) (int64, error) {
	var count int64
	err := r.db.Model(&model.Task{}).Where("user_id = ? AND status IN ?", userID, []model.TaskStatus{model.TaskStatusQueued, model.TaskStatusRunning}).Count(&count).Error
	return count, err
}

func (r *Repository) ActiveTaskCountForProjectIDs(userID string, projectIDs []string) (int64, error) {
	if len(projectIDs) == 0 {
		return 0, nil
	}
	var count int64
	err := r.db.Model(&model.Task{}).
		Where("user_id = ? AND project_id IN ? AND status IN ?", userID, projectIDs, []model.TaskStatus{model.TaskStatusQueued, model.TaskStatusRunning}).
		Count(&count).Error
	return count, err
}

// 任务领取以数据库租约为真相；PostgreSQL 锁行跳过竞争任务，SQLite 继续依赖条件更新保证单实例原子性。
func (r *Repository) ClaimNextTask(owner string, leaseDuration time.Duration) (*model.Task, error) {
	var task model.Task
	now := time.Now()
	leaseExpiresAt := now.Add(leaseDuration)
	err := r.db.Transaction(func(tx *gorm.DB) error {
		query := tx.Select("id").Where("(status = ? OR (status = ? AND (lease_expires_at IS NULL OR lease_expires_at <= ?))) AND (next_poll_at IS NULL OR next_poll_at <= ?)", model.TaskStatusQueued, model.TaskStatusRunning, now, now).
			Order("created_at asc").Limit(1)
		if r.Dialect() == "postgres" {
			query = query.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"})
		}
		result := query.Find(&task)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			task = model.Task{}
			return nil
		}
		claim := tx.Model(&model.Task{}).Where("id = ?", task.ID)
		if r.Dialect() != "postgres" {
			claim = claim.Where("(status = ? OR (status = ? AND (lease_expires_at IS NULL OR lease_expires_at <= ?))) AND (next_poll_at IS NULL OR next_poll_at <= ?)", model.TaskStatusQueued, model.TaskStatusRunning, now, now)
		}
		updated := claim.
			Updates(map[string]any{
				"status": model.TaskStatusRunning,
				// 回查已被上游接收的任务时保留原进度（如“候车 · 前面 N 条”），避免每轮领取时文案来回跳。
				"stage":            gorm.Expr("CASE WHEN provider_request_id <> '' THEN stage ELSE ? END", "后端接管任务"),
				"progress":         gorm.Expr("CASE WHEN provider_request_id <> '' THEN progress ELSE ? END", 15),
				"attempts":         gorm.Expr("attempts + ?", 1),
				"started_at":       gorm.Expr("COALESCE(started_at, ?)", now),
				"lease_owner":      owner,
				"lease_expires_at": leaseExpiresAt,
				"next_poll_at":     nil,
				"updated_at":       now,
			})
		if updated.Error != nil {
			return updated.Error
		}
		if updated.RowsAffected == 0 {
			task = model.Task{}
			return nil
		}
		return tx.First(&task, "id = ?", task.ID).Error
	})
	if err != nil || task.ID == "" {
		return nil, err
	}
	return &task, nil
}

func (r *Repository) RenewTaskLease(id string, owner string, leaseDuration time.Duration) error {
	result := r.db.Model(&model.Task{}).
		Where("id = ? AND status = ? AND lease_owner = ? AND lease_expires_at > ?", id, model.TaskStatusRunning, owner, time.Now()).
		Updates(map[string]any{"lease_expires_at": time.Now().Add(leaseDuration), "updated_at": time.Now()})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrTaskLeaseLost
	}
	return nil
}

func (r *Repository) UpdateTaskProviderState(id string, providerRequestID string, pollStage string, nextPollAt *time.Time) error {
	updates := map[string]any{"poll_stage": pollStage, "next_poll_at": nextPollAt, "updated_at": time.Now()}
	if strings.TrimSpace(providerRequestID) != "" {
		updates["provider_request_id"] = strings.TrimSpace(providerRequestID)
	}
	return r.db.Model(&model.Task{}).Where("id = ?", id).Updates(updates).Error
}

func (r *Repository) UpdateTaskProviderStateIfRunning(id string, owner string, providerRequestID string, pollStage string, nextPollAt *time.Time) (bool, error) {
	updates := map[string]any{"poll_stage": pollStage, "next_poll_at": nextPollAt, "updated_at": time.Now()}
	if strings.TrimSpace(providerRequestID) != "" {
		updates["provider_request_id"] = strings.TrimSpace(providerRequestID)
	}
	query := r.db.Model(&model.Task{}).Where("id = ? AND status IN ?", id, []model.TaskStatus{model.TaskStatusQueued, model.TaskStatusRunning})
	if strings.TrimSpace(owner) != "" {
		query = taskLeaseWriter(query, owner)
	}
	result := query.Updates(updates)
	return result.RowsAffected == 1, result.Error
}

func (r *Repository) DeferRunningTaskForProviderPoll(id string, owner string, stage string, delay time.Duration) error {
	now := time.Now()
	result := taskLeaseWriter(r.db.Model(&model.Task{}), owner).
		Where("id = ? AND status = ?", id, model.TaskStatusRunning).
		Updates(map[string]any{
			"stage": stage, "error": "", "completed_at": nil, "next_poll_at": now.Add(delay),
			"lease_owner": "", "lease_expires_at": nil, "updated_at": now,
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrTaskStateConflict
	}
	return nil
}

// 人工恢复仅锁定失败任务；旧 worker 的租约可覆盖，但未过期的人工恢复租约不能并发抢占。
func (r *Repository) ClaimFailedTaskProviderRecovery(id string, userID string, owner string, leaseDuration time.Duration) error {
	now := time.Now()
	query := r.db.Model(&model.Task{}).Where(
		"id = ? AND status = ? AND (lease_owner = '' OR lease_owner NOT LIKE ? OR lease_expires_at IS NULL OR lease_expires_at <= ?)",
		id, model.TaskStatusFailed, "manual-recovery:%", now,
	)
	if strings.TrimSpace(userID) != "" {
		query = query.Where("user_id = ?", userID)
	}
	result := query.Updates(map[string]any{
		"lease_owner":      owner,
		"lease_expires_at": now.Add(leaseDuration),
		"updated_at":       now,
	})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrTaskProviderRecoveryConflict
	}
	return nil
}

func (r *Repository) ReleaseTaskProviderRecovery(id string, owner string) error {
	return r.db.Model(&model.Task{}).
		Where("id = ? AND lease_owner = ?", id, owner).
		Updates(map[string]any{"lease_owner": "", "lease_expires_at": nil, "updated_at": time.Now()}).Error
}

func (r *Repository) UpdateTaskProgress(id string, stage string, progress int) error {
	return r.db.Model(&model.Task{}).Where("id = ? AND status = ?", id, model.TaskStatusRunning).Updates(map[string]any{
		"stage": stage, "progress": progress, "updated_at": time.Now(),
	}).Error
}

func (r *Repository) UpdateTaskProgressForLease(id string, owner string, stage string, progress int) error {
	result := taskLeaseWriter(r.db.Model(&model.Task{}), owner).
		Where("id = ? AND status = ?", id, model.TaskStatusRunning).
		Updates(map[string]any{"stage": stage, "progress": progress, "updated_at": time.Now()})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrTaskStateConflict
	}
	return nil
}

// 无租约任务仅能写无租约记录；有租约的执行者必须仍持有本次领取的有效 owner。
func taskLeaseWriter(db *gorm.DB, owner string) *gorm.DB {
	if owner == "" {
		return db.Where("(lease_owner = '' OR lease_owner IS NULL)")
	}
	return db.Where("lease_owner = ? AND lease_expires_at > ?", owner, time.Now())
}

// UpdateTaskProviderProgress records upstream-reported progress without allowing
// a delayed or out-of-order poll response to move the public percentage backwards.
func (r *Repository) UpdateTaskProviderProgress(id string, progress int) error {
	progress = max(0, min(100, progress))
	return r.db.Model(&model.Task{}).Where("id = ? AND status = ?", id, model.TaskStatusRunning).Updates(map[string]any{
		"stage":      "上游生成中",
		"progress":   gorm.Expr("CASE WHEN progress < ? THEN ? ELSE progress END", progress, progress),
		"updated_at": time.Now(),
	}).Error
}

func (r *Repository) SaveTaskCompletion(task *model.Task, expected model.TaskStatus, results []model.Result) error {
	return r.SaveTaskCompletionWithRegistration(task, expected, results, nil)
}

// Registration and terminal success commit together; a failed asset write leaves
// the task recoverable and never exposes a false success to the canvas.
func (r *Repository) SaveTaskCompletionWithRegistration(task *model.Task, expected model.TaskStatus, results []model.Result, register func(*Repository) error) error {
	return r.Transaction(func(repo *Repository) error {
		tx := repo.db
		storedResultJSON := task.ResultJSON
		task.ListSummaryJSON = model.ComputeTaskListSummaryJSON(task.Type, task.InputJSON, task.ResultJSON)
		updated := taskLeaseWriter(tx.Model(&model.Task{}), task.LeaseOwner).
			Where("id = ? AND status = ?", task.ID, expected).
			Select("*").Omit("id", "created_at").Updates(task)
		if updated.Error != nil {
			return updated.Error
		}
		if updated.RowsAffected != 1 {
			return ErrTaskStateConflict
		}
		for index := range results {
			if err := tx.Create(&results[index]).Error; err != nil {
				return err
			}
		}
		if register != nil {
			if err := register(repo); err != nil {
				return err
			}
			// 版本化资产绑定可能补充结果状态；与任务终态在同一事务保存。
			if task.ResultJSON != storedResultJSON {
				summary := model.ComputeTaskListSummaryJSON(task.Type, task.InputJSON, task.ResultJSON)
				task.ListSummaryJSON = summary
				if err := tx.Model(&model.Task{}).Where("id = ?", task.ID).Updates(map[string]any{"result_json": task.ResultJSON, "list_summary_json": summary}).Error; err != nil {
					return err
				}
			}
		}
		return repo.syncTaskResourceReferences(task, true)
	})
}

func (r *Repository) UpdateTaskTerminalState(id string, owner string, expected model.TaskStatus, status model.TaskStatus, stage string, errorText string, completedAt time.Time) (bool, error) {
	result := taskLeaseWriter(r.db.Model(&model.Task{}), owner).
		Where("id = ? AND status = ?", id, expected).
		Updates(map[string]any{
			"status": status, "stage": stage, "error": errorText, "completed_at": &completedAt,
			"lease_owner": "", "lease_expires_at": nil, "updated_at": completedAt,
		})
	return result.RowsAffected == 1, result.Error
}

func (r *Repository) UpdateTaskTerminalDiagnostic(task *model.Task, completedAt time.Time) (bool, error) {
	result := taskLeaseWriter(r.db.Model(&model.Task{}), task.LeaseOwner).
		Where("id = ? AND status = ?", task.ID, model.TaskStatusRunning).
		Updates(map[string]any{
			"status": task.Status, "stage": task.Stage, "error": task.Error, "completed_at": &completedAt,
			"execution_diagnostic_json": task.ExecutionDiagnosticJSON,
			"cancellation_source":       task.CancellationSource, "cancellation_actor_id": task.CancellationActorID,
			"cancellation_requested_at": task.CancellationRequestedAt,
			"lease_owner":               "", "lease_expires_at": nil, "updated_at": completedAt,
		})
	return result.RowsAffected == 1, result.Error
}

func (r *Repository) UpdateTaskExecutionDiagnostic(userID, taskID, diagnosticJSON string) error {
	result := r.db.Model(&model.Task{}).
		Where("id = ? AND user_id = ?", taskID, userID).
		Update("execution_diagnostic_json", diagnosticJSON)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

func (r *Repository) CancelTaskIfStatus(userID string, id string, expected model.TaskStatus, now time.Time, intents ...model.TaskCancellationIntent) (bool, error) {
	query := r.db.Model(&model.Task{}).Where("id = ? AND user_id = ? AND status = ?", id, userID, expected)
	return cancelTask(query, now, intents...)
}

// CancelUncommittedTaskIfStatus 原子约束用户取消仅能在尚未提交上游生成时生效，
// 防止并发 worker 刚写入 provider_request_id/media_stage 时被用户取消覆盖并漏发上游取消。
func (r *Repository) CancelUncommittedTaskIfStatus(userID string, id string, expected model.TaskStatus, now time.Time, intent model.TaskCancellationIntent) (bool, error) {
	allowedStages := []string{"", "queued", "等待队列调度", "后端接管任务", "正在准备创作"}
	query := r.db.Model(&model.Task{}).
		Where("id = ? AND user_id = ? AND status = ? AND provider_request_id = '' AND media_stage = '' AND stage IN ?", id, userID, expected, allowedStages)
	return cancelTask(query, now, intent)
}

func (r *Repository) CancelQueuedTaskIfCurrent(task *model.Task, now time.Time, intent model.TaskCancellationIntent) (bool, error) {
	query := r.db.Model(&model.Task{}).Where("id = ? AND user_id = ? AND status = ? AND updated_at = ?", task.ID, task.UserID, model.TaskStatusQueued, task.UpdatedAt)
	return cancelTask(query, now, intent)
}

func cancelTask(query *gorm.DB, now time.Time, intents ...model.TaskCancellationIntent) (bool, error) {
	updates := map[string]any{
		"status": model.TaskStatusCancelled, "stage": "任务已取消", "error": "任务已取消", "completed_at": &now,
		"lease_owner": "", "lease_expires_at": nil, "updated_at": now,
	}
	if len(intents) > 0 {
		intent := intents[0]
		diagnostic, err := json.Marshal(intent.Diagnostic)
		if err != nil {
			return false, err
		}
		updates["cancellation_source"], updates["cancellation_actor_id"], updates["cancellation_requested_at"] = intent.Source, intent.ActorID, intent.RequestedAt
		updates["execution_diagnostic_json"] = string(diagnostic)
	}
	result := query.Updates(updates)
	return result.RowsAffected == 1, result.Error
}

// 上游取消先落库再发请求；条件更新保证并发和重复取消只有一个调用方取得发送权。
func (r *Repository) ClaimTaskProviderCancellation(userID string, id string, now time.Time) error {
	result := r.db.Model(&model.Task{}).
		Where("id = ? AND user_id = ? AND status = ? AND provider_cancel_status = ''", id, userID, model.TaskStatusCancelled).
		Updates(map[string]any{
			"provider_cancel_status":        model.ProviderCancelStatusRequested,
			"provider_cancel_attempts":      1,
			"provider_cancel_requested_at":  &now,
			"provider_cancel_next_check_at": now.Add(45 * time.Second),
			"provider_cancel_error":         "",
			"updated_at":                    now,
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrTaskProviderCancellationConflict
	}
	return nil
}

func (r *Repository) ScheduleTaskProviderCancellationCheck(id string, nextCheckAt time.Time) error {
	result := r.db.Model(&model.Task{}).
		Where("id = ? AND status = ? AND provider_cancel_status = ? AND lease_owner = ''", id, model.TaskStatusCancelled, model.ProviderCancelStatusRequested).
		Updates(map[string]any{
			"provider_cancel_next_check_at": nextCheckAt,
			"updated_at":                    time.Now(),
		})
	if result.Error != nil {
		return result.Error
	}
	return nil
}

func (r *Repository) UpdateTaskProviderCancellation(id string, expected model.ProviderCancelStatus, status model.ProviderCancelStatus, errorText string, nextCheckAt *time.Time, cancelledAt *time.Time) error {
	return r.UpdateTaskProviderCancellationWithLease(id, "", expected, status, errorText, nextCheckAt, cancelledAt)
}

func (r *Repository) UpdateTaskProviderCancellationWithLease(id string, leaseOwner string, expected model.ProviderCancelStatus, status model.ProviderCancelStatus, errorText string, nextCheckAt *time.Time, cancelledAt *time.Time) error {
	updates := map[string]any{
		"provider_cancel_status":        status,
		"provider_cancel_error":         errorText,
		"provider_cancel_next_check_at": nextCheckAt,
		"lease_owner":                   "",
		"lease_expires_at":              nil,
		"updated_at":                    time.Now(),
	}
	if cancelledAt != nil {
		updates["provider_cancelled_at"] = cancelledAt
	}
	query := r.db.Model(&model.Task{}).Where("id = ? AND status = ? AND provider_cancel_status = ?", id, model.TaskStatusCancelled, expected)
	if strings.TrimSpace(leaseOwner) != "" {
		query = query.Where("lease_owner = ?", leaseOwner)
	}
	result := query.Updates(updates)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrTaskProviderCancellationConflict
	}
	return nil
}

// 对账任务同样使用数据库租约，多实例和服务重启后只会有一个 worker 查询同一上游任务。
func (r *Repository) ClaimNextTaskProviderCancellation(owner string, leaseDuration time.Duration) (*model.Task, error) {
	var task model.Task
	now := time.Now()
	err := r.db.Transaction(func(tx *gorm.DB) error {
		query := tx.Model(&model.Task{}).Select("id").Where(
			"status = ? AND provider_cancel_status = ? AND (provider_cancel_next_check_at IS NULL OR provider_cancel_next_check_at <= ?) AND (lease_expires_at IS NULL OR lease_expires_at <= ?)",
			model.TaskStatusCancelled, model.ProviderCancelStatusRequested, now, now,
		).Order("provider_cancel_requested_at asc").Limit(1)
		if r.Dialect() == "postgres" {
			query = query.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"})
		}
		if result := query.Find(&task); result.Error != nil || result.RowsAffected == 0 {
			task = model.Task{}
			return result.Error
		}
		claim := tx.Model(&model.Task{}).Where(
			"id = ? AND status = ? AND provider_cancel_status = ? AND (lease_expires_at IS NULL OR lease_expires_at <= ?)",
			task.ID, model.TaskStatusCancelled, model.ProviderCancelStatusRequested, now,
		).Updates(map[string]any{
			"lease_owner":              owner,
			"lease_expires_at":         now.Add(leaseDuration),
			"provider_cancel_attempts": gorm.Expr("provider_cancel_attempts + 1"),
			"updated_at":               now,
		})
		if claim.Error != nil || claim.RowsAffected == 0 {
			task = model.Task{}
			return claim.Error
		}
		return tx.First(&task, "id = ?", task.ID).Error
	})
	if err != nil || task.ID == "" {
		return nil, err
	}
	return &task, nil
}

// TaskStatusesForUserIDs loads only id and status for the requested tasks.
func (r *Repository) TaskStatusesForUserIDs(userID string, ids []string) (map[string]string, error) {
	result := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	var rows []struct {
		ID     string
		Status string
	}
	if err := r.db.Model(&model.Task{}).Select("id", "status").Where("user_id = ? AND id IN ?", userID, ids).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		result[row.ID] = row.Status
	}
	return result, nil
}

// TaskDiagnosticsForUserIDs batch-loads task diagnostic columns without pulling
// multi-MB result_json/text_draft/media_recovery_json/protocol_binding_json blobs.
func (r *Repository) TaskDiagnosticsForUserIDs(userID string, ids []string) (map[string]*model.Task, error) {
	result := make(map[string]*model.Task, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	var rows []model.Task
	if err := r.db.Model(&model.Task{}).
		Select(
			"id", "user_id", "project_id", "type", "operation", "status", "stage", "error",
			"agent_run_id", "generation_id", "approval_id", "input_json",
			"execution_diagnostic_json", "provider_request_id",
			"billing_order_id", "authorized_charge_microcredits",
			"cancellation_source", "cancellation_requested_at", "created_at", "updated_at",
		).
		Where("user_id = ? AND id IN ?", userID, ids).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	for i := range rows {
		result[rows[i].ID] = &rows[i]
	}
	return result, nil
}

// TaskTraceIdentity loads only trace_id and request_id for task log correlation,
// avoiding pulling large prompt/input_json/result_json blobs on every log write.
func (r *Repository) TaskTraceIdentity(id string) (string, string, error) {
	var row struct {
		TraceID   string
		RequestID string
	}
	err := r.db.Model(&model.Task{}).Select("trace_id", "request_id").First(&row, "id = ?", id).Error
	return row.TraceID, row.RequestID, err
}

// OwnedTaskIDSet batch-checks which of the provided task IDs belong to userID
// without fetching full task payloads one by one.
func (r *Repository) OwnedTaskIDSet(userID string, taskIDs []string) (map[string]struct{}, error) {
	owned := make(map[string]struct{}, len(taskIDs))
	if userID == "" || len(taskIDs) == 0 {
		return owned, nil
	}
	var ids []string
	if err := r.db.Model(&model.Task{}).Where("user_id = ? AND id IN ?", userID, taskIDs).Pluck("id", &ids).Error; err != nil {
		return nil, err
	}
	for _, id := range ids {
		owned[id] = struct{}{}
	}
	return owned, nil
}

func (r *Repository) TasksForUserByIDs(userID string, taskIDs []string) (map[string]model.Task, error) {
	result := make(map[string]model.Task, len(taskIDs))
	if strings.TrimSpace(userID) == "" || len(taskIDs) == 0 {
		return result, nil
	}
	unique := make([]string, 0, len(taskIDs))
	seen := make(map[string]struct{}, len(taskIDs))
	for _, id := range taskIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return result, nil
	}
	for start := 0; start < len(unique); start += 200 {
		end := min(start+200, len(unique))
		var rows []model.Task
		if err := r.db.Select("id", "type", "status", "input_json").
			Where("user_id = ? AND id IN ?", userID, unique[start:end]).
			Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			result[row.ID] = row
		}
	}
	return result, nil
}

// TasksForUserDramaDetailByIDs 批量读取短剧任务详情所需字段，避免 N+1 查询及读取无关的 text_draft / media_recovery_json 大字段。
func (r *Repository) TasksForUserDramaDetailByIDs(userID string, taskIDs []string) (map[string]*model.Task, error) {
	result := make(map[string]*model.Task, len(taskIDs))
	if strings.TrimSpace(userID) == "" || len(taskIDs) == 0 {
		return result, nil
	}
	unique := make([]string, 0, len(taskIDs))
	seen := make(map[string]struct{}, len(taskIDs))
	for _, id := range taskIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return result, nil
	}
	for start := 0; start < len(unique); start += 200 {
		end := min(start+200, len(unique))
		var rows []model.Task
		if err := r.db.Select("id", "user_id", "project_id", "billing_order_id", "logical_model_id", "type", "status", "stage", "operation", "model", "prompt", "input_json", "result_json", "error", "media_stage", "media_recovery_json", "started_at", "completed_at", "created_at").
			Where("user_id = ? AND id IN ?", userID, unique[start:end]).
			Find(&rows).Error; err != nil {
			return nil, err
		}
		for index := range rows {
			row := rows[index]
			result[row.ID] = &row
		}
	}
	return result, nil
}

func (r *Repository) Tasks(userID string, limit int, projectID string, activeOnly bool) ([]model.Task, error) {
	return r.TasksWithWorkbenchKind(userID, limit, projectID, activeOnly, "")
}

func (r *Repository) TasksWithWorkbenchKind(userID string, limit int, projectID string, activeOnly bool, workbenchKind string) ([]model.Task, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	tasks, _, err := r.TasksPage(userID, limit, projectID, activeOnly, workbenchKind, nil, "")
	return tasks, err
}

func (r *Repository) TasksPage(userID string, limit int, projectID string, activeOnly bool, workbenchKind string, beforeCreatedAt *time.Time, beforeID string) ([]model.Task, bool, error) {
	if limit <= 0 {
		limit = 50
	} else if limit > 100 {
		limit = 100
	}
	baseQuery := func() *gorm.DB {
		q := r.db.Select("id, project_id, type, workbench_kind, status, stage, media_stage, CASE WHEN COALESCE(media_recovery_json, '') <> '' THEN 1 ELSE 0 END AS has_media_recovery, progress, prompt, operation, provider, model, list_summary_json, CASE WHEN COALESCE(list_summary_json, '') <> '' THEN '' ELSE input_json END AS input_json, CASE WHEN COALESCE(list_summary_json, '') <> '' THEN '' ELSE result_json END AS result_json, error, billing_order_id, provider_request_id, provider_cancel_status, provider_cancel_error, provider_cancel_attempts, provider_cancel_requested_at, provider_cancelled_at, attempts, started_at, completed_at, created_at, updated_at").
			Where("user_id = ?", userID)
		if strings.TrimSpace(projectID) != "" {
			q = q.Where("project_id = ?", strings.TrimSpace(projectID))
		}
		if activeOnly {
			q = q.Where("status IN ?", []model.TaskStatus{model.TaskStatusQueued, model.TaskStatusRunning})
		}
		if beforeCreatedAt != nil && beforeID != "" {
			q = q.Where("(created_at < ? OR (created_at = ? AND id < ?))", *beforeCreatedAt, *beforeCreatedAt, beforeID)
		}
		return q
	}
	if workbenchKind == "" {
		var tasks []model.Task
		err := baseQuery().Order("created_at desc, id desc").Limit(limit + 1).Find(&tasks).Error
		if err != nil {
			return nil, false, err
		}
		hasMore := len(tasks) > limit
		if hasMore {
			tasks = tasks[:limit]
		}
		return tasks, hasMore, nil
	}

	taskType := "canvas_" + workbenchKind
	var modern []model.Task
	if err := baseQuery().
		Where("workbench_kind = ? AND type = ?", workbenchKind, taskType).
		Order("created_at desc, id desc").Limit(limit + 1).Find(&modern).Error; err != nil {
		return nil, false, err
	}

	if !r.workbenchKindBackfilled() {
		// Legacy workbench tasks created before the workbench_kind column existed
		// have an empty workbench_kind. Scan only lightweight columns first so huge
		// result_json/media_recovery_json blobs are never transferred for non-matches.
		legacyMetaQuery := r.db.Model(&model.Task{}).
			Select("id", "input_json", "created_at").
			Where("user_id = ? AND (workbench_kind = '' OR workbench_kind IS NULL) AND type = ?", userID, taskType).
			Where("input_json LIKE ? AND input_json LIKE ?", `%"workbench"%`, `%"workbenchKind"%`)
		if strings.TrimSpace(projectID) != "" {
			legacyMetaQuery = legacyMetaQuery.Where("project_id = ?", strings.TrimSpace(projectID))
		}
		if activeOnly {
			legacyMetaQuery = legacyMetaQuery.Where("status IN ?", []model.TaskStatus{model.TaskStatusQueued, model.TaskStatusRunning})
		}
		if beforeCreatedAt != nil && beforeID != "" {
			legacyMetaQuery = legacyMetaQuery.Where("(created_at < ? OR (created_at = ? AND id < ?))", *beforeCreatedAt, *beforeCreatedAt, beforeID)
		}
		if len(modern) > limit {
			legacyMetaQuery = legacyMetaQuery.Where("created_at >= ?", modern[limit-1].CreatedAt)
		}
		var legacyCandidates []struct {
			ID        string
			InputJSON string
			CreatedAt time.Time
		}
		if err := legacyMetaQuery.Order("created_at desc, id desc").Limit((limit + 1) * 4).Scan(&legacyCandidates).Error; err != nil {
			return nil, false, err
		}
		if len(legacyCandidates) > 0 {
			matchedIDs := make([]string, 0, len(legacyCandidates))
			for _, candidate := range legacyCandidates {
				if matchesLegacyWorkbenchTaskInput(candidate.InputJSON, workbenchKind) {
					matchedIDs = append(matchedIDs, candidate.ID)
				}
			}
			if len(matchedIDs) > 0 {
				var matchedLegacy []model.Task
				if err := baseQuery().Where("id IN ?", matchedIDs).Find(&matchedLegacy).Error; err != nil {
					return nil, false, err
				}
				merged := make([]model.Task, 0, len(modern)+len(matchedLegacy))
				merged = append(merged, modern...)
				merged = append(merged, matchedLegacy...)
				sort.SliceStable(merged, func(i, j int) bool {
					if !merged[i].CreatedAt.Equal(merged[j].CreatedAt) {
						return merged[i].CreatedAt.After(merged[j].CreatedAt)
					}
					return merged[i].ID > merged[j].ID
				})
				hasMore := len(merged) > limit
				if hasMore {
					merged = merged[:limit]
				}
				return merged, hasMore, nil
			}
		}
	}
	hasMore := len(modern) > limit
	if hasMore {
		modern = modern[:limit]
	}
	return modern, hasMore, nil
}

var workbenchBackfillCache sync.Map

func (r *Repository) workbenchKindBackfilled() bool {
	if r == nil || r.db == nil {
		return false
	}
	sqlDB, err := r.db.DB()
	if err != nil || sqlDB == nil {
		return false
	}
	if cached, ok := workbenchBackfillCache.Load(sqlDB); ok {
		if done, _ := cached.(bool); done {
			return true
		}
	}
	if !hasTableCached(r.db, "schema_migrations") {
		return false
	}
	var count int64
	if err := r.db.Table("schema_migrations").Where("version >= ?", 145).Limit(1).Count(&count).Error; err != nil || count == 0 {
		return false
	}
	workbenchBackfillCache.Store(sqlDB, true)
	return true
}

func matchesLegacyWorkbenchTaskInput(inputJSON, workbenchKind string) bool {
	if strings.TrimSpace(inputJSON) == "" {
		return false
	}
	var payload struct {
		Metadata struct {
			Source        string `json:"source"`
			WorkbenchKind string `json:"workbenchKind"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(inputJSON), &payload); err != nil {
		return false
	}
	return payload.Metadata.Source == "workbench" && payload.Metadata.WorkbenchKind == workbenchKind
}

// SuccessfulWorkflowTasksForProject 返回需要补偿工作流产物的成功任务。
// 不设分页，供项目详情读取时修复浏览器中断造成的历史断点。
func (r *Repository) SuccessfulWorkflowTasksForProject(userID string, projectID string) ([]model.Task, error) {
	var tasks []model.Task
	err := r.db.Select("id", "user_id", "project_id", "type", "status", "prompt", "input_json", "result_json", "completed_at", "created_at").
		Where("user_id = ? AND project_id = ? AND status = ?", userID, projectID, model.TaskStatusSucceeded).
		Where("input_json LIKE ?", "%\"workflowStepId\"%").
		Where("NOT EXISTS (SELECT 1 FROM workflow_step_tasks wst WHERE wst.task_id = tasks.id)").
		Order("completed_at asc, created_at asc").
		Limit(100).
		Find(&tasks).Error
	return tasks, err
}

const maxTaskLogsLimit = 500

func (r *Repository) TaskLogs(userID string, taskID string) ([]model.TaskLog, error) {
	var logs []model.TaskLog
	err := r.db.Order("created_at asc").Limit(maxTaskLogsLimit).Find(&logs, "user_id = ? AND task_id = ?", userID, taskID).Error
	return logs, err
}
