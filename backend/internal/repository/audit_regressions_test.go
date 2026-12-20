package repository

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yingce/backend/internal/database"
	"yingce/backend/internal/model"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func openRegressionRepo(t *testing.T, models ...any) *Repository {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "regression.db")+"?_journal_mode=WAL&_busy_timeout=5000"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(models...); err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return New(db)
}

func TestArkGroupOrderRefundUncertainAlreadyRefundedAndSettleConflict(t *testing.T) {
	repo := openRegressionRepo(t, &model.BillingOrder{}, &model.CreditAccount{}, &model.CreditLedgerEntry{})

	refundedAt := time.Now().Add(-time.Minute)
	order := model.BillingOrder{
		ID:                 "ark-order-uncertain",
		UserID:             "user-1",
		TaskID:             "task-1",
		IdempotencyKey:     "idem-uncertain",
		Scene:              model.BillingSceneArkAssetGroup,
		Status:             model.BillingStatusUncertain,
		AmountMicrocredits: 500,
		RefundedAt:         &refundedAt,
	}
	if err := repo.db.Create(&model.CreditAccount{UserID: "user-1", AvailableMicrocredits: 1000, ReservedMicrocredits: 0}).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.db.Create(&order).Error; err != nil {
		t.Fatal(err)
	}

	// Settling an uncertain order must return ErrBillingStateConflict rather than settling over refunded state.
	err := repo.db.Transaction(func(tx *gorm.DB) error {
		return settleArkGroupOrder(tx, order.ID, "late settle")
	})
	if !errors.Is(err, ErrBillingStateConflict) {
		t.Fatalf("settleArkGroupOrder err = %v, want ErrBillingStateConflict", err)
	}

	// Refunding an Uncertain order with non-nil RefundedAt must mark it Refunded without double-crediting.
	if err := repo.db.Transaction(func(tx *gorm.DB) error {
		return refundArkGroupOrder(tx, order.ID, "finalize refund")
	}); err != nil {
		t.Fatalf("refundArkGroupOrder err = %v", err)
	}

	var updated model.BillingOrder
	if err := repo.db.First(&updated, "id = ?", order.ID).Error; err != nil {
		t.Fatal(err)
	}
	if updated.Status != model.BillingStatusRefunded {
		t.Fatalf("updated.Status = %q, want %q", updated.Status, model.BillingStatusRefunded)
	}
	var account model.CreditAccount
	if err := repo.db.First(&account, "user_id = ?", "user-1").Error; err != nil {
		t.Fatal(err)
	}
	if account.AvailableMicrocredits != 1000 {
		t.Fatalf("AvailableMicrocredits = %d, want 1000 (no double refund)", account.AvailableMicrocredits)
	}
}

