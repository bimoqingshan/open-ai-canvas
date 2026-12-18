package app

import (
	"testing"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

func TestStorageUsageCachePopulatedOnCanvasCommitAndHitOnNegativeTaskDelta(t *testing.T) {
	db := newSQLiteTestDB(t)
	if err := db.AutoMigrate(&model.SystemSetting{}, &model.Asset{}, &model.CanvasProject{}, &model.CanvasMutationReceipt{}, &model.Task{}, &model.TaskLog{}, &model.Result{}, &model.TaskTextDelta{}, &model.ApiCallLog{}); err != nil {
		t.Fatal(err)
	}
	svc := &Service{repo: repository.New(db)}
	policy := RuntimeResourcePolicy{AssetCount: 100, CanvasCount: 100, StructuredDataMB: 100, TaskCount: 100, APICallLogCount: 100, TaskDataGB: 1}

	// 1. CanvasQuotaCheck: check 时（事务内）不得提前写入缓存；onCommitted 后必须写入并可被后续操作命中。
	check, onCommitted, err := canvasHost{svc: svc}.CanvasQuotaCheck("u-cache")
	if err != nil {
		t.Fatal(err)
	}
	if err := check(svc.repo, true, 512); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.storageUsageCache.getStructured("u-cache", time.Now()); ok {
		t.Fatal("CanvasQuotaCheck populated structured cache before commit")
	}
	onCommitted(1, 512)
	usage, ok := svc.storageUsageCache.getStructured("u-cache", time.Now())
	if !ok || usage.CanvasCount != 1 || usage.CanvasBytes != 512 {
		t.Fatalf("structured cache after commit = %#v, ok=%v", usage, ok)
	}

	// 2. cachedTaskStorageUsage 在 incomingBytes < 0 时也应命中 20s 缓存，不再重查 DB。
	svc.storageUsageCache.setTask("u-cache", repository.UserStorageUsage{TaskCount: 7, APICallCount: 3, TaskBytes: 12345}, time.Now())
	if err := db.Create(&model.Task{ID: "t-db-only", UserID: "u-cache", Type: "canvas_image", Status: model.TaskStatusQueued, InputJSON: `{"prompt":"new-db-row"}`}).Error; err != nil {
		t.Fatal(err)
	}
	got, err := svc.cachedTaskStorageUsage(svc.repo, "u-cache", -4096, policy)
	if err != nil {
		t.Fatal(err)
	}
	if got.TaskCount != 7 || got.TaskBytes != 12345 {
		t.Fatalf("negative incomingBytes bypassed task storage cache: %#v", got)
	}
}
