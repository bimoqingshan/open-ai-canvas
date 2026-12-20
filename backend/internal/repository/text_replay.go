package repository

import (
	"strings"
	"time"

	"yingce/backend/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const textReplayCleanupBatchSize = 200

func joinTextDeltas(items []model.TaskTextDelta) string {
	totalLen := 0
	for _, item := range items {
		totalLen += len(item.Content)
	}
	var b strings.Builder
	b.Grow(totalLen)
	for _, item := range items {
		b.WriteString(item.Content)
	}
	return b.String()
}

type TextReplayLimits struct {
	MaxTaskBytes  int64
	MaxUserBytes  int64
	MaxTaskEvents int64
}

type TextReplayStats struct {
	EventCount int64      `json:"eventCount"`
	TaskCount  int64      `json:"taskCount"`
	ByteCount  int64      `json:"byteCount"`
	OldestAt   *time.Time `json:"oldestAt,omitempty"`
}

func (r *Repository) AppendTaskTextDelta(userID string, taskID string, content string, expiresAt time.Time, limits TextReplayLimits) (*model.TaskTextDelta, error) {
	var created model.TaskTextDelta
	err := r.db.Transaction(func(tx *gorm.DB) error {
		var task model.Task
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "user_id", "status").First(&task, "id = ? AND user_id = ?", taskID, userID).Error; err != nil {
			return err
		}
		if task.Status == model.TaskStatusSucceeded || task.Status == model.TaskStatusFailed || task.Status == model.TaskStatusCancelled {
			return ErrTextReplayClosed
		}
		var taskUsage struct {
			Count int64
			Bytes int64
			Max   int64
		}
		if err := tx.Model(&model.TaskTextDelta{}).Select("count(*) AS count, COALESCE(sum(byte_count), 0) AS bytes, COALESCE(max(sequence), 0) AS max").Where("task_id = ?", taskID).Scan(&taskUsage).Error; err != nil {
			return err
		}
		var userBytes int64
		if err := tx.Model(&model.TaskTextDelta{}).Select("COALESCE(sum(byte_count), 0)").Where("user_id = ?", userID).Scan(&userBytes).Error; err != nil {
			return err
		}
		incoming := int64(len([]byte(content)))
		if taskUsage.Count+1 > limits.MaxTaskEvents || taskUsage.Bytes+incoming > limits.MaxTaskBytes || userBytes+incoming > limits.MaxUserBytes {
			return ErrTextReplayQuotaExceeded
		}
		created = model.TaskTextDelta{ID: newRepositoryID(), UserID: userID, TaskID: taskID, Sequence: taskUsage.Max + 1, Content: content, ByteCount: incoming, CreatedAt: time.Now(), ExpiresAt: expiresAt}
		return tx.Create(&created).Error
	})
	return &created, err
}

func (r *Repository) TaskTextDeltas(userID string, taskID string, after int64, limit int) ([]model.TaskTextDelta, error) {
	items, _, err := r.TaskTextDeltasPage(userID, taskID, after, limit)
	return items, err
}

func (r *Repository) TaskTextDeltasPage(userID string, taskID string, after int64, limit int) ([]model.TaskTextDelta, bool, error) {
	var items []model.TaskTextDelta
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	err := r.db.Where("user_id = ? AND task_id = ? AND sequence > ?", userID, taskID, after).Order("sequence asc").Limit(limit + 1).Find(&items).Error
	if err != nil {
		return nil, false, err
	}
	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	return items, hasMore, nil
}

func (r *Repository) CompactTaskTextDeltas(taskID string, expiresAt time.Time, keepDraft bool) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		var task model.Task
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&task, "id = ?", taskID).Error; err != nil {
			return err
		}
		if keepDraft {
			var items []model.TaskTextDelta
			if err := tx.Select("content").Where("task_id = ?", taskID).Order("sequence asc").Find(&items).Error; err != nil {
				return err
			}
			if task.TextDraft == "" {
				task.TextDraft = joinTextDeltas(items)
				if err := tx.Model(&task).Update("text_draft", task.TextDraft).Error; err != nil {
					return err
				}
			}
		}
		return tx.Model(&model.TaskTextDelta{}).Where("task_id = ?", taskID).Update("expires_at", expiresAt).Error
	})
}