func TestAutoRefundSkipsRequestedProviderCancellation(t *testing.T) {
	repo := openRegressionRepo(t, &model.Task{}, &model.BillingOrder{}, &model.CreditAccount{}, &model.CreditLedgerEntry{}, &model.ApiCallLog{})

	oldTime := time.Now().Add(-2 * time.Hour)
	for _, value := range []any{
		&model.CreditAccount{UserID: "user-1", ReservedMicrocredits: 1000},
		&model.Task{ID: "task-cancel-req", UserID: "user-1", Status: model.TaskStatusFailed, BillingOrderID: "order-cancel-req", ProviderCancelStatus: model.ProviderCancelStatusRequested},
		&model.BillingOrder{ID: "order-cancel-req", UserID: "user-1", TaskID: "task-cancel-req", IdempotencyKey: "k-cancel-req", Status: model.BillingStatusRunning, AmountMicrocredits: 200, UpdatedAt: oldTime},
		&model.Task{ID: "task-cancel-uncertain", UserID: "user-1", Status: model.TaskStatusCancelled, BillingOrderID: "order-cancel-uncertain", ProviderCancelStatus: model.ProviderCancelStatusUncertain},
		&model.BillingOrder{ID: "order-cancel-uncertain", UserID: "user-1", TaskID: "task-cancel-uncertain", IdempotencyKey: "k-cancel-uncertain", Status: model.BillingStatusReserved, AmountMicrocredits: 200, UpdatedAt: oldTime},
		&model.Task{ID: "task-cancel-billing-uncertain", UserID: "user-1", Status: model.TaskStatusCancelled, BillingOrderID: "order-cancel-billing-uncertain"},
		&model.BillingOrder{ID: "order-cancel-billing-uncertain", UserID: "user-1", TaskID: "task-cancel-billing-uncertain", IdempotencyKey: "k-cancel-billing-uncertain", Status: model.BillingStatusUncertain, AmountMicrocredits: 200, UpdatedAt: oldTime},
		&model.Task{ID: "task-has-result", UserID: "user-1", Status: model.TaskStatusFailed, BillingOrderID: "order-has-result", ResultJSON: `{"url":"https://example.com/a.png"}`},
		&model.BillingOrder{ID: "order-has-result", UserID: "user-1", TaskID: "task-has-result", IdempotencyKey: "k-has-result", Status: model.BillingStatusUncertain, AmountMicrocredits: 200, UpdatedAt: oldTime},
		&model.Task{ID: "task-has-billable-call", UserID: "user-1", Status: model.TaskStatusFailed, BillingOrderID: "order-has-billable-call"},
		&model.BillingOrder{ID: "order-has-billable-call", UserID: "user-1", TaskID: "task-has-billable-call", IdempotencyKey: "k-has-billable-call", Status: model.BillingStatusUncertain, AmountMicrocredits: 200, UpdatedAt: oldTime},
		&model.ApiCallLog{ID: "log-billable-1", UserID: "user-1", TaskID: "task-has-billable-call", BillingOrderID: "order-has-billable-call", Billable: true, Status: model.ApiCallStatusSucceeded},
	} {
		if err := repo.db.Create(value).Error; err != nil {
			t.Fatal(err)
		}
	}

	orders, err := repo.AutoRefundableBillingOrders(10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(orders) != 0 {
		t.Fatalf("AutoRefundableBillingOrders returned %d orders, want 0", len(orders))
	}

	for _, orderID := range []string{
		"order-cancel-req",
		"order-cancel-uncertain",
		"order-cancel-billing-uncertain",
		"order-has-result",
		"order-has-billable-call",
	} {
		refunded, err := repo.AutoRefundBillingOrder(orderID, "auto-refund")
		if err != nil {
			t.Fatalf("AutoRefundBillingOrder(%s) err = %v", orderID, err)
		}
		if refunded {
			t.Fatalf("AutoRefundBillingOrder(%s) refunded unsafe order", orderID)
		}
	}
}

func TestAppendCloudAgentStreamEventPreservesStateAndAdvancesSeq(t *testing.T) {
	repo := openRegressionRepo(t, &model.CloudAgentExecution{}, &model.CloudAgentEventRecord{}, &model.CloudAgentMessageRecord{}, &model.CloudAgentPiSession{}, &model.CloudAgentCanvasMutation{}, &model.AgentStorageUsage{}, &model.SystemSetting{})

	exec := model.CloudAgentExecution{
		ID:                "run-stream-1",
		UserID:            "user-1",
		ActiveTaskID:      "task-stream-1",
		Status:            "running",
		CheckpointVersion: 2,
		Transcript:        []model.CloudAgentMessageRecord{{RunID: "run-stream-1", Kind: "chat", Sequence: 1, UserID: "user-1", MessageJSON: `{"role":"user","content":"keep-intact"}`}},
		StateJSON:         `{"step":2}`,
		EventCount:        3,
		Revision:          1,
	}
	if err := repo.db.Create(&exec).Error; err != nil {
		t.Fatal(err)
	}

	appended, err := repo.AppendCloudAgentStreamEvent("user-1", "task-stream-1", func(runID string, seq int) (string, error) {
		return `{"type":"delta"}`, nil
	})
	if err != nil || !appended {
		t.Fatalf("AppendCloudAgentStreamEvent appended=%v err=%v", appended, err)
	}

	var refreshed model.CloudAgentExecution
	if err := repo.db.Preload("Transcript").First(&refreshed, "id = ?", exec.ID).Error; err != nil {
		t.Fatal(err)
	}
	if refreshed.EventCount != 4 || refreshed.Revision != 2 || len(refreshed.Transcript) != 1 || !strings.Contains(refreshed.Transcript[0].MessageJSON, "keep-intact") || !strings.Contains(refreshed.StateJSON, `"step":2`) {
		t.Fatalf("unexpected refreshed execution: %+v", refreshed)
	}
}

func TestSettleTokenOrderUpdatesPerSecondCostQuantity(t *testing.T) {
	repo := openRegressionRepo(t, &model.BillingOrder{}, &model.CreditAccount{}, &model.CreditLedgerEntry{}, &model.ApiCallLog{}, &model.Task{})

	order := &model.BillingOrder{
		ID:                           "order-tok-cost-sec",
		UserID:                       "user-1",
		TaskID:                       "task-1",
		IdempotencyKey:               "idem-tok-1",
		Capability:                   "audio",
		BillingMode:                  "token",
		Quantity:                     100,
		ReservedAmountMicrocredits:   500,
		AmountMicrocredits:           500,
		UnitPriceMicrocredits:        1,
		MultiplierBasisPoints:        10000,
		InputTokens:                  100,
		OutputTokens:                 50,
		InputTokenPriceMicrocredits:  1_000_000,
		OutputTokenPriceMicrocredits: 2_000_000,
		UsageAvailable:               true,
		Status:                       model.BillingStatusRunning,
	}
	order.CostBillingMode = "per_second"
	order.CostQuantity = 1
	logRow := &model.ApiCallLog{
		ID:             "log-tok-cost-sec",
		UserID:         "user-1",
		BillingOrderID: order.ID,
		TaskID:         "task-1",
		Status:         model.ApiCallStatusSucceeded,
		UsageAvailable: true,
		InputTokens:    100,
		OutputTokens:   50,
	}
	account := &model.CreditAccount{
		UserID:               "user-1",
		ReservedMicrocredits: 500,
	}
	for _, value := range []any{account, order, logRow} {
		if err := repo.db.Create(value).Error; err != nil {
			t.Fatal(err)
		}
	}

	durationMs := int64(2350) // ceil(2.35s) = 3
	if err := repo.SettleBillingOrderWithAudioDuration(order.ID, "req-1", durationMs); err != nil {
		t.Fatalf("SettleBillingOrderWithAudioDuration err = %v", err)
	}
	var settled model.BillingOrder
	if err := repo.db.First(&settled, "id = ?", order.ID).Error; err != nil {
		t.Fatal(err)
	}
	if settled.Status != model.BillingStatusSettled || settled.CostQuantity != 3 {
		t.Fatalf("settled status=%s cost_quantity=%d, want settled and 3", settled.Status, settled.CostQuantity)
	}
}

func TestRecoverableFailedDramaJobsFiltersWindowAndCheckpoint(t *testing.T) {
	repo := openRegressionRepo(t, &model.DramaJob{}, &model.Task{})
	now := time.Now()
	stale := now.Add(-48 * time.Hour)

	for _, value := range []any{
		&model.Task{ID: "t-rec", UserID: "u1", Status: model.TaskStatusFailed, MediaRecoveryJSON: `{"encrypted":"yes"}`},
		&model.Task{ID: "t-empty", UserID: "u1", Status: model.TaskStatusFailed, MediaRecoveryJSON: ""},
		&model.Task{ID: "t-old", UserID: "u1", Status: model.TaskStatusFailed, MediaRecoveryJSON: `{"encrypted":"yes"}`},
		&model.DramaJob{ID: "j-rec", ProjectID: "p1", EpisodeID: "e1", Kind: model.DramaJobCastImage, Status: model.DramaJobFailed, TaskID: "t-rec", UpdatedAt: now},
		&model.DramaJob{ID: "j-empty", ProjectID: "p1", EpisodeID: "e1", Kind: model.DramaJobCastImage, Status: model.DramaJobFailed, TaskID: "t-empty", UpdatedAt: now},
		&model.DramaJob{ID: "j-old", ProjectID: "p1", EpisodeID: "e1", Kind: model.DramaJobCastImage, Status: model.DramaJobFailed, TaskID: "t-old", UpdatedAt: stale},
	} {
		if err := repo.db.Create(value).Error; err != nil {
			t.Fatal(err)
		}
	}

	jobs, err := repo.RecoverableFailedDramaJobs("p1", now.Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("RecoverableFailedDramaJobs err = %v", err)
	}
	if len(jobs) != 1 || jobs[0].ID != "j-rec" {
		t.Fatalf("got recoverable jobs = %+v, want only j-rec", jobs)
	}
}

func TestResourceReferenceSnapshotExcludingAssetsSQLFilteringAndTeamAssetId(t *testing.T) {
	db, err := database.Open(database.Config{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "refs.db")})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := database.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	repo := New(db)

	userKey := model.TeamContentKey("team-1")
	for _, value := range []any{
		&model.CanvasProject{ID: "cv-match", UserID: userKey, Title: "MatchCanvas", PayloadJSON: `{"nodes":[{"resourceId":"res-target"}]}`},
		&model.CanvasProject{ID: "cv-other", UserID: userKey, Title: "OtherCanvas", PayloadJSON: `{"nodes":[{"resourceId":"res-unrelated"}]}`},
		&model.Task{ID: "task-asset-ref", UserID: userKey, Prompt: "TeamTask", Status: model.TaskStatusRunning, InputJSON: `{"assetId":"asset-del"}`},
		&model.Task{ID: "task-other-asset-ref", UserID: userKey, Prompt: "OtherTeamTask", Status: model.TaskStatusRunning, InputJSON: `{"assetId":"asset-other"}`},
		&model.Task{ID: "task-unrelated", UserID: userKey, Prompt: "NoiseTask", Status: model.TaskStatusRunning, InputJSON: `{"prompt":"hello"}`},
	} {
		if err := db.Create(value).Error; err != nil {
			t.Fatal(err)
		}
	}

	snapshot, err := repo.ResourceReferenceSnapshotExcludingAssets(userKey, []string{"asset-del"}, []string{"res-target"})
	if err != nil {
		t.Fatalf("ResourceReferenceSnapshotExcludingAssets err = %v", err)
	}

	docIDs := map[string]bool{}
	for _, doc := range snapshot.Documents {
		docIDs[doc.ID] = true
	}
	if !docIDs["cv-match"] || !docIDs["task-asset-ref"] {
		t.Fatalf("expected cv-match and task-asset-ref in snapshot.Documents, got %+v", docIDs)
	}
	if docIDs["cv-other"] || docIDs["task-other-asset-ref"] || docIDs["task-unrelated"] {
		t.Fatalf("unrelated documents should be filtered out in SQL, got %+v", docIDs)
	}
}

