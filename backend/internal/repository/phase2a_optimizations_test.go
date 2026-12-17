package repository

import (
	"fmt"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"yingce/backend/internal/model"
)

func TestBillingOrdersByIDsChunksLargeBatches(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.BillingOrder{}); err != nil {
		t.Fatal(err)
	}
	const count = 650
	orders := make([]model.BillingOrder, 0, count)
	ids := make([]string, 0, count+10)
	taskIDs := make([]string, 0, count+10)
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("order-%04d", i)
		taskID := fmt.Sprintf("task-%04d", i)
		orders = append(orders, model.BillingOrder{
			ID:             id,
			UserID:         "user-1",
			TaskID:         taskID,
			IdempotencyKey: id,
			Status:         model.BillingStatusSettled,
		})
		ids = append(ids, id)
		taskIDs = append(taskIDs, taskID)
	}
	// Include duplicates and empty strings to verify deduplication.
	ids = append(ids, "", "order-0001", "order-0649")
	taskIDs = append(taskIDs, "", "task-0001", "task-0649")
	if err := db.CreateInBatches(&orders, 100).Error; err != nil {
		t.Fatal(err)
	}
	repo := New(db)
	byID, err := repo.BillingOrdersByIDs(ids)
	if err != nil {
		t.Fatalf("BillingOrdersByIDs error = %v", err)
	}
	if len(byID) != count {
		t.Fatalf("BillingOrdersByIDs len = %d, want %d", len(byID), count)
	}
	byTaskID, err := repo.BillingOrdersByTaskIDs("user-1", taskIDs)
	if err != nil {
		t.Fatalf("BillingOrdersByTaskIDs error = %v", err)
	}
	if len(byTaskID) != count {
		t.Fatalf("BillingOrdersByTaskIDs len = %d, want %d", len(byTaskID), count)
	}
}

func TestAPICallLogResourceReferencesForUsersScopesByUser(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.ApiCallLog{}); err != nil {
		t.Fatal(err)
	}
	resA := "res_11111111111111111111111111111111"
	resB := "res_22222222222222222222222222222222"
	if err := db.Create([]model.ApiCallLog{
		{ID: "log-a", UserID: "user-a", Capability: "video", RequestKind: "create", GenerationContentJSON: `{"version":1,"references":[{"resourceId":"` + resA + `"}]}`},
		{ID: "log-b", UserID: "user-b", Capability: "video", RequestKind: "create", GenerationContentJSON: `{"version":1,"references":[{"resourceId":"` + resB + `"}]}`},
	}).Error; err != nil {
		t.Fatal(err)
	}
	repo := New(db)
	refs, err := repo.APICallLogResourceReferencesForUsers([]string{"user-a"}, []string{resA, resB})
	if err != nil {
		t.Fatalf("APICallLogResourceReferencesForUsers error = %v", err)
	}
	if len(refs) != 1 || refs[0].ID != "log-a" || refs[0].ResourceID != resA {
		t.Fatalf("expected only user-a ref for resA, got %#v", refs)
	}
}

func TestCloudAgentConversationsGroupingCanvasFilterAndCursor(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.CloudAgentExecution{}); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	runs := []model.CloudAgentExecution{
		// conv-cross started on canvas-1, latest turn moved to canvas-2.
		{ID: "r1", UserID: "u1", ConversationID: "conv-cross", CanvasID: "canvas-1", Status: "completed", CreatedAt: base, UpdatedAt: base.Add(1 * time.Minute)},
		{ID: "r2", UserID: "u1", ConversationID: "conv-cross", CanvasID: "canvas-2", Status: "completed", CreatedAt: base.Add(2 * time.Minute), UpdatedAt: base.Add(5 * time.Minute)},
		// conv-c1 stays on canvas-1 and is newer than conv-old.
		{ID: "r3", UserID: "u1", ConversationID: "conv-c1", CanvasID: "canvas-1", Status: "completed", CreatedAt: base.Add(3 * time.Minute), UpdatedAt: base.Add(4 * time.Minute)},
		// Legacy single-turn run without ConversationID on canvas-1.
		{ID: "r4", UserID: "u1", ConversationID: "", CanvasID: "canvas-1", Status: "completed", CreatedAt: base.Add(1 * time.Minute), UpdatedAt: base.Add(2 * time.Minute)},
		// Other user's conversation must not appear.
		{ID: "r5", UserID: "u2", ConversationID: "conv-other", CanvasID: "canvas-1", Status: "completed", CreatedAt: base.Add(6 * time.Minute), UpdatedAt: base.Add(6 * time.Minute)},
	}
	if err := db.Create(&runs).Error; err != nil {
		t.Fatal(err)
	}
	repo := New(db)

	// Filtering by canvas-1 must include conv-cross (because r1 touched canvas-1) and return its latest run r2.
	// Ordering is by CreatedAt DESC, ID DESC -> r3 (+3m), r2 (+2m), r4 (+1m).
	page1, err := repo.CloudAgentConversations("u1", "canvas-1", nil, 2)
	if err != nil {
		t.Fatalf("page1 error = %v", err)
	}
	if len(page1) != 2 || page1[0].ID != "r3" || page1[1].ID != "r2" {
		t.Fatalf("page1 = %#v, want [r3, r2]", page1)
	}
	// Cursor pagination from r2 returns r4.
	page2, err := repo.CloudAgentConversations("u1", "canvas-1", &CloudAgentHistoryCursor{CreatedAt: page1[1].CreatedAt, ID: page1[1].ID}, 2)
	if err != nil {
		t.Fatalf("page2 error = %v", err)
	}
	if len(page2) != 1 || page2[0].ID != "r4" {
		t.Fatalf("page2 = %#v, want [r4]", page2)
	}
}

