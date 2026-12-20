package database

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"yingce/backend/internal/model"
)

func migrateV156PreTxIndexes(db *gorm.DB) error {
	var specs []concurrentIndexSpec
	if hasAllColumns(db, &model.CloudAgentExecution{}, "user_id", "conversation_id", "created_at", "id") {
		specs = append(specs, concurrentIndexSpec{
			entity: &model.CloudAgentExecution{},
			name:   "idx_cloud_agent_executions_user_conv_created",
			body:   "ON cloud_agent_executions (user_id, conversation_id, created_at DESC, id DESC)",
		})
	}
	if hasAllColumns(db, &model.CloudAgentExecution{}, "user_id", "status", "cleanup_pending", "updated_at", "id") {
		specs = append(specs, concurrentIndexSpec{
			entity: &model.CloudAgentExecution{},
			name:   "idx_cloud_agent_executions_user_completed_updated",
			body:   "ON cloud_agent_executions (user_id, updated_at DESC, id DESC) WHERE status = 'completed' AND cleanup_pending = false",
		})
	}
	if hasAllColumns(db, &model.LoginLog{}, "created_at", "id") {
		specs = append(specs, concurrentIndexSpec{
			entity: &model.LoginLog{},
			name:   "idx_login_logs_created_id",
			body:   "ON login_logs (created_at DESC, id DESC)",
		})
	}
	if len(specs) == 0 {
		return nil
	}
	return ensureConcurrentIndexes(db, specs)
}

func migrateV156InTx(tx *gorm.DB) error {
	baseTx := tx.Session(&gorm.Session{NewDB: true})
	if err := baseTx.AutoMigrate(&model.APICallLogResource{}); err != nil {
		return err
	}
	if baseTx.Migrator().HasTable(&model.CloudAgentExecution{}) && baseTx.Migrator().HasColumn(&model.CloudAgentExecution{}, "conversation_id") {
		if err := baseTx.Exec("UPDATE cloud_agent_executions SET conversation_id = id WHERE conversation_id = '' OR conversation_id IS NULL").Error; err != nil {
			return err
		}
	}
	if !baseTx.Migrator().HasTable(&model.ApiCallLog{}) || !baseTx.Migrator().HasColumn(&model.ApiCallLog{}, "generation_content_json") {
		return nil
	}
	const batchSize = 200
	lastID := ""
	for {
		var logs []struct {
			ID                    string
			UserID                string
			GenerationContentJSON string
		}
		err := baseTx.Table("api_call_logs").
			Select("id, user_id, generation_content_json").
			Where("id > ? AND capability = ? AND request_kind = ? AND generation_content_json <> ''", lastID, "video", "create").
			Order("id ASC").
			Limit(batchSize).
			Scan(&logs).Error
		if err != nil {
			return err
		}
		if len(logs) == 0 {
			break
		}
		var rows []model.APICallLogResource
		for _, item := range logs {
			for _, resID := range model.ExtractAPICallLogResourceIDs(item.GenerationContentJSON) {
				rows = append(rows, model.APICallLogResource{
					APICallLogID: item.ID,
					UserID:       item.UserID,
					ResourceID:   resID,
				})
			}
		}
		if len(rows) > 0 {
			if err := baseTx.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(&rows, 200).Error; err != nil {
				return err
			}
		}
		lastID = logs[len(logs)-1].ID
		if len(logs) < batchSize {
			break
		}
	}
	return nil
}
