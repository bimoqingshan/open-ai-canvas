package app

import (
	"errors"
	"testing"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestValidateStructuredStorageQuotaRejectsBytesAndCounts(t *testing.T) {
	policy := defaultRuntimePolicy().Resource
	usage := repository.UserStorageUsage{AssetBytes: megabytes(policy.StructuredDataMB) - 8, AssetCount: policy.AssetCount}
	if err := validateStructuredStorageQuotaWithPolicy(usage, "asset", false, 9, policy); err == nil {
		t.Fatal("validateStructuredStorageQuota() byte error = nil")
	}
	err := validateStructuredStorageQuotaWithPolicy(usage, "asset", true, 0, policy)
	var quota *AppError
	if err == nil || !errors.As(err, &quota) || quota.Code != CodeQuotaExceeded || quota.Status != CodeForbidden {
		t.Fatalf("validateStructuredStorageQuota() count error = %v", err)
	}
}

func TestValidateStructuredStorageQuotaAllowsReplacementThatShrinksData(t *testing.T) {
	policy := defaultRuntimePolicy().Resource
	usage := repository.UserStorageUsage{AssetBytes: megabytes(policy.StructuredDataMB), AssetCount: policy.AssetCount}
	if err := validateStructuredStorageQuotaWithPolicy(usage, "asset", false, -1, policy); err != nil {
		t.Fatalf("validateStructuredStorageQuota() error = %v", err)
	}
}

func TestValidateTaskStorageQuotaRejectsHistoryGrowth(t *testing.T) {
	policy := defaultRuntimePolicy().Resource
	if err := validateTaskStorageQuotaWithPolicy(repository.UserStorageUsage{TaskCount: policy.TaskCount}, 0, policy); err == nil {
		t.Fatal("validateTaskStorageQuota() count error = nil")
	}
	if err := validateTaskStorageQuotaWithPolicy(repository.UserStorageUsage{TaskBytes: gigabytes(policy.TaskDataGB)}, 1, policy); err == nil {
		t.Fatal("validateTaskStorageQuota() byte error = nil")
	}
	if err := validateAPICallLogQuotaWithPolicy(repository.UserStorageUsage{APICallCount: policy.APICallLogCount}, 0, policy); err == nil {
		t.Fatal("validateAPICallLogQuota() count error = nil")
	}
}

func TestUserStorageUsageCountsPersistedPayloads(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(storageQuotaTestModels()...); err != nil {
		t.Fatal(err)
	}
	items := []any{
		&model.Asset{ID: "asset-1", UserID: "user-1", PayloadJSON: "abcd"},
		&model.CanvasProject{ID: "canvas-1", UserID: "user-1", PayloadJSON: "xy"},
		&model.Task{ID: "task-1", UserID: "user-1", Prompt: "p", InputJSON: "{}", ResultJSON: "{}"},
		&model.TaskLog{ID: "log-1", UserID: "user-1", TaskID: "task-1", Message: "m", Payload: "p"},
		&model.Result{ID: "result-1", UserID: "user-1", TaskID: "task-1", URL: "u", Payload: "r"},
		&model.ApiCallLog{ID: "api-log-1", UserID: "user-1", Path: "p", Model: "m", ProviderRequestID: "i", Error: "e", UpstreamURL: "u"},
	}
	for _, item := range items {
		if err := db.Create(item).Error; err != nil {
			t.Fatal(err)
		}
	}
	usage, err := repository.New(db).UserStorageUsage("user-1")
	if err != nil {
		t.Fatal(err)
	}
	if usage.AssetCount != 1 || usage.AssetBytes != 4 || usage.CanvasCount != 1 || usage.CanvasBytes != 2 || usage.TaskCount != 1 || usage.TaskBytes != 14 || usage.APICallCount != 1 {
		t.Fatalf("UserStorageUsage() = %#v", usage)
	}
}

func TestSaveTaskCompletionPersistsRelatedRowsTogether(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(storageQuotaTestModels()...); err != nil {
		t.Fatal(err)
	}
	task := model.Task{ID: "task-1", UserID: "user-1", Status: model.TaskStatusRunning, InputJSON: `{"mode":"text"}`}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	svc := &Service{repo: repository.New(db)}
	if err := svc.saveTaskCompletionWithinStorageQuota(&task, []byte(`{"ok":true}`), []byte(`[{"op":"add"}]`), true); err != nil {
		t.Fatal(err)
	}
	var resultCount int64
	if err := db.Model(&model.Result{}).Count(&resultCount).Error; err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskStatusSucceeded || resultCount != 1 {
		t.Fatalf("completion = status:%s results:%d", task.Status, resultCount)
	}
}

func TestSaveTeamTextCompletionCountsAssetIDBeforeQuotaCheck(t *testing.T) {
	db := newSQLiteTestDB(t)
	if err := db.AutoMigrate(append(storageQuotaTestModels(), &model.BillingOrder{})...); err != nil {
		t.Fatal(err)
	}
	svc := &Service{repo: repository.New(db)}
	policy, err := svc.RuntimePolicy()
	if err != nil {
		t.Fatal(err)
	}
	task := model.Task{ID: "team-text", UserID: model.TeamContentKey("team"), Type: "canvas_text", Status: model.TaskStatusRunning, BillingOrderID: "order", InputJSON: `{"mode":"text"}`}
	order := model.BillingOrder{ID: task.BillingOrderID, TaskID: task.ID, TeamID: "team", UserID: "author"}
	assetID := generationMediaAssetID(task.ID, 0)
	result := []byte(`{"text":"台词"}`)
	finalResult := `{"assetId":"` + assetID + `","text":"台词"}`
	ops := []byte(`[{"op":"add"}]`)
	limit := gigabytes(policy.Resource.TaskDataGB)
	// 用历史增量的字节计数模拟接近配额的账号，实际落库结果含 assetId 后恰好超出 1 字节。
	history := model.TaskTextDelta{ID: "history", UserID: task.UserID, TaskID: "previous", ByteCount: limit - int64(len(task.InputJSON)+len(finalResult)+len(ops)) + 1}
	for _, row := range []any{&task, &order, &history} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	err = svc.saveTaskCompletionWithinStorageQuota(&task, result, ops, true)
	var quota *AppError
	if !errors.As(err, &quota) || quota.Code != CodeQuotaExceeded {
		t.Fatalf("expected quota rejection, got %v", err)
	}
	var stored model.Task
	if err := db.First(&stored, "id = ?", task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskStatusRunning || stored.Status != model.TaskStatusRunning || stored.ResultJSON != "" {
		t.Fatalf("over-quota completion changed task: %s %s %q", task.Status, stored.Status, stored.ResultJSON)
	}
	for _, row := range []any{&model.Asset{}, &model.Result{}} {
		var count int64
		if err := db.Model(row).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("over-quota completion wrote %T: count=%d err=%v", row, count, err)
		}
	}

	if err := db.Model(&history).Update("byte_count", history.ByteCount-1).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.saveTaskCompletionWithinStorageQuota(&task, result, ops, true); err != nil {
		t.Fatal(err)
	}
	var asset model.Asset
	if err := db.First(&asset, "id = ? AND user_id = ?", assetID, task.UserID).Error; err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskStatusSucceeded || task.ResultJSON != finalResult || asset.CreatedBy != order.UserID {
		t.Fatalf("completion = status:%s result:%s author:%s", task.Status, task.ResultJSON, asset.CreatedBy)
	}
	usage, err := svc.repo.UserTaskStorageUsage(task.UserID)
	cached, ok := svc.storageUsageCache.getTask(task.UserID, time.Now())
	if err != nil || usage.TaskBytes != limit || !ok || cached.TaskBytes != limit {
		t.Fatalf("expected exact limit %d, stored=%d cached=%d ok=%v err=%v", limit, usage.TaskBytes, cached.TaskBytes, ok, err)
	}
}

func storageQuotaTestModels() []any {
	return []any{&model.SystemSetting{}, &model.Asset{}, &model.CanvasProject{}, &model.Task{}, &model.TaskResourceReference{}, &model.TaskLog{}, &model.Result{}, &model.ApiCallLog{}, &model.TaskTextDelta{},
		&model.AgentStorageUsage{}, &model.CloudAgentExecution{}, &model.CloudAgentEventRecord{}, &model.CloudAgentMessageRecord{}, &model.CloudAgentPiSession{}, &model.CloudAgentCanvasMutation{},
		&model.MCPStorageUsage{}, &model.MCPConnection{}, &model.MCPToolExecution{}}
}
