package database

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"yingce/backend/internal/model"

	"gorm.io/gorm"
)

func createUnrelatedUpgradeTables(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.AutoMigrate(&model.Asset{}, &model.CanvasProject{}, &model.Task{}, &model.TaskLog{}, &model.Result{}, &model.TaskTextDelta{}, &model.DramaCast{}, &model.DramaEpisode{}, &model.DramaShot{}, &model.DramaJob{}, &model.DramaSegment{}, &model.DramaTake{}, &model.ApiCallLog{}, &model.BannerAnnouncement{}); err != nil {
		t.Fatal(err)
	}
}

func TestCurrentSchemaVersionMatchesMigrationPlan(t *testing.T) {
	if len(schemaMigrations) == 0 {
		t.Fatal("migration plan is empty")
	}
	for index, item := range schemaMigrations {
		if index > 0 && item.version <= schemaMigrations[index-1].version {
			t.Fatalf("migration versions must be strictly increasing: %d after %d", item.version, schemaMigrations[index-1].version)
		}
	}
	latest := schemaMigrations[len(schemaMigrations)-1].version
	if CurrentSchemaVersion != latest {
		t.Fatalf("supported schema version %d does not match latest migration %d", CurrentSchemaVersion, latest)
	}
}

func TestMigrationRemovesTablesOutsideCurrentSchema(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-remove-obsolete-tables?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	legacyTables := []string{
		"schema_migrations_legacy",
		"team_asset_shares",
		"team_credit_requests",
		"team_invites",
		"team_join_requests",
		"team_member_credit_quota",
		"team_member_groups",
		"team_members",
		"team_project_folders",
		"team_projects",
		"user_memberships",
	}
	for _, table := range legacyTables {
		if err := db.Exec("CREATE TABLE " + table + " (id TEXT PRIMARY KEY)").Error; err != nil {
			t.Fatalf("create legacy table %s: %v", table, err)
		}
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	for _, table := range legacyTables {
		if db.Migrator().HasTable(table) {
			t.Errorf("obsolete table %s remains", table)
		}
	}
	for _, table := range []string{"inspirations", "linghua_community_works", "linghua_community_categories", "linghua_creator_challenges"} {
		if !db.Migrator().HasTable(table) {
			t.Errorf("current table %s was removed", table)
		}
	}
}

type channelModelProtocolV58 struct {
	ID       string `gorm:"primaryKey;size:36"`
	Protocol string `gorm:"size:32;index"`
}

func (channelModelProtocolV58) TableName() string { return "channel_models" }

func TestMigrateChannelModelProtocolLengthPreservesExistingRows(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-channel-protocol-length?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&channelModelProtocolV58{}); err != nil {
		t.Fatal(err)
	}
	legacy := channelModelProtocolV58{ID: "existing", Protocol: "chat-completion"}
	if err := db.Create(&legacy).Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateChannelModelProtocolLength(db); err != nil {
		t.Fatalf("migrateChannelModelProtocolLength() error = %v", err)
	}
	statement := &gorm.Statement{DB: db}
	if err := statement.Parse(&model.ChannelModel{}); err != nil {
		t.Fatal(err)
	}
	protocolField := statement.Schema.LookUpField("Protocol")
	if protocolField == nil || protocolField.Size != 64 {
		t.Fatalf("protocol field size = %#v, want 64", protocolField)
	}
	var stored struct {
		Protocol string
	}
	if err := db.Table("channel_models").Select("protocol").Where("id = ?", legacy.ID).Scan(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Protocol != legacy.Protocol {
		t.Fatalf("existing protocol = %q, want %q", stored.Protocol, legacy.Protocol)
	}
}

func TestMigrateSchemaRecordsAndValidatesVersion(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-version?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	status, err := ReadSchemaStatus(db)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Ready || status.Current != CurrentSchemaVersion {
		t.Fatalf("unexpected schema status: %#v", status)
	}
	if !db.Migrator().HasTable(&model.UploadReservation{}) {
		t.Fatal("upload reservation migration missing")
	}
	if !db.Migrator().HasIndex(&model.DramaSettingsPreset{}, "idx_drama_settings_presets_user_updated") || !db.Migrator().HasIndex(&model.DramaSettingsPreset{}, "idx_drama_settings_presets_user_name") {
		t.Fatal("short drama settings preset migration missing")
	}
	if !db.Migrator().HasTable(&model.WorkbenchTool{}) || !db.Migrator().HasTable(&model.WorkbenchPreset{}) {
		t.Fatal("schema migration v54 did not create workbench tool and preset tables")
	}
	if !db.Migrator().HasIndex(&model.WorkbenchTool{}, "idx_workbench_tools_kind_enabled_sort") {
		t.Fatal("schema migration v54 did not create the workbench catalog index")
	}
	if !db.Migrator().HasIndex(&model.WorkbenchPreset{}, "idx_workbench_presets_tool_enabled_sort") {
		t.Fatal("schema migration v54 did not create the workbench preset index")
	}
	if !db.Migrator().HasIndex(&schemaMigration{}, "idx_schema_migrations_applied_at") {
		t.Fatal("schema migration v2 did not create the applied_at index")
	}
	if !db.Migrator().HasIndex(&model.ProjectAssetCandidate{}, "idx_project_asset_candidates_pending_identity") {
		t.Fatal("schema migration v3 did not create candidate identity index")
	}
	if !db.Migrator().HasTable(&model.AgentProfile{}) || !db.Migrator().HasIndex(&model.AgentProfile{}, "idx_agent_profiles_scope") {
		t.Fatal("schema migration v15 did not create scoped Agent profiles")
	}
	if !db.Migrator().HasTable(&model.AgentLesson{}) || !db.Migrator().HasIndex(&model.AgentLesson{}, "idx_agent_lessons_status") {
		t.Fatal("schema migration v16 did not create Agent lessons")
	}
	if !db.Migrator().HasIndex(&model.AgentLesson{}, "idx_agent_lessons_author_status") {
		t.Fatal("schema migration v17 did not create owner status index")
	}
	if !db.Migrator().HasTable(&model.AgentMemorySetting{}) {
		t.Fatal("schema migration v18 did not create agent memory settings")
	}
	if !db.Migrator().HasColumn(&model.PaymentProviderConfig{}, "plugin_version") || !db.Migrator().HasColumn(&model.PaymentOrder{}, "plugin_version") {
		t.Fatal("schema migration v19 did not add payment plugin version columns")
	}
	if !db.Migrator().HasTable(&model.BannerAnnouncement{}) {
		t.Fatal("schema migration v20 did not create banner announcements")
	}
	if !db.Migrator().HasColumn(&model.BannerAnnouncement{}, "title_runs") {
		t.Fatal("schema migration v21 did not create banner announcements title_runs")
	}
	if !db.Migrator().HasColumn(&model.BannerAnnouncement{}, "notice_type") {
		t.Fatal("schema migration v22 did not create banner announcements notice_type")
	}
	if !db.Migrator().HasTable(&model.AuthVerification{}) ||
		!db.Migrator().HasTable(&model.NotificationQuota{}) ||
		!db.Migrator().HasTable(&model.SMSChannel{}) ||
		!db.Migrator().HasTable(&model.SMSRecord{}) {
		t.Fatal("schema migration v35 did not create auth notification tables")
	}
	if !db.Migrator().HasColumn(&model.User{}, "phone") ||
		!db.Migrator().HasColumn(&model.User{}, "email_verified_at") ||
		!db.Migrator().HasColumn(&model.User{}, "phone_verified_at") ||
		!db.Migrator().HasColumn(&model.EmailVerificationCode{}, "attempts") {
		t.Fatal("schema migration v35 did not add authentication verification fields")
	}
	if !db.Migrator().HasTable(&model.CloudAgentGeminiCache{}) {
		t.Fatal("schema migration v36 did not create Gemini cache table")
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatalf("migration should be idempotent: %v", err)
	}
}

func TestMigrateSchemaV118PreservesLegacyDramaVideoLengths(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:" + t.Name() + "?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"ALTER TABLE drama_segments DROP COLUMN prompt_content_duration_ms",
		"ALTER TABLE drama_segments DROP COLUMN video_content_duration_ms",
		"ALTER TABLE drama_takes DROP COLUMN content_duration_ms",
		"DELETE FROM schema_migrations WHERE version = 118",
		"INSERT INTO drama_segments (id, video_resource_id, prompt_seconds, video_seconds) VALUES ('segment', 'video', 15, 15)",
		"INSERT INTO drama_takes (id, owner_id, kind, resource_id, duration_ms) VALUES ('take', 'segment', 'video', 'video', 14940)",
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := MigrateSchema(db); err != nil {
			t.Fatal(err)
		}
	}
	var segment model.DramaSegment
	if err := db.Where("prompt_content_duration_ms IS NULL AND video_content_duration_ms IS NULL").First(&segment, "id = ?", "segment").Error; err != nil {
		t.Fatal(err)
	}
	var take model.DramaTake
	if err := db.Where("content_duration_ms IS NULL").First(&take, "id = ?", "take").Error; err != nil {
		t.Fatal(err)
	}
	if segment.VideoResourceID != "video" || segment.PromptSeconds != 15 || segment.VideoSeconds != 15 || take.ResourceID != "video" || take.DurationMs != 14940 {
		t.Fatalf("unexpected migrated segment and take: %+v, %+v", segment, take)
	}
}

