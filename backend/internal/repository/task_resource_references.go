package repository

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"yingce/backend/internal/assets"
	"yingce/backend/internal/model"

	"gorm.io/gorm/clause"
)

var errTaskResourceDocument = errors.New("任务资源引用文档解析失败")

// The caller must own the task write transaction. Backfill only projects an
// existing document; a live write also protects newly attached resources.
func (r *Repository) syncTaskResourceReferences(task *model.Task, protect bool) error {
	references := make([]model.TaskResourceReference, 0)
	resourceIDs := make(map[string]struct{})
	for _, source := range []struct{ role, raw string }{
		{model.TaskResourceInput, task.InputJSON}, {model.TaskResourceResult, task.ResultJSON},
	} {
		found, err := assets.CollectDocumentResourceReferences(source.raw)
		if err != nil {
			// 兼容旧版裸定位符，不能把截断 JSON 中的单个文件链接当成完整索引。
			raw := strings.TrimSpace(source.raw)
			id := assets.ResourceID(raw)
			if _, parseErr := url.ParseRequestURI(raw); parseErr != nil || id == "" {
				return fmt.Errorf("%w (task_id=%s, role=%s): %w", errTaskResourceDocument, task.ID, source.role, err)
			}
			found = []assets.DocumentResourceReference{{ResourceID: id}}
		}
		seen := make(map[string]struct{}, len(found))
		for _, reference := range found {
			id := reference.ResourceID
			if _, exists := seen[id]; exists {
				continue
			}
			seen[id] = struct{}{}
			resourceIDs[id] = struct{}{}
			references = append(references, model.TaskResourceReference{TaskID: task.ID, ResourceID: id, Role: source.role})
		}
	}
	if protect && len(resourceIDs) > 0 && r.Dialect() == "postgres" {
		// Some task sources validate media in the worker. Protect the resources
		// visible at admission via FOR SHARE while preserving behavior for absent locators.
		sortedIDs := assets.SortedIDs(resourceIDs)
		var counts struct {
			Visible int64
			Locked  int64
		}
		if err := r.db.Raw(`
			WITH visible AS MATERIALIZED (
				SELECT id FROM resources WHERE id IN ?
			),
			locked AS (
				SELECT id FROM resources WHERE id IN (SELECT id FROM visible) ORDER BY id FOR SHARE
			)
			SELECT (SELECT COUNT(*) FROM visible) AS visible,
			       (SELECT COUNT(*) FROM locked) AS locked
		`, sortedIDs).Scan(&counts).Error; err != nil {
			return err
		}
		if counts.Locked != counts.Visible {
			return ErrResourceCleanupSetChanged
		}
	}
	if err := r.db.Where("task_id = ?", task.ID).Delete(&model.TaskResourceReference{}).Error; err != nil {
		return err
	}
	if len(references) > 0 {
		if err := r.db.CreateInBatches(references, 100).Error; err != nil {
			return err
		}
	}
	return r.db.Exec("UPDATE tasks SET resource_references_indexed = ? WHERE id = ?", true, task.ID).Error
}

func (r *Repository) resyncTaskResourceReferences(taskID string) error {
	var task model.Task
	if err := r.db.Select("id", "input_json", "result_json").First(&task, "id = ?", taskID).Error; err != nil {
		return err
	}
	return r.syncTaskResourceReferences(&task, true)
}

// 坏文档在写索引前就会失败，保留为未索引并在提交同批正常记录后报告。
// 游标到尾部归零，修复后的历史任务可在下一轮重新处理。
func (r *Repository) BackfillTaskResourceReferences(afterID string, limit int) (string, error) {
	var nextID string
	var invalid []error
	err := r.Transaction(func(tx *Repository) error {
		var tasks []model.Task
		query := tx.db.Select("id", "input_json", "result_json").Where("resource_references_indexed = false").Order("id").Limit(limit)
		if afterID != "" {
			query = query.Where("id > ?", afterID)
		}
		if tx.Dialect() == "postgres" {
			query = query.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"})
		}
		if err := query.Find(&tasks).Error; err != nil {
			return err
		}
		for i := range tasks {
			if err := tx.syncTaskResourceReferences(&tasks[i], false); err != nil {
				if !errors.Is(err, errTaskResourceDocument) {
					return err
				}
				invalid = append(invalid, err)
			}
		}
		if len(tasks) > 0 && len(tasks) == limit {
			nextID = tasks[len(tasks)-1].ID
		}
		return nil
	})
	if err != nil {
		return afterID, err
	}
	return nextID, errors.Join(invalid...)
}

// Read indexed and pending tasks in one statement so a backfill commit cannot
// move a task from one branch to the other between reads.
func (r *Repository) taskResourceReferences(userID string, resourceIDs []string) ([]ResourceDirectReference, error) {
	if len(resourceIDs) == 0 {
		return nil, nil
	}
	type candidate struct {
		ID, Title, ResourceID, TaskResourceRole, InputJSON, ResultJSON string
		TaskStatus                                                     model.TaskStatus
	}
	var rows []candidate
	err := r.db.Raw(`
		SELECT t.id, t.prompt AS title, t.status AS task_status, ref.resource_id, ref.role AS task_resource_role,
		       '' AS input_json, '' AS result_json
		FROM task_resource_references ref JOIN tasks t ON t.id = ref.task_id
		WHERE t.user_id = ? AND t.resource_references_indexed = true AND ref.resource_id IN ?
		UNION ALL
		SELECT id, prompt AS title, status AS task_status, '', '', COALESCE(input_json, ''), COALESCE(result_json, '')
		FROM tasks WHERE user_id = ? AND resource_references_indexed = false`, userID, resourceIDs, userID).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	wanted := make(map[string]struct{}, len(resourceIDs))
	for _, id := range resourceIDs {
		wanted[id] = struct{}{}
	}
	var result []ResourceDirectReference
	for _, row := range rows {
		ref := ResourceDirectReference{Kind: "任务", ID: row.ID, Title: row.Title, TaskStatus: row.TaskStatus, ResourceID: row.ResourceID, TaskResourceRole: row.TaskResourceRole}
		if row.ResourceID != "" {
			result = append(result, ref)
			continue
		}
		for _, source := range []struct{ role, raw string }{
			{model.TaskResourceInput, row.InputJSON}, {model.TaskResourceResult, row.ResultJSON},
		} {
			for id := range assets.DocumentReferencedIDs(source.raw, wanted) {
				ref.ResourceID, ref.TaskResourceRole = id, source.role
				result = append(result, ref)
			}
		}
	}
	return result, nil
}

func (reference ResourceDirectReference) BlocksAssetDelete() bool {
	// 仅素材删除按任务当前状态放行；孤儿清理仍需保护所有输入和产物。
	return !reference.TaskStatus.IsTerminal()
}

func (r *Repository) requireNoTaskResourceReferences(resources []model.Resource) error {
	resourceIDsByUser := make(map[string][]string)
	for _, resource := range resources {
		resourceIDsByUser[resource.UserID] = append(resourceIDsByUser[resource.UserID], resource.ID)
	}
	for userID, ids := range resourceIDsByUser {
		references, err := r.taskResourceReferences(userID, ids)
		if err != nil {
			return err
		}
		if len(references) > 0 {
			return ErrResourceCleanupStillReferenced
		}
	}
	return nil
}