func TestV137PartialIndexesUsedByHotQueries(t *testing.T) {
	db, err := database.Open(database.Config{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "plans.db")})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := database.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}

	assertUsesIndex := func(name, explainSQL string, args ...any) {
		t.Helper()
		rows, err := db.Raw("EXPLAIN QUERY PLAN "+explainSQL, args...).Rows()
		if err != nil {
			t.Fatalf("EXPLAIN QUERY PLAN %s err = %v", name, err)
		}
		defer rows.Close()
		var details []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatal(err)
			}
			details = append(details, detail)
		}
		joined := strings.Join(details, " | ")
		if !strings.Contains(joined, name) {
			t.Fatalf("query plan did not use %s: %s", name, joined)
		}
	}

	assertUsesIndex(
		"idx_cloud_agent_executions_active_task",
		`SELECT id FROM cloud_agent_executions WHERE user_id = ? AND active_task_id = ? AND active_task_id <> '' AND status IN ('running', 'queued') LIMIT 1`,
		"user-1", "task-1",
	)
	// SQLite's planner decomposes top-level OR into MULTI-INDEX OR by default, whereas
	// PostgreSQL matches the OR partial index directly; INDEXED BY proves SQLite verifies
	// the query predicate implies idx_cloud_agent_executions_active_scan.
	assertUsesIndex(
		"idx_cloud_agent_executions_active_scan",
		`SELECT id FROM cloud_agent_executions INDEXED BY idx_cloud_agent_executions_active_scan WHERE (status IN ('running', 'queued', 'waiting_user') OR cleanup_pending = true) AND id > ? ORDER BY id LIMIT 50`,
		"",
	)
	// v157 dropped redundant idx_tasks_pending_media_recovery because v154's
	// idx_tasks_pending_media_checkpoint (id, updated_at) strictly subsumes it with the same predicate.
	if db.Migrator().HasIndex(&model.Task{}, "idx_tasks_pending_media_recovery") {
		t.Fatal("expected redundant idx_tasks_pending_media_recovery to be dropped by v157")
	}
	assertUsesIndex(
		"idx_tasks_pending_media_checkpoint",
		`SELECT id FROM tasks INDEXED BY idx_tasks_pending_media_checkpoint WHERE status IN ('queued', 'running', 'failed') AND media_recovery_json IS NOT NULL AND media_recovery_json <> '' AND updated_at >= ? ORDER BY id ASC LIMIT 500`,
		time.Now().Add(-time.Hour),
	)
}
