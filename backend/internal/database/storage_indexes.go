package database

import (
	"fmt"
	"gorm.io/gorm"
	"strings"
	"yingce/backend/internal/model"
)

func migrateStorageIndexes(db *gorm.DB) error {
	var specs []concurrentIndexSpec
	if hasAllColumns(db, &model.Task{}, "status", "created_at", "next_poll_at", "lease_expires_at") {
		specs = append(specs, concurrentIndexSpec{&model.Task{}, "idx_tasks_due_claim", "ON tasks (created_at, next_poll_at, lease_expires_at) WHERE status IN ('queued','running')"})
	}
	if hasAllColumns(db, &model.Asset{}, "status", "updated_at", "id") {
		specs = append(specs, concurrentIndexSpec{&model.Asset{}, "idx_assets_expired_page", "ON assets (status,updated_at,id)"})
	}
	if db.Dialector.Name() == "postgres" {
		if err := db.Exec("CREATE EXTENSION IF NOT EXISTS pg_trgm").Error; err != nil {
			return err
		}
		// 与引用快照、删除事务使用相同表达式，保留原来的精确 JSON 复核。
		for _, group := range []struct{ table, columns string }{
			{"assets", "payload_json ~payload_json ~title"}, {"canvas_projects", "payload_json"}, {"canvas_snapshots", "payload_json"},
			{"creation_conversation_messages", "payload_json"}, {"tasks", "input_json result_json"}, {"creation_runs", "state_json approved_operations_json"},
			{"creation_submissions", "request_json"}, {"task_logs", "payload"}, {"results", "url payload"}, {"projects", "style_profile_json"},
			{"ecommerce_projects", "draft_json plan_json"}, {"style_profiles", "cover_url profile_json"}, {"asset_versions", "definition_json"},
			{"project_asset_candidates", "details_json"}, {"workflow_step_instances", "input_json output_json"}, {"shot_artifacts", "metadata_json"},
			{"asset_representations", "metadata_json"}, {"user_feedbacks", "attachments"}, {"ecommerce_agent_runs", ":canvas_json"},
			{"ecommerce_agent_pages", "url"}, {"ecommerce_agent_canvas_versions", ":canvas_json"},
			{"api_call_logs", "~user_id ~channel_id ~model ~path ~provider_request_id ~error_code ~error"}, {"users", "~username ~display_name"}, {"model_channels", "~name"},
			{"billing_orders", "~model ~scene ~provider_request_id"},
			{"community_works", "~title ~description ~creator_name ~challenge_title ~track_title"},
		} {
			if !db.Migrator().HasTable(group.table) {
				continue
			}
			for _, field := range strings.Fields(group.columns) {
				col := strings.TrimLeft(field, "~:")
				if !db.Migrator().HasColumn(group.table, col) {
					continue
				}
				expr, suffix := col, col
				if field[0] == '~' {
					expr = "lower(" + col + ")"
					suffix = "lower_" + col
				}
				if field[0] == ':' {
					expr = "(" + col + "::text)"
				}
				specs = append(specs, concurrentIndexSpec{group.table, "trgm_" + group.table + "_" + suffix, fmt.Sprintf("ON %s USING gin (%s gin_trgm_ops)", group.table, expr)})
			}
		}
	}
	return ensureConcurrentIndexes(db, specs)
}

var storageCounterSources = []struct{ table, fields string }{
	{"assets", "payload_json"}, {"canvas_projects", "payload_json"},
	{"tasks", "prompt input_json result_json media_recovery_json text_draft error"},
	{"task_logs", "message payload"}, {"results", "url payload"}, {"task_text_delta", "byte_count"},
	{"api_call_logs", "path model provider_request_id error_code error upstream_url request_body response_body generation_content_json protocol_plugin_id protocol_plugin_name protocol_plugin_version protocol_provider_id"},
}

func storageSourceSizeExpr(fields string, prefix string, pg bool) string {
	terms := []string{}
	for _, field := range strings.Fields(fields) {
		col := prefix + field
		if field == "byte_count" {
			terms = append(terms, "COALESCE("+col+",0)")
		} else if pg {
			terms = append(terms, "octet_length(COALESCE("+col+",''))")
		} else {
			terms = append(terms, "length(CAST(COALESCE("+col+",'') AS BLOB))")
		}
	}
	return strings.Join(terms, " + ")
}