func TestCleanupTaskTextDeltasBatchesAndPreservesFailedDraft(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Task{}, &model.TaskTextDelta{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	expired := now.Add(-time.Minute)
	active := now.Add(time.Hour)

	const taskCount = 215 // exceeds textReplayCleanupBatchSize (200)
	tasks := make([]model.Task, 0, taskCount+1)
	deltas := make([]model.TaskTextDelta, 0, taskCount*2+2)
	for i := 0; i < taskCount; i++ {
		tid := fmt.Sprintf("t-%03d", i)
		status := model.TaskStatusSucceeded
		if i%5 == 0 {
			status = model.TaskStatusFailed
		}
		tasks = append(tasks, model.Task{ID: tid, UserID: "u1", Status: status})
		deltas = append(deltas,
			model.TaskTextDelta{ID: tid + "-1", UserID: "u1", TaskID: tid, Sequence: 1, Content: "hello ", ExpiresAt: expired},
			model.TaskTextDelta{ID: tid + "-2", UserID: "u1", TaskID: tid, Sequence: 2, Content: tid, ExpiresAt: expired},
		)
	}
	tasks = append(tasks, model.Task{ID: "t-active", UserID: "u1", Status: model.TaskStatusRunning})
	deltas = append(deltas,
		model.TaskTextDelta{ID: "active-1", UserID: "u1", TaskID: "t-active", Sequence: 1, Content: "keep", ExpiresAt: active},
		model.TaskTextDelta{ID: "orphan-1", UserID: "u1", TaskID: "missing-task", Sequence: 1, Content: "orphan", ExpiresAt: active},
	)
	if err := db.CreateInBatches(&tasks, 100).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.CreateInBatches(&deltas, 100).Error; err != nil {
		t.Fatal(err)
	}

	repo := New(db)
	deleted, err := repo.CleanupTaskTextDeltas(now)
	if err != nil {
		t.Fatalf("CleanupTaskTextDeltas error = %v", err)
	}
	wantDeleted := int64(taskCount*2 + 1) // all expired + 1 orphan
	if deleted != wantDeleted {
		t.Fatalf("deleted = %d, want %d", deleted, wantDeleted)
	}
	var failedTask model.Task
	if err := db.First(&failedTask, "id = ?", "t-000").Error; err != nil {
		t.Fatal(err)
	}
	if failedTask.TextDraft != "hello t-000" {
		t.Fatalf("failed task draft = %q, want %q", failedTask.TextDraft, "hello t-000")
	}
	var remaining int64
	if err := db.Model(&model.TaskTextDelta{}).Count(&remaining).Error; err != nil || remaining != 1 {
		t.Fatalf("remaining deltas = %d (err=%v), want 1", remaining, err)
	}
}

func TestRetainedOfficialResourceByUserSQLPreFilter(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.CanvasProject{}, &model.Resource{}, &model.OfficialAsset{}); err != nil {
		t.Fatal(err)
	}
	publishedAt := time.Now().Add(-time.Hour)
	resID := "res_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	otherResID := "res_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if err := db.Create([]model.Resource{
		{ID: resID, UserID: "admin", Status: model.ResourceStatusReady},
		{ID: otherResID, UserID: "admin", Status: model.ResourceStatusReady},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create([]model.OfficialAsset{
		{ID: "oa-1", ResourceID: resID, Status: model.OfficialAssetStatusUnpublished, PublishedAt: &publishedAt},
		{ID: "oa-2", ResourceID: otherResID, Status: model.OfficialAssetStatusUnpublished, PublishedAt: &publishedAt},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create([]model.CanvasProject{
		{ID: "c-other", UserID: "user-1", PayloadJSON: `{"nodes":[]}`},
		{ID: "c-ref", UserID: "user-1", PayloadJSON: `{"nodes":[{"id":"n1","metadata":{"storageKey":"resource:` + resID + `"}}]}`},
	}).Error; err != nil {
		t.Fatal(err)
	}
	repo := New(db)
	allowed, err := repo.RetainedOfficialResourceByUser("user-1", resID)
	if err != nil || !allowed {
		t.Fatalf("expected retained resource allowed, got allowed=%t err=%v", allowed, err)
	}
	allowedOther, err := repo.RetainedOfficialResourceByUser("user-1", otherResID)
	if err != nil || allowedOther {
		t.Fatalf("expected unreferenced resource denied, got allowed=%t err=%v", allowedOther, err)
	}
}