func TestMigrateSchemaV56UpgradesProviderCatalogV55(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-sql-perf-v56?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	var catalogMigration schemaMigration
	if err := db.First(&catalogMigration, "version = ?", 55).Error; err != nil {
		t.Fatal(err)
	}
	if catalogMigration.Name != "provider_catalog_source" || catalogMigration.Checksum != "sha256:provider-catalog-source-v55" {
		t.Fatalf("provider catalog migration identity changed: %#v", catalogMigration)
	}
	for _, item := range []struct {
		entity any
		index  string
	}{
		{&model.ApiCallLog{}, "idx_api_logs_created_epoch"},
		{&model.ApiCallLog{}, "idx_api_logs_user_created"},
		{&model.Task{}, "idx_tasks_created_epoch"},
		{&model.Task{}, "idx_tasks_user_project_created"},
		{&model.CreditLedgerEntry{}, "idx_credit_ledger_user_type"},
	} {
		if err := db.Migrator().DropIndex(item.entity, item.index); err != nil {
			t.Fatal(err)
		}
	}
	for _, entity := range []any{&model.ApiCallLog{}, &model.Task{}} {
		if err := db.Migrator().DropColumn(entity, "CreatedAtEpoch"); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Where("version = ?", 56).Delete(&schemaMigration{}).Error; err != nil {
		t.Fatal(err)
	}
	createdAt := time.Date(2026, 10, 15, 12, 30, 0, 0, time.UTC)
	for _, table := range []string{"api_call_logs", "tasks"} {
		if err := db.Table(table).Create(map[string]any{"id": "legacy-" + table, "created_at": createdAt}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatalf("upgrade from provider catalog v55: %v", err)
	}
	for _, table := range []string{"api_call_logs", "tasks"} {
		var epoch int64
		if err := db.Table(table).Select("created_at_epoch").Where("id = ?", "legacy-"+table).Scan(&epoch).Error; err != nil {
			t.Fatal(err)
		}
		if epoch != createdAt.Unix() {
			t.Fatalf("%s legacy timestamp = %d, want %d", table, epoch, createdAt.Unix())
		}
	}
	for _, item := range []struct {
		entity any
		index  string
	}{
		{&model.ApiCallLog{}, "idx_api_logs_user_created"},
		{&model.Task{}, "idx_tasks_user_project_created"},
		{&model.CreditLedgerEntry{}, "idx_credit_ledger_user_type"},
	} {
		if !db.Migrator().HasIndex(item.entity, item.index) {
			t.Fatalf("v56 did not restore %s", item.index)
		}
	}
	var after schemaMigration
	if err := db.First(&after, "version = ?", 55).Error; err != nil {
		t.Fatal(err)
	}
	if after != catalogMigration {
		t.Fatalf("v56 rewrote provider catalog migration: before=%#v after=%#v", catalogMigration, after)
	}
	if !db.Migrator().HasColumn(&model.ModelChannel{}, "CatalogProviderID") || !db.Migrator().HasColumn(&model.ChannelModel{}, "CatalogModelKey") {
		t.Fatal("provider catalog columns missing after v56 upgrade")
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatalf("v56 upgrade should be idempotent: %v", err)
	}
}

func TestMigrateSchemaNormalizesLegacyWorkbenchMigrationV51(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-legacy-workbench-v51?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	// 旧账本只到工作台迁移（记为 51），不包含之后新增的迁移。
	if err := db.Where("version >= ? AND version <> ?", 51, workbenchToolsMigrationVersion).Delete(&schemaMigration{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&schemaMigration{}).Where("version = ?", 54).Updates(map[string]any{
		"version":  51,
		"name":     workbenchToolsMigrationName,
		"checksum": legacyWorkbenchToolsMigrationChecksum,
	}).Error; err != nil {
		t.Fatal(err)
	}

	if err := MigrateSchema(db); err != nil {
		t.Fatalf("legacy workbench migration should be normalized: %v", err)
	}
	status, err := ReadSchemaStatus(db)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Ready || status.Current != CurrentSchemaVersion {
		t.Fatalf("unexpected normalized schema status: %#v", status)
	}
	var normalized schemaMigration
	if err := db.First(&normalized, "version = ?", workbenchToolsMigrationVersion).Error; err != nil {
		t.Fatal(err)
	}
	if normalized.Name != workbenchToolsMigrationName || normalized.Checksum != workbenchToolsMigrationChecksum {
		t.Fatalf("normalized workbench migration = %#v", normalized)
	}
	for _, item := range schemaMigrations {
		var count int64
		if err := db.Model(&schemaMigration{}).Where("version = ? AND name = ? AND checksum = ?", item.version, item.name, item.checksum).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if item.version != workbenchToolsMigrationVersion && count != 1 {
			t.Fatalf("migration %d was not restored: %#v", item.version, item)
		}
	}
}

func TestMigrateSchemaV35UpgradesExistingDatabase(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-auth-notifications-v35?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}

	for _, table := range []any{&model.AuthVerification{}, &model.NotificationQuota{}, &model.SMSChannel{}, &model.SMSRecord{}} {
		if err := db.Migrator().DropTable(table); err != nil {
			t.Fatal(err)
		}
	}
	for _, column := range []string{"phone", "email_verified_at", "phone_verified_at"} {
		if err := db.Migrator().DropColumn(&model.User{}, column); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Migrator().DropColumn(&model.EmailVerificationCode{}, "attempts"); err != nil {
		t.Fatal(err)
	}
	if err := db.Where("version = ?", 35).Delete(&schemaMigration{}).Error; err != nil {
		t.Fatal(err)
	}

	if err := MigrateSchema(db); err != nil {
		t.Fatalf("upgrade from v34: %v", err)
	}
	for _, table := range []any{&model.AuthVerification{}, &model.NotificationQuota{}, &model.SMSChannel{}, &model.SMSRecord{}} {
		if !db.Migrator().HasTable(table) {
			t.Fatalf("migration v35 did not restore table %T", table)
		}
	}
	for _, column := range []string{"phone", "email_verified_at", "phone_verified_at"} {
		if !db.Migrator().HasColumn(&model.User{}, column) {
			t.Fatalf("migration v35 did not restore users.%s", column)
		}
	}
	if !db.Migrator().HasColumn(&model.EmailVerificationCode{}, "attempts") {
		t.Fatal("migration v35 did not restore email verification attempts")
	}
}

func TestMigrateSchemaV15UpgradesExistingDatabase(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-agent-profiles-v15?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropTable(&model.AgentProfile{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Where("version = ?", 15).Delete(&schemaMigration{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatalf("upgrade from v14: %v", err)
	}
	if !db.Migrator().HasTable(&model.AgentProfile{}) || !db.Migrator().HasIndex(&model.AgentProfile{}, "idx_agent_profiles_scope") {
		t.Fatal("v15 upgrade did not install Agent profile table and scope index")
	}
	status, err := ReadSchemaStatus(db)
	if err != nil || !status.Ready || status.Current != CurrentSchemaVersion {
		t.Fatalf("unexpected upgraded schema status: %+v, %v", status, err)
	}
}

func TestMigrateSchemaV16UpgradesExistingDatabase(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-agent-lessons-v16?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropTable(&model.AgentLesson{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Where("version = ?", 16).Delete(&schemaMigration{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatalf("upgrade from v15: %v", err)
	}
	if !db.Migrator().HasTable(&model.AgentLesson{}) || !db.Migrator().HasIndex(&model.AgentLesson{}, "idx_agent_lessons_status") {
		t.Fatal("v16 upgrade did not install Agent lesson table and status index")
	}
	status, err := ReadSchemaStatus(db)
	if err != nil || !status.Ready || status.Current != CurrentSchemaVersion {
		t.Fatalf("unexpected upgraded schema status: %+v, %v", status, err)
	}
}

func TestMigrateSchemaV17UpgradesExistingDatabase(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-agent-lessons-v17?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropIndex(&model.AgentLesson{}, "idx_agent_lessons_author_status"); err != nil {
		t.Fatal(err)
	}
	if err := db.Where("version = ?", 17).Delete(&schemaMigration{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatalf("upgrade from v16: %v", err)
	}
	if !db.Migrator().HasIndex(&model.AgentLesson{}, "idx_agent_lessons_author_status") {
		t.Fatal("v17 upgrade did not install owner status index")
	}
	status, err := ReadSchemaStatus(db)
	if err != nil || !status.Ready || status.Current != CurrentSchemaVersion {
		t.Fatalf("unexpected upgraded schema status: %+v, %v", status, err)
	}
}

func TestMigrateSchemaV18UpgradesExistingDatabase(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-agent-memory-settings-v18?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropTable(&model.AgentMemorySetting{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Where("version = ?", 18).Delete(&schemaMigration{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatalf("upgrade from v17: %v", err)
	}
	if !db.Migrator().HasTable(&model.AgentMemorySetting{}) {
		t.Fatal("v18 upgrade did not install agent memory settings")
	}
	status, err := ReadSchemaStatus(db)
	if err != nil || !status.Ready || status.Current != CurrentSchemaVersion {
		t.Fatalf("unexpected upgraded schema status: %+v, %v", status, err)
	}
}

func TestMigrateSchemaV19AddsPaymentPluginVersion(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-payment-plugin-version-v19?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropColumn(&model.PaymentProviderConfig{}, "PluginVersion"); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropColumn(&model.PaymentOrder{}, "PluginVersion"); err != nil {
		t.Fatal(err)
	}
	if err := db.Where("version = ?", 19).Delete(&schemaMigration{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatalf("upgrade from v18: %v", err)
	}
	if !db.Migrator().HasColumn(&model.PaymentProviderConfig{}, "plugin_version") {
		t.Fatal("v19 upgrade did not add payment_provider_configs.plugin_version")
	}
	if !db.Migrator().HasColumn(&model.PaymentOrder{}, "plugin_version") {
		t.Fatal("v19 upgrade did not add payment_orders.plugin_version")
	}
	status, err := ReadSchemaStatus(db)
	if err != nil || !status.Ready || status.Current != CurrentSchemaVersion {
		t.Fatalf("unexpected upgraded schema status: %+v, %v", status, err)
	}
}

func TestMigrateSchemaV20UpgradesExistingDatabaseWithBannerAnnouncements(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-banner-announcements-v20?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasTable(&model.BannerAnnouncement{}) {
		t.Fatal("v20 migration did not create banner_announcements table")
	}
	// 模拟旧库升级：删表 + 删除 v20 记录，重跑迁移应能重建。
	if err := db.Migrator().DropTable(&model.BannerAnnouncement{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Where("version = ?", 20).Delete(&schemaMigration{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatalf("upgrade from v19: %v", err)
	}
	if !db.Migrator().HasTable(&model.BannerAnnouncement{}) {
		t.Fatal("v20 upgrade did not reinstall banner_announcements table")
	}
	status, err := ReadSchemaStatus(db)
	if err != nil || !status.Ready || status.Current != CurrentSchemaVersion {
		t.Fatalf("unexpected upgraded schema status: %+v, %v", status, err)
	}
}

func TestMigrateSchemaV21AddsBannerAnnouncementTitleRuns(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-banner-title-runs-v21?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasColumn(&model.BannerAnnouncement{}, "title_runs") {
		t.Fatal("v21 migration did not add banner_announcements.title_runs")
	}
	legacy := &model.BannerAnnouncement{ID: "legacy-banner", Title: "旧库通知", Status: "active"}
	if err := db.Create(legacy).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropColumn(&model.BannerAnnouncement{}, "title_runs"); err != nil {
		t.Fatal(err)
	}
	if err := db.Where("version = ?", 21).Delete(&schemaMigration{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatalf("upgrade from v20: %v", err)
	}
	if !db.Migrator().HasColumn(&model.BannerAnnouncement{}, "title_runs") {
		t.Fatal("v21 upgrade did not restore banner_announcements.title_runs")
	}
	var stored model.BannerAnnouncement
	if err := db.First(&stored, "id = ?", "legacy-banner").Error; err != nil {
		t.Fatal(err)
	}
	if stored.Title != "旧库通知" {
		t.Fatalf("legacy banner lost during upgrade: %+v", stored)
	}
	status, err := ReadSchemaStatus(db)
	if err != nil || !status.Ready || status.Current != CurrentSchemaVersion {
		t.Fatalf("unexpected upgraded schema status: %+v, %v", status, err)
	}
}

func TestMigrateSchemaV22AddsBannerAnnouncementNoticeType(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-banner-notice-type-v22?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasColumn(&model.BannerAnnouncement{}, "notice_type") {
		t.Fatal("v22 migration did not add banner_announcements.notice_type")
	}
	legacy := &model.BannerAnnouncement{ID: "legacy-banner-v21", Title: "旧库通知", TitleRunsJSON: `[{"text":"旧库通知"}]`, Status: "active"}
	if err := db.Create(legacy).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropColumn(&model.BannerAnnouncement{}, "notice_type"); err != nil {
		t.Fatal(err)
	}
	if err := db.Where("version = ?", 22).Delete(&schemaMigration{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatalf("upgrade from v21: %v", err)
	}
	if !db.Migrator().HasColumn(&model.BannerAnnouncement{}, "notice_type") {
		t.Fatal("v22 upgrade did not restore banner_announcements.notice_type")
	}
	var stored model.BannerAnnouncement
	if err := db.First(&stored, "id = ?", "legacy-banner-v21").Error; err != nil {
		t.Fatal(err)
	}
	if stored.Title != "旧库通知" || stored.TitleRunsJSON != `[{"text":"旧库通知"}]` {
		t.Fatalf("legacy banner lost during upgrade: %+v", stored)
	}
	status, err := ReadSchemaStatus(db)
	if err != nil || !status.Ready || status.Current != CurrentSchemaVersion {
		t.Fatalf("unexpected upgraded schema status: %+v, %v", status, err)
	}
}

func TestMigrateSchemaV125AddsBannerAnnouncementTitleEffect(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-banner-title-effect-v125?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasColumn(&model.BannerAnnouncement{}, "title_effect") {
		t.Fatal("v125 migration did not add banner_announcements.title_effect")
	}
	legacy := &model.BannerAnnouncement{ID: "legacy-banner-v124", Title: "旧库通知", Status: "active"}
	if err := db.Create(legacy).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropColumn(&model.BannerAnnouncement{}, "title_effect"); err != nil {
		t.Fatal(err)
	}
	if err := db.Where("version = ?", 125).Delete(&schemaMigration{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatalf("upgrade from v124: %v", err)
	}
	if !db.Migrator().HasColumn(&model.BannerAnnouncement{}, "title_effect") {
		t.Fatal("v125 upgrade did not restore banner_announcements.title_effect")
	}
	var stored model.BannerAnnouncement
	if err := db.First(&stored, "id = ?", "legacy-banner-v124").Error; err != nil {
		t.Fatal(err)
	}
	if stored.Title != "旧库通知" {
		t.Fatalf("legacy banner lost during upgrade: %+v", stored)
	}
}

func TestMigrateSchemaV127AddsBannerAnnouncementBackgroundEffect(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-banner-background-effect-v127?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasColumn(&model.BannerAnnouncement{}, "background_effect") {
		t.Fatal("v127 migration did not add banner_announcements.background_effect")
	}
	legacy := &model.BannerAnnouncement{ID: "legacy-banner-v126", Title: "旧库通知", TitleEffect: "aurora", Status: "active"}
	if err := db.Create(legacy).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropColumn(&model.BannerAnnouncement{}, "background_effect"); err != nil {
		t.Fatal(err)
	}
	if err := db.Where("version = ?", 127).Delete(&schemaMigration{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatalf("upgrade from v126: %v", err)
	}
	if !db.Migrator().HasColumn(&model.BannerAnnouncement{}, "background_effect") {
		t.Fatal("v127 upgrade did not restore banner_announcements.background_effect")
	}
	var stored model.BannerAnnouncement
	if err := db.First(&stored, "id = ?", "legacy-banner-v126").Error; err != nil {
		t.Fatal(err)
	}
	if stored.Title != "旧库通知" || stored.BackgroundEffect != "aurora" {
		t.Fatalf("legacy banner lost during upgrade: %+v", stored)
	}
}

func TestMigrateSchemaV161PreservesExistingDramaEpisodes(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:" + t.Name() + "?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"ALTER TABLE drama_episodes DROP COLUMN warning",
		"DELETE FROM schema_migrations WHERE version = 161",
		"INSERT INTO drama_episodes (id, title, shot_count) VALUES ('existing', '归家', 3)",
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	var episode model.DramaEpisode
	if err := db.First(&episode, "id = ?", "existing").Error; err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasColumn(&episode, "Warning") || episode.Warning != "" || episode.Title != "归家" || episode.ShotCount != 3 {
		t.Fatalf("unexpected migrated episode: %+v", episode)
	}
}

func TestMigrateSchemaV128UpgradesExistingDrama(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:" + t.Name() + "?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"DROP INDEX idx_drama_shots_delete_after",
		"ALTER TABLE drama_shots DROP COLUMN delete_after",
		"ALTER TABLE drama_shots DROP COLUMN source_number",
		"ALTER TABLE drama_episodes DROP COLUMN passthrough",
		"ALTER TABLE drama_segments DROP COLUMN reference_order_json",
		"ALTER TABLE drama_jobs DROP COLUMN auto_retry",
		"ALTER TABLE drama_jobs DROP COLUMN retry_limit",
		"ALTER TABLE drama_jobs DROP COLUMN next_retry_at",
		"DELETE FROM schema_migrations WHERE version = 128",
		"INSERT INTO drama_shots (id, position) VALUES ('legacy-shot', 2)",
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := MigrateSchema(db); err != nil {
			t.Fatal(err)
		}
	}
	var shot model.DramaShot
	if err := db.Where("source_number IS NULL AND delete_after IS NULL").First(&shot, "id = ?", "legacy-shot").Error; err != nil {
		t.Fatal(err)
	}
	if shot.Position != 2 || !db.Migrator().HasIndex(&model.DramaShot{}, "DeleteAfter") {
		t.Fatalf("upgrade must preserve the existing shot and index the deletion deadline: %+v", shot)
	}
	if !db.Migrator().HasColumn(&model.DramaEpisode{}, "Passthrough") ||
		!db.Migrator().HasColumn(&model.DramaSegment{}, "ReferenceOrderJSON") ||
		!db.Migrator().HasColumn(&model.DramaJob{}, "AutoRetry") ||
		!db.Migrator().HasColumn(&model.DramaJob{}, "RetryLimit") ||
		!db.Migrator().HasColumn(&model.DramaJob{}, "NextRetryAt") {
		t.Fatal("drama batch columns missing after upgrade")
	}
}

func TestMigrateSchemaV126AddsBannerAnnouncementCustomColor(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-banner-custom-color-v126?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasColumn(&model.BannerAnnouncement{}, "custom_color") {
		t.Fatal("v126 migration did not add banner_announcements.custom_color")
	}
	legacy := &model.BannerAnnouncement{ID: "legacy-banner-v125", Title: "旧库通知", Status: "active"}
	if err := db.Create(legacy).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropColumn(&model.BannerAnnouncement{}, "custom_color"); err != nil {
		t.Fatal(err)
	}
	if err := db.Where("version = ?", 126).Delete(&schemaMigration{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatalf("upgrade from v125: %v", err)
	}
	if !db.Migrator().HasColumn(&model.BannerAnnouncement{}, "custom_color") {
		t.Fatal("v126 upgrade did not restore banner_announcements.custom_color")
	}
	var stored model.BannerAnnouncement
	if err := db.First(&stored, "id = ?", "legacy-banner-v125").Error; err != nil {
		t.Fatal(err)
	}
	if stored.Title != "旧库通知" {
		t.Fatalf("legacy banner lost during upgrade: %+v", stored)
	}
}

func TestMigrateSchemaV23BackfillsCanvasRevisions(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-canvas-revisions-v23?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropTable(&model.CanvasSnapshotResource{}, &model.CanvasSnapshot{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropColumn(&model.CanvasProject{}, "Revision"); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO canvas_projects (id, user_id, title, payload_json) VALUES ('legacy', 'owner', 'Existing canvas', '{"nodes":[]}')`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Where("version = ?", 23).Delete(&schemaMigration{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	var project model.CanvasProject
	if err := db.First(&project, "id = ?", "legacy").Error; err != nil {
		t.Fatal(err)
	}
	if project.Revision != 1 || project.PayloadJSON != `{"nodes":[]}` {
		t.Fatalf("legacy canvas changed: %+v", project)
	}
	if !db.Migrator().HasTable(&model.CanvasSnapshot{}) || !db.Migrator().HasTable(&model.CanvasSnapshotResource{}) {
		t.Fatal("history tables missing")
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatalf("migration not idempotent: %v", err)
	}
}

func TestMigrateSchemaV8AllowsReusingArchivedLogicalModelCode(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-logical-model-active-code?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE logical_models (id text PRIMARY KEY, code text NOT NULL, archived_at datetime)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE UNIQUE INDEX idx_logical_models_code ON logical_models(code)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO logical_models(id, code, archived_at) VALUES ('archived', 'gpt-image-2', CURRENT_TIMESTAMP)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateSchemaV8(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO logical_models(id, code, archived_at) VALUES ('active', 'gpt-image-2', NULL)`).Error; err != nil {
		t.Fatalf("reusing archived code after migration: %v", err)
	}
	if err := db.Exec(`INSERT INTO logical_models(id, code, archived_at) VALUES ('duplicate', 'gpt-image-2', NULL)`).Error; err == nil {
		t.Fatal("active logical model code must remain unique")
	}
}

func TestMigrateSchemaV12AddsAgentTokenChargeLimit(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-agent-token-charge-limit?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE billing_orders (id text PRIMARY KEY)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateSchemaV12(db); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasColumn(&model.BillingOrder{}, "ChargeLimitMicrocredits") {
		t.Fatal("migration v12 did not add Agent token charge limit")
	}
}

func TestMigrateSchemaRejectsChecksumMismatch(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-checksum?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&schemaMigration{}).Where("version = ?", CurrentSchemaVersion).Update("checksum", "changed").Error; err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err == nil || !strings.Contains(err.Error(), "校验和不一致") {
		t.Fatalf("expected checksum mismatch, got %v", err)
	}
	if err := RequireSchemaVersion(db); err == nil || !strings.Contains(err.Error(), "校验和不一致") {
		t.Fatalf("schema verification must reject checksum mismatch, got %v", err)
	}
}

func TestMigrateSchemaV3NormalizesLegacyAccessoryCategory(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-asset-taxonomy?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Asset{}, &model.ProjectAssetCandidate{}); err != nil {
		t.Fatal(err)
	}
	asset := model.Asset{ID: "asset-1", UserID: "user-1", Kind: "image", Category: model.AssetCategory("accessory"), Title: "旧配饰"}
	candidate := model.ProjectAssetCandidate{ID: "candidate-1", ProjectID: "project-1", Name: "旧配饰候选", Category: model.AssetCategory("accessory"), Status: "pending_confirmation"}
	if err := db.Create(&asset).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&candidate).Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateSchemaV3(db); err != nil {
		t.Fatal(err)
	}
	if err := db.First(&asset, "id = ?", asset.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&candidate, "id = ?", candidate.ID).Error; err != nil {
		t.Fatal(err)
	}
	if asset.Category != model.AssetCategoryProp || candidate.Category != model.AssetCategoryProp {
		t.Fatalf("legacy accessory categories = %q/%q, want prop/prop", asset.Category, candidate.Category)
	}
	if candidate.NameKey != model.AssetCandidateNameKey(candidate.Name) {
		t.Fatalf("candidate name key = %q", candidate.NameKey)
	}
}

func TestMigrateSchemaV4AddsResourceUploadKeyToExistingSchema(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-resource-upload-key?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE resources (id TEXT PRIMARY KEY, user_id TEXT NOT NULL)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.TaskLog{}, &model.Result{}, &model.TaskTextDelta{}, &model.ModelChannel{}, &model.ChannelModel{}, &model.ChannelModelPriceTier{}, &model.BillingOrder{}, &model.OAuthState{}); err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&schemaMigration{}); err != nil {
		t.Fatal(err)
	}
	for _, item := range schemaMigrations[:3] {
		if err := db.Create(&schemaMigration{Version: item.version, Name: item.name, Checksum: item.checksum, AppliedAt: time.Now().UTC()}).Error; err != nil {
			t.Fatal(err)
		}
	}

	if err := MigrateSchema(db); err != nil {
		t.Fatalf("migrate existing schema: %v", err)
	}
	if !db.Migrator().HasColumn(&model.Resource{}, "upload_key") {
		t.Fatal("resource upload_key column was not added")
	}
	if !db.Migrator().HasIndex(&model.Resource{}, "idx_resources_user_upload_key") {
		t.Fatal("resource upload key index was not added")
	}
	var status SchemaStatus
	status, err = ReadSchemaStatus(db)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Ready || status.Current != CurrentSchemaVersion {
		t.Fatalf("unexpected schema status: %#v", status)
	}

	firstKey := "same-upload"
	if err := db.Exec(`INSERT INTO resources (id, user_id, upload_key) VALUES (?, ?, ?)`, "resource-1", "user-1", firstKey).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO resources (id, user_id, upload_key) VALUES (?, ?, ?)`, "resource-2", "user-1", firstKey).Error; err == nil {
		t.Fatal("duplicate resource upload key should be rejected")
	}
}

func TestMigrateSchemaRepairsLegacyAssetFoldersMigrationOrder(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-legacy-v6-order?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.TaskLog{}, &model.Result{}, &model.TaskTextDelta{}, &model.Resource{}, &model.Asset{}, &model.AssetFolder{}, &model.ModelChannel{}, &model.ChannelModel{}, &model.ChannelModelPriceTier{}, &model.BillingOrder{}, &model.OAuthState{}); err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&schemaMigration{}); err != nil {
		t.Fatal(err)
	}
	for _, item := range schemaMigrations[:5] {
		if err := db.Create(&schemaMigration{Version: item.version, Name: item.name, Checksum: item.checksum, AppliedAt: time.Now().UTC()}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&schemaMigration{Version: 6, Name: "asset_library_folders", Checksum: assetLibraryFoldersChecksum, AppliedAt: time.Now().UTC()}).Error; err != nil {
		t.Fatal(err)
	}

	if err := MigrateSchema(db); err != nil {
		t.Fatalf("repair legacy migration order: %v", err)
	}
	if !db.Migrator().HasColumn(&model.Resource{}, "playback_status") || !db.Migrator().HasColumn(&model.Resource{}, "playback_object_key") || !db.Migrator().HasColumn(&model.Resource{}, "playback_error") {
		t.Fatal("legacy database did not receive resource playback columns")
	}
	status, err := ReadSchemaStatus(db)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Ready || status.Current != CurrentSchemaVersion {
		t.Fatalf("unexpected repaired schema status: %#v", status)
	}
	var applied schemaMigration
	if err := db.First(&applied, "version = ?", 6).Error; err != nil {
		t.Fatal(err)
	}
	if applied.Name != "asset_library_folders" || applied.Checksum != assetLibraryFoldersChecksum {
		t.Fatalf("historical migration 6 must be preserved: %#v", applied)
	}
	var playback schemaMigration
	if err := db.First(&playback, "version = ?", 7).Error; err != nil {
		t.Fatal(err)
	}
	if playback.Name != "resource_playback_variant" || playback.Checksum != resourcePlaybackChecksum {
		t.Fatalf("migration 7 must supply playback schema: %#v", playback)
	}
}

func TestMigrateSchemaRollsBackFailedMigration(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-rollback?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}

	original := schemaMigrations
	schemaMigrations = append(append([]migration(nil), original...), migration{
		version:  CurrentSchemaVersion + 1,
		name:     "rollback_probe",
		checksum: "sha256:rollback-probe",
		apply: func(tx *gorm.DB) error {
			if err := tx.Exec("CREATE TABLE migration_rollback_probe (id INTEGER PRIMARY KEY)").Error; err != nil {
				return err
			}
			return errors.New("forced migration failure")
		},
	})
	t.Cleanup(func() { schemaMigrations = original })

	if err := MigrateSchema(db); err == nil || !strings.Contains(err.Error(), "forced migration failure") {
		t.Fatalf("expected forced migration failure, got %v", err)
	}
	if db.Migrator().HasTable("migration_rollback_probe") {
		t.Fatal("failed migration left a partial table behind")
	}
	var count int64
	if err := db.Model(&schemaMigration{}).Where("version = ?", CurrentSchemaVersion+1).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("failed migration was recorded: %d", count)
	}
}

func TestRequireSchemaVersionRejectsUninitializedDatabase(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-uninitialized?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := RequireSchemaVersion(db); err == nil || !strings.Contains(err.Error(), "请先执行 migrate-schema up") {
		t.Fatalf("expected missing migration error, got %v", err)
	}
}

func TestMigrateSchemaV13AddsCloudAgentCanvasMutation(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-cloud-agent-canvas-mutation?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasTable(&model.CloudAgentCanvasMutation{}) {
		t.Fatal("migration v13 did not create cloud agent canvas mutation table")
	}
	for _, field := range []string{"RunID", "BeforeSnapshotHash", "AfterSnapshotHash", "BeforeJSON", "HasSubmittedTask", "Status"} {
		if !db.Migrator().HasColumn(&model.CloudAgentCanvasMutation{}, field) {
			t.Fatalf("migration v13 did not add %s", field)
		}
	}
}

func TestMigrateSchemaV30AddsBuiltinTools(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-builtin-tools-v30?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasTable(&model.Tool{}) {
		t.Fatal("migration v30 did not create tools table")
	}
}

func TestMigrateSchemaV31AddsToolUserActions(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-tool-user-actions-v31?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasTable(&model.ToolFavorite{}) {
		t.Fatal("migration v31 did not create tool_favorites table")
	}
}

func TestToolsUpgradeFromMain29PreservesMigrationChecksums(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:tools-main29-upgrade?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&schemaMigration{}); err != nil {
		t.Fatal(err)
	}
	for _, item := range schemaMigrations {
		if item.version > 29 {
			break
		}
		if err := item.apply(db); err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&schemaMigration{Version: item.version, Name: item.name, Checksum: item.checksum, AppliedAt: time.Now()}).Error; err != nil {
			t.Fatal(err)
		}
	}
	// The initial migration uses today's model registry; restore the actual v29
	// boundary so this test proves that v30/v31 create the new tables.
	if err := db.Migrator().DropTable(&model.ToolFavorite{}, &model.Tool{}); err != nil {
		t.Fatal(err)
	}
	if db.Migrator().HasTable(&model.Tool{}) || db.Migrator().HasTable(&model.ToolFavorite{}) {
		t.Fatal("tool tables must not exist before upgrading v29")
	}
	for range 2 {
		if err := MigrateSchema(db); err != nil {
			t.Fatal(err)
		}
	}
	for _, version := range []int64{28, 29} {
		var record schemaMigration
		if err := db.First(&record, version).Error; err != nil {
			t.Fatal(err)
		}
		expected := map[int64]string{28: "sha256:agent-execution-journal-v28", 29: "sha256:agent-resource-leases-v29-20260919"}
		if record.Checksum != expected[version] {
			t.Fatal("main checksum changed")
		}
	}
	if !db.Migrator().HasTable(&model.Tool{}) || !db.Migrator().HasTable(&model.ToolFavorite{}) {
		t.Fatal("tools tables missing")
	}
}

func TestMigrateSchemaV137AddsHotPollingAndStreamingIndexes(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-hot-indexes-v137?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	for _, spec := range []struct {
		entity any
		index  string
	}{
		{&model.CloudAgentExecution{}, "idx_cloud_agent_executions_active_task"},
		{&model.CloudAgentExecution{}, "idx_cloud_agent_executions_active_scan"},
		{&model.Task{}, "idx_tasks_pending_media_checkpoint"},
		{&model.PaymentOrder{}, "idx_payment_orders_user_created_id"},
		{&model.PaymentOrder{}, "idx_payment_orders_user_status_product_created"},
		{&model.Resource{}, "idx_resources_provider"},
		{&model.User{}, "idx_users_username_lower"},
		{&model.CloudAgentExecution{}, "idx_cloud_agent_executions_page_obs"},
		{&model.UserSkillState{}, "idx_user_skill_states_skill_added"},
	} {
		if !db.Migrator().HasIndex(spec.entity, spec.index) {
			t.Fatalf("expected index %s to exist after migration", spec.index)
		}
	}
	if !db.Migrator().HasColumn(&model.CloudAgentExecution{}, "PageObservationExpiresAt") {
		t.Fatal("expected page_observation_expires_at column on cloud_agent_executions")
	}
}

func TestOptimizeStorageUsageTriggersV150(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: fmt.Sprintf("file:storage-triggers-v150-%p?mode=memory&cache=shared", t)})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	readUsage := func(userID, source string) (int64, int64) {
		var row struct {
			RowsUsed  int64
			BytesUsed int64
		}
		if err := db.Table("storage_usage_totals").Select("rows_used, bytes_used").Where("user_id = ? AND source = ?", userID, source).Scan(&row).Error; err != nil {
			t.Fatal(err)
		}
		return row.RowsUsed, row.BytesUsed
	}
	if err := db.Table("tasks").Create(map[string]any{"id": "t1", "user_id": "u1", "prompt": "hello", "status": "queued"}).Error; err != nil {
		t.Fatal(err)
	}
	rows, bytes := readUsage("u1", "tasks")
	if rows != 1 || bytes != 5 {
		t.Fatalf("after insert got rows=%d bytes=%d, want 1, 5", rows, bytes)
	}
	// Non-counted column update must not alter totals.
	if err := db.Table("tasks").Where("id = ?", "t1").Update("status", "running").Error; err != nil {
		t.Fatal(err)
	}
	rows, bytes = readUsage("u1", "tasks")
	if rows != 1 || bytes != 5 {
		t.Fatalf("after non-counted update got rows=%d bytes=%d, want 1, 5", rows, bytes)
	}
	// Counted column update adjusts delta accurately.
	if err := db.Table("tasks").Where("id = ?", "t1").Update("prompt", "hello world").Error; err != nil {
		t.Fatal(err)
	}
	rows, bytes = readUsage("u1", "tasks")
	if rows != 1 || bytes != 11 {
		t.Fatalf("after prompt update got rows=%d bytes=%d, want 1, 11", rows, bytes)
	}
	// Owner change decrements old user and increments new user.
	if err := db.Table("tasks").Where("id = ?", "t1").Update("user_id", "u2").Error; err != nil {
		t.Fatal(err)
	}
	if r1, b1 := readUsage("u1", "tasks"); r1 != 0 || b1 != 0 {
		t.Fatalf("old owner after move got rows=%d bytes=%d, want 0, 0", r1, b1)
	}
	if r2, b2 := readUsage("u2", "tasks"); r2 != 1 || b2 != 11 {
		t.Fatalf("new owner after move got rows=%d bytes=%d, want 1, 11", r2, b2)
	}
	// Delete decrements owner.
	if err := db.Table("tasks").Where("id = ?", "t1").Delete(nil).Error; err != nil {
		t.Fatal(err)
	}
	if r2, b2 := readUsage("u2", "tasks"); r2 != 0 || b2 != 0 {
		t.Fatalf("after delete got rows=%d bytes=%d, want 0, 0", r2, b2)
	}
}

func TestMigrationV153PaymentOrdersCompositeIndexes(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-v153-payment-indexes?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	for _, indexName := range []string{"idx_payment_orders_user_kind_status_ends", "idx_payment_orders_status_queried"} {
		if !db.Migrator().HasIndex(&model.PaymentOrder{}, indexName) {
			t.Fatalf("expected payment_orders index %s after MigrateSchema", indexName)
		}
	}
}

func TestMigrationV154TaskAndCloudAgentPartialIndexes(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-v154-partial-indexes?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasIndex(&model.Task{}, "idx_tasks_pending_media_checkpoint") {
		t.Fatal("expected tasks index idx_tasks_pending_media_checkpoint after MigrateSchema")
	}
	if !db.Migrator().HasIndex(&model.CloudAgentExecution{}, "idx_cloud_agent_executions_active_recovery") {
		t.Fatal("expected cloud_agent_executions index idx_cloud_agent_executions_active_recovery after MigrateSchema")
	}
}

func TestMigrationV155CanonicalEmailAndDropDupIndex(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-v155-canonical-email?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasColumn(&model.User{}, "canonical_email") {
		t.Fatal("expected users.canonical_email column after MigrateSchema")
	}
	if !db.Migrator().HasIndex(&model.User{}, "idx_users_canonical_email_nonempty") {
		t.Fatal("expected users index idx_users_canonical_email_nonempty after MigrateSchema")
	}
	if db.Migrator().HasIndex(&model.Asset{}, "idx_assets_expired_page") {
		t.Fatal("expected duplicate index idx_assets_expired_page to be dropped after MigrateSchema")
	}
	user := model.User{ID: "u-canon-1", Username: "canon1", Email: "A.B+tag@googlemail.com", Status: model.UserStatusActive}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	var stored model.User
	if err := db.First(&stored, "id = ?", user.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.CanonicalEmail != "ab@gmail.com" {
		t.Fatalf("canonical_email = %q, want ab@gmail.com", stored.CanonicalEmail)
	}
	if err := db.Exec("UPDATE users SET canonical_email = '' WHERE id = ?", user.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateCanonicalEmailAndCleanupAssetIndexV155(db); err != nil {
		t.Fatal(err)
	}
	if err := db.First(&stored, "id = ?", user.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.CanonicalEmail != "ab@gmail.com" {
		t.Fatalf("backfilled canonical_email = %q, want ab@gmail.com", stored.CanonicalEmail)
	}
}

func TestMigrationV156APICallLogResourcesAndIndexes(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-v156-log-resources?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasTable(&model.APICallLogResource{}) {
		t.Fatal("expected api_call_log_resources table after MigrateSchema")
	}
	for _, indexName := range []string{
		"idx_cloud_agent_executions_user_conv_created",
		"idx_cloud_agent_executions_user_completed_updated",
	} {
		if !db.Migrator().HasIndex(&model.CloudAgentExecution{}, indexName) {
			t.Fatalf("expected cloud_agent_executions index %s after MigrateSchema", indexName)
		}
	}
	if !db.Migrator().HasIndex(&model.LoginLog{}, "idx_login_logs_created_id") {
		t.Fatal("expected login_logs index idx_login_logs_created_id after MigrateSchema")
	}
	logRow := model.ApiCallLog{
		ID:                    "v156-log-1",
		UserID:                "u1",
		Capability:            "video",
		RequestKind:           "create",
		GenerationContentJSON: `{"version":1,"references":[{"resourceId":"res-1"},{"resourceId":"res-2"}]}`,
	}
	if err := db.Create(&logRow).Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateV156InTx(db); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.Model(&model.APICallLogResource{}).Where("api_call_log_id = ? AND resource_id IN ?", logRow.ID, []string{"res-1", "res-2"}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("api_call_log_resources count = %d, want 2", count)
	}
}

func TestMigrationV158CompositeIndexes(t *testing.T) {
	db, err := Open(Config{Driver: "sqlite", DSN: "file:migration-v158-composite-indexes?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		entity any
		index  string
	}{
		{&model.BillingOrder{}, "idx_billing_orders_status_updated"},
		{&model.EcommerceAgentRun{}, "idx_ecommerce_agent_runs_status_updated"},
		{&model.EcommerceAgentRun{}, "idx_ecommerce_agent_runs_user_project_created"},
		{&model.TaskTextDelta{}, "idx_task_text_delta_user_bytes"},
	} {
		if !db.Migrator().HasIndex(check.entity, check.index) {
			t.Fatalf("expected index %s after MigrateSchema", check.index)
		}
	}
	// Idempotent re-run must succeed without error.
	if err := migrateV158CompositeIndexes(db); err != nil {
		t.Fatalf("migrateV158CompositeIndexes re-run failed: %v", err)
	}
}
