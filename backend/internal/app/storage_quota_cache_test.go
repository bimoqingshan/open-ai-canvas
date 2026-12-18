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

	// 3. 85%-98% 区间在短 TTL 内应继续命中单调追踪缓存，>=98% 时回退 DB 精确扫描。
	svc.storageUsageCache.setTask("u-cache", repository.UserStorageUsage{TaskCount: 90, APICallCount: 90, TaskBytes: 12345}, time.Now())
	gotNear, err := svc.cachedTaskStorageUsage(svc.repo, "u-cache", 64, policy)
	if err != nil {
		t.Fatal(err)
	}
	if gotNear.TaskCount != 90 {
		t.Fatalf("85-98%% near-limit missed cache: got TaskCount=%d, want 90", gotNear.TaskCount)
	}
	svc.storageUsageCache.setTask("u-cache", repository.UserStorageUsage{TaskCount: 98, APICallCount: 90, TaskBytes: 12345}, time.Now())
	gotCeiling, err := svc.cachedTaskStorageUsage(svc.repo, "u-cache", 64, policy)
	if err != nil {
		t.Fatal(err)
	}
	if gotCeiling.TaskCount == 98 {
		t.Fatalf(">=98%% ceiling should fall back to exact DB scan, got cached %d", gotCeiling.TaskCount)
	}
}