func migrateOfficialAssetTrgmIndexes(db *gorm.DB) error {
	if db.Dialector.Name() != "postgres" || !db.Migrator().HasTable("official_assets") {
		return nil
	}
	if err := db.Exec("CREATE EXTENSION IF NOT EXISTS pg_trgm").Error; err != nil {
		return err
	}
	var specs []concurrentIndexSpec
	for _, field := range []string{"character_snapshot_json", "~title", "~description", "~tags_json"} {
		col := strings.TrimLeft(field, "~")
		if !db.Migrator().HasColumn("official_assets", col) {
			continue
		}
		expr, suffix := col, col
		if field[0] == '~' {
			expr = "lower(" + col + ")"
			suffix = "lower_" + col
		}
		specs = append(specs, concurrentIndexSpec{"official_assets", "trgm_official_assets_" + suffix, fmt.Sprintf("ON official_assets USING gin (%s gin_trgm_ops)", expr)})
	}
	return ensureConcurrentIndexes(db, specs)
}

func migrateLinghuaCommunityTrgmIndexes(db *gorm.DB) error {
	if db.Dialector.Name() != "postgres" || !db.Migrator().HasTable("linghua_community_works") {
		return nil
	}
	if err := db.Exec("CREATE EXTENSION IF NOT EXISTS pg_trgm").Error; err != nil {
		return err
	}
	var specs []concurrentIndexSpec
	for _, col := range []string{"title", "description", "creator_name", "challenge_title", "track_title"} {
		if !db.Migrator().HasColumn("linghua_community_works", col) {
			continue
		}
		specs = append(specs, concurrentIndexSpec{
			"linghua_community_works",
			"trgm_linghua_community_works_lower_" + col,
			fmt.Sprintf("ON linghua_community_works USING gin (lower(%s) gin_trgm_ops)", col),
		})
	}
	return ensureConcurrentIndexes(db, specs)
}

// 与 UserTaskStorageUsage 和 UserStructuredStorageUsage 的字节口径保持一致。
// 每张来源表独立记账，避免让同一用户的任务、日志和画布争用同一行。
func migrateStorageCounters(tx *gorm.DB) error {
	// 旧版迁移记录归一化可能重放已整体提交的建表事务。
	if tx.Migrator().HasTable("storage_usage_totals") {
		return nil
	}
	for _, source := range storageCounterSources {
		if !hasAllColumns(tx, source.table, strings.Fields("user_id "+source.fields)...) {
			return fmt.Errorf("存储统计所需字段不完整: %s", source.table)
		}
	}
	pg := tx.Dialector.Name() == "postgres"
	if err := tx.Exec("CREATE TABLE storage_usage_totals (user_id TEXT NOT NULL, source TEXT NOT NULL, rows_used BIGINT NOT NULL, bytes_used BIGINT NOT NULL, PRIMARY KEY(user_id,source))").Error; err != nil {
		return err
	}
	for _, source := range storageCounterSources {
		table := source.table
		size := func(prefix string) string { return storageSourceSizeExpr(source.fields, prefix, pg) }
		delta := func(row, sign string) string {
			return fmt.Sprintf("INSERT INTO storage_usage_totals(user_id,source,rows_used,bytes_used) VALUES(COALESCE(%s.user_id,''),'%s',%s1,%s(%s)) ON CONFLICT(user_id,source) DO UPDATE SET rows_used=storage_usage_totals.rows_used+excluded.rows_used,bytes_used=storage_usage_totals.bytes_used+excluded.bytes_used;", row, table, sign, sign, size(row+"."))
		}
		remove, add := delta("OLD", "-"), delta("NEW", "")
		if pg {
			fn := "update_storage_" + table
			sql := fmt.Sprintf("CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF TG_OP <> 'INSERT' THEN %s END IF; IF TG_OP <> 'DELETE' THEN %s END IF; RETURN NULL; END; $$", fn, remove, add)
			if err := tx.Exec(sql).Error; err != nil {
				return err
			}
			if err := tx.Exec(fmt.Sprintf("CREATE TRIGGER track_storage AFTER INSERT OR UPDATE OR DELETE ON %s FOR EACH ROW EXECUTE FUNCTION %s()", table, fn)).Error; err != nil {
				return err
			}
		} else {
			for _, event := range []struct{ op, body string }{{"INSERT", add}, {"DELETE", remove}, {"UPDATE", remove + add}} {
				if err := tx.Exec(fmt.Sprintf("CREATE TRIGGER track_%s_%s AFTER %s ON %s BEGIN %s END", table, event.op, event.op, table, event.body)).Error; err != nil {
					return err
				}
			}
		}
		if err := tx.Exec(fmt.Sprintf("INSERT INTO storage_usage_totals SELECT COALESCE(user_id,''),'%s',COUNT(*),SUM(%s) FROM %s GROUP BY COALESCE(user_id,'')", table, size(""), table)).Error; err != nil {
			return err
		}
	}
	return nil
}