func (r *Repository) CleanupTaskTextDeltas(now time.Time) (int64, error) {
	var deleted int64
	for {
		var taskIDs []string
		if err := r.db.Model(&model.TaskTextDelta{}).
			Where("expires_at <= ?", now).
			Distinct("task_id").
			Order("task_id asc").
			Limit(textReplayCleanupBatchSize).
			Pluck("task_id", &taskIDs).Error; err != nil {
			return deleted, err
		}
		if len(taskIDs) == 0 {
			break
		}
		var batchDeleted int64
		err := r.db.Transaction(func(tx *gorm.DB) error {
			var tasks []model.Task
			if err := tx.Select("id", "status", "text_draft").Where("id IN ?", taskIDs).Find(&tasks).Error; err != nil {
				return err
			}
			var draftTaskIDs []string
			for i := range tasks {
				task := &tasks[i]
				if task.TextDraft == "" && (task.Status == model.TaskStatusFailed || task.Status == model.TaskStatusCancelled) {
					draftTaskIDs = append(draftTaskIDs, task.ID)
				}
			}
			if len(draftTaskIDs) > 0 {
				var allItems []model.TaskTextDelta
				if err := tx.Select("task_id", "content", "sequence").Where("task_id IN ?", draftTaskIDs).Order("task_id asc, sequence asc").Find(&allItems).Error; err != nil {
					return err
				}
				deltasByTask := make(map[string][]model.TaskTextDelta, len(draftTaskIDs))
				for _, item := range allItems {
					deltasByTask[item.TaskID] = append(deltasByTask[item.TaskID], item)
				}
				for i := range tasks {
					task := &tasks[i]
					if task.TextDraft != "" || (task.Status != model.TaskStatusFailed && task.Status != model.TaskStatusCancelled) {
						continue
					}
					task.TextDraft = joinTextDeltas(deltasByTask[task.ID])
					if err := tx.Model(task).Update("text_draft", task.TextDraft).Error; err != nil {
						return err
					}
				}
			}
			result := tx.Where("task_id IN ? AND expires_at <= ?", taskIDs, now).Delete(&model.TaskTextDelta{})
			batchDeleted = result.RowsAffected
			return result.Error
		})
		if err != nil {
			return deleted, err
		}
		deleted += batchDeleted
		if batchDeleted == 0 {
			break
		}
	}
	for {
		var orphanTaskIDs []string
		if err := r.db.Model(&model.TaskTextDelta{}).
			Where("NOT EXISTS (SELECT 1 FROM tasks WHERE tasks.id = task_text_delta.task_id)").
			Distinct("task_id").
			Order("task_id asc").
			Limit(textReplayCleanupBatchSize).
			Pluck("task_id", &orphanTaskIDs).Error; err != nil {
			return deleted, err
		}
		if len(orphanTaskIDs) == 0 {
			break
		}
		result := r.db.Where("task_id IN ? AND NOT EXISTS (SELECT 1 FROM tasks WHERE tasks.id = task_text_delta.task_id)", orphanTaskIDs).Delete(&model.TaskTextDelta{})
		if result.Error != nil {
			return deleted, result.Error
		}
		deleted += result.RowsAffected
		if result.RowsAffected == 0 {
			break
		}
	}
	return deleted, nil
}

// CompleteTextReplayTask 把前端自管的 text_replay 任务原子收尾：写入最终正文并置为 succeeded。
// 条件更新保证只有仍处于 text_replay 状态的任务能被收尾，避免重复完成。
func (r *Repository) CompleteTextReplayTask(userID string, taskID string, resultJSON string, now time.Time) (bool, error) {
	completed := false
	err := r.Transaction(func(tx *Repository) error {
		result := tx.db.Model(&model.Task{}).
			Where("id = ? AND user_id = ? AND status = ?", taskID, userID, model.TaskStatusTextReplay).
			Updates(map[string]any{
				"status": model.TaskStatusSucceeded, "stage": "已完成", "progress": 100,
				"result_json": resultJSON, "list_summary_json": "", "text_draft": "",
				"error": "", "completed_at": &now,
				"lease_owner": "", "lease_expires_at": nil, "updated_at": now,
			})
		if result.Error != nil || result.RowsAffected == 0 {
			return result.Error
		}
		if err := tx.resyncTaskResourceReferences(taskID); err != nil {
			return err
		}
		completed = true
		return nil
	})
	return completed && err == nil, err
}

func (r *Repository) DeleteUserTaskTextDeltas(userID string) error {
	return r.db.Delete(&model.TaskTextDelta{}, "user_id = ?", userID).Error
}

func (r *Repository) TextReplayStats() (TextReplayStats, error) {
	var stats TextReplayStats
	err := r.db.Model(&model.TaskTextDelta{}).Select("count(*) AS event_count, count(DISTINCT task_id) AS task_count, COALESCE(sum(byte_count), 0) AS byte_count, min(created_at) AS oldest_at").Scan(&stats).Error
	return stats, err
}
