package database

import (
	"yingce/backend/internal/model"

	"gorm.io/gorm"
)

func migrateTaskAndCloudAgentPartialIndexesV154(db *gorm.DB) error {
	var specs []concurrentIndexSpec
	if hasAllColumns(db, &model.Task{}, "id", "updated_at", "media_recovery_json", "status") {
		specs = append(specs, concurrentIndexSpec{
			entity: &model.Task{},
			name:   "idx_tasks_pending_media_checkpoint",
			body:   "ON tasks (id, updated_at) WHERE media_recovery_json IS NOT NULL AND media_recovery_json <> '' AND status IN ('queued', 'running', 'failed')",
		})
	}
	if hasAllColumns(db, &model.CloudAgentExecution{}, "id", "status", "cleanup_pending") {
		specs = append(specs, concurrentIndexSpec{
			entity: &model.CloudAgentExecution{},
			name:   "idx_cloud_agent_executions_active_recovery",
			body:   "ON cloud_agent_executions (id) WHERE status IN ('running', 'queued') OR cleanup_pending = true",
		})
	}
	if len(specs) == 0 {
		return nil
	}
	return ensureConcurrentIndexes(db, specs)
}
