package repository

import (
	"testing"
	"time"

	"yingce/backend/internal/model"
)

func TestTokenSettlementUsageSumsParallelTextCreateLogsAndKeepsLatestVideoPoll(t *testing.T) {
	_, db := newRefundedBillingRecoveryRepository(t)
	if err := db.AutoMigrate(&model.ApiCallLog{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	textOrder := model.BillingOrder{
		ID: "text-batch-order", UserID: "user", IdempotencyKey: "text-batch-order",
		Capability: "text", BillingMode: "token", Status: model.BillingStatusRunning,
	}
	videoOrder := model.BillingOrder{
		ID: "video-poll-order", UserID: "user", IdempotencyKey: "video-poll-order",
		Capability: "video", BillingMode: "token", Status: model.BillingStatusRunning,
	}
	if err := db.Create(&textOrder).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&videoOrder).Error; err != nil {
		t.Fatal(err)
	}
	logs := []model.ApiCallLog{
		{ID: "t1", UserID: "user", BillingOrderID: textOrder.ID, Capability: "text", RequestKind: "create", Status: model.ApiCallStatusSucceeded, UsageAvailable: true, InputTokens: 100, OutputTokens: 200, CachedTokens: 10, CacheWriteTokens: 5, CreatedAt: now},
		{ID: "t2", UserID: "user", BillingOrderID: textOrder.ID, Capability: "text", RequestKind: "create", Status: model.ApiCallStatusSucceeded, UsageAvailable: true, InputTokens: 150, OutputTokens: 250, CachedTokens: 20, CacheWriteTokens: 0, CreatedAt: now.Add(time.Second)},
		{ID: "t3", UserID: "user", BillingOrderID: textOrder.ID, Capability: "text", RequestKind: "create", Status: model.ApiCallStatusSucceeded, UsageAvailable: true, InputTokens: 50, OutputTokens: 100, CachedTokens: 0, CacheWriteTokens: 15, CreatedAt: now.Add(2 * time.Second)},
		{ID: "v1", UserID: "user", BillingOrderID: videoOrder.ID, Capability: "video", RequestKind: "poll", Status: model.ApiCallStatusSucceeded, UsageAvailable: true, OutputTokens: 500, CreatedAt: now},
		{ID: "v2", UserID: "user", BillingOrderID: videoOrder.ID, Capability: "video", RequestKind: "poll", Status: model.ApiCallStatusSucceeded, UsageAvailable: true, OutputTokens: 900, CreatedAt: now.Add(time.Second)},
	}
	if err := db.Create(&logs).Error; err != nil {
		t.Fatal(err)
	}

	textUsage, _, err := tokenSettlementUsage(db, textOrder)
	if err != nil {
		t.Fatal(err)
	}
	if textUsage.InputTokens != 300 || textUsage.OutputTokens != 550 || textUsage.CachedTokens != 30 || textUsage.CacheWriteTokens != 20 {
		t.Fatalf("text usage = %+v, want sum (300, 550, 30, 20)", textUsage)
	}

	videoUsage, _, err := tokenSettlementUsage(db, videoOrder)
	if err != nil {
		t.Fatal(err)
	}
	if videoUsage.OutputTokens != 900 {
		t.Fatalf("video usage = %+v, want latest poll output=900", videoUsage)
	}
}
