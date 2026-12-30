package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yingce/backend/internal/database"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
	"yingce/backend/internal/service"

	"gorm.io/gorm"
)

func openPriceTierDB(t *testing.T, driver, dsn string) *gorm.DB {
	t.Helper()
	db, err := database.Open(database.Config{Driver: driver, DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

func TestPriceTierMigrationSQLite(t *testing.T) {
	testPriceTierMigration(t, openPriceTierDB(t, "sqlite", filepath.Join(t.TempDir(), "tiers.db")))
}

func TestPriceTierMigrationImageBackfill(t *testing.T) {
	db := openPriceTierDB(t, "sqlite", filepath.Join(t.TempDir(), "image.db"))
	seedPriceTierFamilies(t, db)
	if err := db.Model(&model.ChannelModel{ID: "image"}).Update("price_version", 7).Error; err != nil {
		t.Fatal(err)
	}
	for _, quality := range []string{"1k", "2k", "4k"} {
		code := "image-2-" + quality
		for _, row := range []any{
			&model.ChannelModel{ID: code, ChannelID: "channel", ModelKey: "gpt-" + code, Capability: "image", Protocol: model.ChannelInterfaceOpenAIImage, BillingMode: "fixed_request", Enabled: true, PriceConfigured: true, UnitPriceMicrocredits: 100},
			&model.LogicalModel{ID: code, Code: code, ActiveRevisionID: code},
			&model.LogicalModelRevision{ID: code, LogicalModelID: code, Version: 1},
			&model.LogicalModelRoute{ID: code, LogicalModelRevisionID: code, ChannelModelID: code},
		} {
			if err := db.Create(row).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	repo := repository.New(db)
	plan, err := buildImage2Plan(repo)
	if err != nil {
		t.Fatal(err)
	}
	if plan.alreadySynced || !plan.needsLogicalBinding() {
		t.Fatal("missing price tiers must be saved and the logical model refreshed")
	}
	if err := repo.SaveChannelModelWithPriceTiers(&plan.channelModel, plan.priceTiers); err != nil {
		t.Fatal(err)
	}
	saved, err := repo.ChannelModel("image")
	if err != nil || saved.PriceVersion != 8 || len(saved.PriceTiers) != 3 {
		t.Fatalf("image model after backfill = %+v, err=%v", saved, err)
	}
}

func TestPriceTierMigrationPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("CANVAS_TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("CANVAS_TEST_POSTGRES_DSN is not configured")
	}
	base := openPriceTierDB(t, "postgres", dsn)
	schema := fmt.Sprintf("price_tier_migration_%d", time.Now().UnixNano())
	if err := base.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := base.Exec("DROP SCHEMA " + schema + " CASCADE").Error; err != nil {
			t.Error(err)
		}
	})
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	db := openPriceTierDB(t, "postgres", parsed.String())
	var current string
	if err := db.Raw("SELECT current_schema()").Scan(&current).Error; err != nil || current != schema {
		t.Fatalf("test schema = %q, err=%v", current, err)
	}
	testPriceTierMigration(t, db)
}

func seedPriceTierFamilies(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.AutoMigrate(&model.User{}, &model.ModelChannel{}, &model.ChannelModel{}, &model.ChannelModelPriceTier{},
		&model.LogicalModel{}, &model.LogicalModelRevision{}, &model.LogicalModelRoute{}, &model.IDSequence{},
		&model.AdminAuditEvent{}, &model.Task{}); err != nil {
		t.Fatal(err)
	}
	create := func(row any) {
		t.Helper()
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	create(&model.User{ID: "admin", Role: model.UserRoleAdmin, Email: "admin@example.com"})
	create(&model.ModelChannel{ID: "channel", Scope: model.ChannelScopeSystem, Enabled: true, RetiredModelsJSON: `["models/previous"]`})
	config, err := json.Marshal(service.DefaultModelCapabilityConfigForModel(string(model.ChannelInterfaceVolcengineArkVideo), "seedance-2-0"))
	if err != nil {
		t.Fatal(err)
	}
	// 第一组需要新建价格档，第二组有系统模型但前台仍指向旧 SKU，其余组已完成。
	for i, code := range familyCodes {
		channelModel := model.ChannelModel{
			ID: "model-" + code, ChannelID: "channel", ModelKey: code, ProviderModelKey: "seedance-2-0",
			DisplayName: code, Capability: "video", Protocol: model.ChannelInterfaceVolcengineArkVideo,
			Enabled: true, PriceConfigured: true, BillingMode: "per_second", UnitPriceMicrocredits: 100,
			PriceVersion: 1, CapabilityVersion: 1, CapabilityConfigJSON: string(config),
		}
		logical := model.LogicalModel{
			ID: "logical-" + code, Code: code, Name: code, Capability: "video", Enabled: true,
			SourceChannelModelID: channelModel.ID, LegacyModelIDsJSON: `["older-id"]`,
			ActiveRevisionID: "rev-" + code, RevisionSequence: 1,
		}
		if i == 1 {
			create(&channelModel)
			create(&model.ChannelModelPriceTier{
				ID: "existing-tier", ChannelModelID: channelModel.ID, SelectorKey: `{"vquality":"720p"}`, SelectorJSON: `{"vquality":"720p"}`,
				Resolution: "720p", ProviderModelKey: channelModel.ProviderModelKey, BillingMode: "per_second",
				UnitPriceMicrocredits: 100, PriceConfigured: true, Enabled: true, PriceVersion: 1,
			})
		}
		if i < 2 {
			channelModel.ID = "old-" + code
			channelModel.ModelKey += "-720p"
			logical.SourceChannelModelID = ""
		}
		create(&channelModel)
		create(&logical)
		create(&model.LogicalModelRevision{ID: logical.ActiveRevisionID, LogicalModelID: logical.ID, Version: 1})
		create(&model.LogicalModelRoute{ID: "route-" + code, LogicalModelRevisionID: logical.ActiveRevisionID, ChannelModelID: channelModel.ID, Enabled: true, Weight: 100})
	}
	create(&model.ChannelModel{ID: "unrelated", ChannelID: "channel", ModelKey: familyCodes[1] + "-pro", Capability: "video", Protocol: model.ChannelInterfaceVolcengineArkVideo, Enabled: true})
	create(&model.ChannelModel{ID: "image", ChannelID: "channel", ModelKey: "gpt-image-2", Capability: "image", Protocol: model.ChannelInterfaceOpenAIImage})
	create(&model.LogicalModel{ID: "logical-image", Code: "image-2", SourceChannelModelID: "image"})
}

func testPriceTierMigration(t *testing.T, db *gorm.DB) {
	t.Helper()
	t.Setenv("REDIS_URL", "")
	seedPriceTierFamilies(t, db)
	dir := t.TempDir()
	first, second := familyCodes[0], familyCodes[1]
	count := func(row any, want int64, where string, args ...any) {
		t.Helper()
		var got int64
		if err := db.Model(row).Where(where, args...).Count(&got).Error; err != nil || got != want {
			t.Fatalf("%T count for %s = %d, want %d, err=%v", row, where, got, want, err)
		}
	}
	unchanged := func() {
		t.Helper()
		count(&model.IDSequence{}, 0, "")
		count(&model.AdminAuditEvent{}, 0, "")
		count(&model.ChannelModel{}, 0, "model_key = ?", first)
		count(&model.ChannelModel{}, 2, "id IN ?", []string{"old-" + first, "old-" + second})
		count(&model.ChannelModelPriceTier{}, 1, "")
		count(&model.LogicalModel{}, 2, "source_channel_model_id = ? AND revision_sequence = ?", "", 1)
		count(&model.LogicalModelRevision{}, 0, "version > ?", 1)
	}
	if err := migratePriceTiers(db, dir, false); err != nil {
		t.Fatal(err)
	}
	unchanged()

	task := model.Task{ID: "active", UserID: "admin", Status: model.TaskStatusQueued, ChannelModelID: "old-" + second}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	if err := migratePriceTiers(db, dir, true); err == nil || !strings.Contains(err.Error(), "任务引用旧 SKU") {
		t.Fatalf("expected active task to block the second family, got %v", err)
	}
	unchanged()
	if err := db.Model(&task).Update("status", model.TaskStatusSucceeded).Error; err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		row                  any
		field, restore, want string
	}{
		{&model.LogicalModel{ID: "logical-" + second}, "legacy_model_ids_json", `["older-id"]`, "旧 ID 映射"},
		{&model.ModelChannel{ID: "channel"}, "retired_models_json", `["models/previous"]`, "退役模型列表"},
	} {
		if err := db.Model(tc.row).Update(tc.field, `["broken"`).Error; err != nil {
			t.Fatal(err)
		}
		if err := migratePriceTiers(db, dir, true); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("expected %s failure, got %v", tc.field, err)
		}
		unchanged()
		if err := db.Model(tc.row).Update(tc.field, tc.restore).Error; err != nil {
			t.Fatal(err)
		}
	}

	if err := migratePriceTiers(db, dir, true); err != nil {
		t.Fatal(err)
	}
	count(&model.ChannelModel{}, 1, "id = ?", "old-"+first)
	count(&model.ChannelModel{}, 0, "id = ?", "old-"+second)
	count(&model.ChannelModelPriceTier{}, 2, "")
	count(&model.LogicalModel{}, 1, "code = ? AND source_channel_model_id = ? AND legacy_model_ids_json = ?", second, "model-"+second, `["older-id"]`)
	count(&model.AdminAuditEvent{}, 2, "")
	var channel model.ModelChannel
	if err := db.First(&channel, "id = ?", "channel").Error; err != nil {
		t.Fatal(err)
	}
	retired, err := decodeRetiredModelKeys(channel.RetiredModelsJSON)
	if err != nil || retired["previous"] != "models/previous" || retired[second+"-720p"] == "" {
		t.Fatalf("retired models = %v, err=%v", retired, err)
	}

	// 已完成绑定后，重跑只能清理既有识别规则命中的旧型号，不得重发版本或改写历史任务。
	if err := migratePriceTiers(db, dir, true); err != nil {
		t.Fatal(err)
	}
	count(&model.ChannelModel{}, 1, "id = ?", "unrelated")
	count(&model.ChannelModel{}, 0, "id = ?", "old-"+first)
	count(&model.Task{}, 1, "id = ? AND channel_model_id = ?", task.ID, task.ChannelModelID)
	count(&model.AdminAuditEvent{}, 2, "")
	for _, code := range []string{first, second} {
		graph, err := repository.New(db).LogicalModelGraph("logical-"+code, true)
		if err != nil || graph.Revision == nil || graph.Revision.Version != 2 || len(graph.ChannelModels) != 1 || graph.ChannelModels[0].ModelKey != code {
			t.Fatalf("unexpected route after rerun: %s graph=%+v err=%v", code, graph, err)
		}
	}
}