// migrateOptimizeStorageCounters 将 7 张核心表的 UPDATE 触发器限制在统计列上，
// 并在 user_id 未变化时改为单次字节差额 upsert（无变化直接跳过），消除心跳 UPDATE 的双次 TOAST 解压和行锁争用。
func migrateOptimizeStorageCounters(tx *gorm.DB) error {
	if !tx.Migrator().HasTable("storage_usage_totals") {
		return nil
	}
	pg := tx.Dialector.Name() == "postgres"
	for _, source := range storageCounterSources {
		if !hasAllColumns(tx, source.table, strings.Fields("user_id "+source.fields)...) {
			continue
		}
		table := source.table
		size := func(prefix string) string { return storageSourceSizeExpr(source.fields, prefix, pg) }
		updateCols := "user_id, " + strings.Join(strings.Fields(source.fields), ", ")
		delta := func(row, sign string) string {
			return fmt.Sprintf("INSERT INTO storage_usage_totals(user_id,source,rows_used,bytes_used) VALUES(COALESCE(%s.user_id,''),'%s',%s1,%s(%s)) ON CONFLICT(user_id,source) DO UPDATE SET rows_used=storage_usage_totals.rows_used+excluded.rows_used,bytes_used=storage_usage_totals.bytes_used+excluded.bytes_used;", row, table, sign, sign, size(row+"."))
		}
		remove, add := delta("OLD", "-"), delta("NEW", "")
		if pg {
			fn := "update_storage_" + table
			sql := fmt.Sprintf(
				"CREATE OR REPLACE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$ DECLARE old_bytes BIGINT; new_bytes BIGINT; delta_bytes BIGINT; BEGIN IF TG_OP = 'INSERT' THEN %s ELSIF TG_OP = 'DELETE' THEN %s ELSIF COALESCE(OLD.user_id,'') = COALESCE(NEW.user_id,'') THEN old_bytes := %s; new_bytes := %s; delta_bytes := new_bytes - old_bytes; IF delta_bytes <> 0 THEN INSERT INTO storage_usage_totals(user_id,source,rows_used,bytes_used) VALUES(COALESCE(NEW.user_id,''),'%s',0,delta_bytes) ON CONFLICT(user_id,source) DO UPDATE SET bytes_used=storage_usage_totals.bytes_used+excluded.bytes_used; END IF; ELSE %s %s END IF; RETURN NULL; END; $$",
				fn, add, remove, size("OLD."), size("NEW."), table, remove, add,
			)
			if err := tx.Exec(sql).Error; err != nil {
				return err
			}
			if err := tx.Exec(fmt.Sprintf("DROP TRIGGER IF EXISTS track_storage ON %s", table)).Error; err != nil {
				return err
			}
			if err := tx.Exec(fmt.Sprintf("CREATE TRIGGER track_storage AFTER INSERT OR DELETE OR UPDATE OF %s ON %s FOR EACH ROW EXECUTE FUNCTION %s()", updateCols, table, fn)).Error; err != nil {
				return err
			}
		} else {
			if err := tx.Exec(fmt.Sprintf("DROP TRIGGER IF EXISTS track_%s_UPDATE", table)).Error; err != nil {
				return err
			}
			if err := tx.Exec(fmt.Sprintf("DROP TRIGGER IF EXISTS track_%s_UPDATE_OWNER", table)).Error; err != nil {
				return err
			}
			sameOwnerSQL := fmt.Sprintf(
				"CREATE TRIGGER track_%s_UPDATE AFTER UPDATE OF %s ON %s WHEN COALESCE(OLD.user_id,'') = COALESCE(NEW.user_id,'') AND (%s) <> (%s) BEGIN INSERT INTO storage_usage_totals(user_id,source,rows_used,bytes_used) VALUES(COALESCE(NEW.user_id,''),'%s',0,(%s)-(%s)) ON CONFLICT(user_id,source) DO UPDATE SET bytes_used=storage_usage_totals.bytes_used+excluded.bytes_used; END",
				table, updateCols, table, size("NEW."), size("OLD."), table, size("NEW."), size("OLD."),
			)
			if err := tx.Exec(sameOwnerSQL).Error; err != nil {
				return err
			}
			ownerChangeSQL := fmt.Sprintf(
				"CREATE TRIGGER track_%s_UPDATE_OWNER AFTER UPDATE OF user_id ON %s WHEN COALESCE(OLD.user_id,'') <> COALESCE(NEW.user_id,'') BEGIN %s %s END",
				table, table, remove, add,
			)
			if err := tx.Exec(ownerChangeSQL).Error; err != nil {
				return err
			}
		}
	}
	return nil
}
