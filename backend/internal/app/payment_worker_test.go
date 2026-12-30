package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/payment"
	"yingce/backend/internal/repository"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func openPaymentWorkerTestDB(t *testing.T) (*gorm.DB, *Service) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.PaymentOrder{}, &model.PaymentProviderConfig{}, &model.TopupProduct{}); err != nil {
		t.Fatal(err)
	}
	return db, &Service{repo: repository.New(db), dataDir: t.TempDir()}
}

func capturePaymentWorkerLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	return &logs
}

func TestPaymentRetryLimitTracksBothQueuesOnce(t *testing.T) {
	db, svc := openPaymentWorkerTestDB(t)
	if err := db.AutoMigrate(&model.PaymentNotification{}); err != nil {
		t.Fatal(err)
	}
	due := time.Now().Add(-time.Minute)
	items := []model.PaymentNotification{
		{ID: "callback", ProviderID: "provider", ProviderEventID: "a", PaymentOrderID: "order-a", NextAttemptAt: due, Status: model.PaymentNotificationFailed, Attempts: 19, NormalizedJSON: "{invalid"},
		{ID: "commission", ProviderEventID: "referral:order-b", PaymentOrderID: "order-b", NextAttemptAt: due, Status: model.PaymentNotificationReferralRetry, Attempts: 19},
		{ID: "earlier", ProviderID: "provider", ProviderEventID: "c", PaymentOrderID: "order-c", NextAttemptAt: due, Status: model.PaymentNotificationFailed, Attempts: 18, NormalizedJSON: "{invalid"},
	}
	if err := db.Create(&items).Error; err != nil {
		t.Fatal(err)
	}
	logs := capturePaymentWorkerLogs(t)
	svc.drainPaymentNotifications(context.Background())
	// 另一处理者持有最后一次处理前的快照，失败晚到也不能重新触发告警。
	svc.schedulePaymentRetry(&items[0], errors.New("stale failure"))
	output := logs.String()
	if strings.Count(output, "payment notification retry limit reached") != 2 ||
		!strings.Contains(output, "queue=notification notification_id=callback provider=provider order_id=order-a attempts=20") ||
		!strings.Contains(output, "queue=referral notification_id=commission provider= order_id=order-b attempts=20") ||
		strings.Contains(output, "order-c") {
		t.Fatalf("wrong retry alerts: %s", output)
	}
	for _, item := range items {
		var saved model.PaymentNotification
		if err := db.First(&saved, "id = ?", item.ID).Error; err != nil {
			t.Fatal(err)
		}
		if saved.Attempts != item.Attempts+1 || saved.Status != item.Status || saved.LastError == "" {
			t.Fatalf("unexpected retry state: %+v", saved)
		}
	}
	if err := db.Model(&model.PaymentNotification{}).Where("attempts = ?", 20).Update("next_attempt_at", due).Error; err != nil {
		t.Fatal(err)
	}
	if pending, err := svc.repo.PendingPaymentNotifications(32); err != nil || len(pending) != 0 {
		t.Fatalf("exhausted callback returned: %+v, %v", pending, err)
	}
	if pending, err := svc.repo.PendingReferralCommissionRetries(32); err != nil || len(pending) != 0 {
		t.Fatalf("exhausted commission returned: %+v, %v", pending, err)
	}
}

func TestPaymentRetryWriteFailureDoesNotReportExhaustion(t *testing.T) {
	db, svc := openPaymentWorkerTestDB(t)
	if err := db.AutoMigrate(&model.PaymentNotification{}); err != nil {
		t.Fatal(err)
	}
	item := model.PaymentNotification{ID: "failed-write", ProviderID: "provider", PaymentOrderID: "order", Attempts: 19, Status: model.PaymentNotificationFailed}
	if err := db.Create(&item).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE TRIGGER fail_retry BEFORE UPDATE ON payment_notifications BEGIN SELECT RAISE(ABORT, 'private write detail'); END").Error; err != nil {
		t.Fatal(err)
	}
	logs := capturePaymentWorkerLogs(t)
	svc.schedulePaymentRetry(&item, errors.New("private callback detail"))
	output := logs.String()
	if !strings.Contains(output, "payment retry scheduling failed: notification_id=failed-write") || strings.Contains(output, "retry limit reached") || strings.Contains(output, "private") {
		t.Fatalf("unexpected failure log: %s", output)
	}
	if pending, err := svc.repo.PendingPaymentNotifications(32); err != nil || len(pending) != 1 || pending[0].Attempts != 19 {
		t.Fatalf("failed retry write changed attempts: %+v, %v", pending, err)
	}
}

func TestPaymentOrderRestoreFailureLogsOrderAndKeepsClosing(t *testing.T) {
	db, svc := openPaymentWorkerTestDB(t)
	order := model.PaymentOrder{ID: "expired", UserID: "user", ProviderID: "missing", Status: model.PaymentOrderPending, ExpiresAt: time.Now().Add(-time.Minute)}
	if err := db.Create(&order).Error; err != nil {
		t.Fatal(err)
	}
	// 允许领取订单，随后阻止本地关单和恢复写入。
	if err := db.Exec("CREATE TRIGGER fail_close BEFORE UPDATE ON payment_orders WHEN OLD.status = 'closing' BEGIN SELECT RAISE(ABORT, 'private order detail'); END").Error; err != nil {
		t.Fatal(err)
	}
	logs := capturePaymentWorkerLogs(t)
	svc.reconcileExpiredPaymentOrders(context.Background())
	output := logs.String()
	if !strings.Contains(output, "payment order restore closing failed: order_id=expired provider=missing") || !strings.Contains(output, "error_type=") || strings.Contains(output, "private order detail") {
		t.Fatalf("unexpected restore log: %s", output)
	}
	if saved, err := svc.repo.PaymentOrder(order.ID); err != nil || saved.Status != model.PaymentOrderClosing {
		t.Fatalf("order after failed restore: %+v, %v", saved, err)
	}
}

func TestClosePaymentOrderLocallyClosesExpiredOrderWhenProviderMissing(t *testing.T) {
	db, svc := openPaymentWorkerTestDB(t)
	now := time.Now()
	product := model.TopupProduct{ID: "prod-1", Name: "体验包", StockRemaining: 4}
	if err := db.Create(&product).Error; err != nil {
		t.Fatal(err)
	}

	// Case 1: missing provider adapter (registry empty) and expired order with stock_reserved = true.
	orderMissingAdapter := model.PaymentOrder{
		ID: "ord-missing-adapter", UserID: "u1", MerchantOrderNo: "m1",
		ProductID: product.ID, StockReserved: true,
		ProviderID: "epay", PluginID: "official-payment-epay",
		ProviderConfigID: "cfg-missing", ProviderConfigVersion: 1,
		Status: model.PaymentOrderPending, ExpiresAt: now.Add(-time.Minute),
	}
	if err := db.Create(&orderMissingAdapter).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.closePaymentOrder(context.Background(), &orderMissingAdapter); err != nil {
		t.Fatalf("closePaymentOrder() error = %v", err)
	}
	saved, err := svc.repo.PaymentOrder(orderMissingAdapter.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != model.PaymentOrderClosed || saved.ProviderStatus != "PROVIDER_UNAVAILABLE" || saved.StockReserved {
		t.Fatalf("unexpected closed order: %+v", saved)
	}
	var updatedProduct model.TopupProduct
	if err := db.First(&updatedProduct, "id = ?", product.ID).Error; err != nil {
		t.Fatal(err)
	}
	if updatedProduct.StockRemaining != 5 {
		t.Fatalf("expected stock restored to 5, got %d", updatedProduct.StockRemaining)
	}
}

func TestClosePaymentOrderDoesNotCloseUnexpiredOrderWhenProviderMissing(t *testing.T) {
	db, svc := openPaymentWorkerTestDB(t)
	order := model.PaymentOrder{
		ID: "ord-unexpired", UserID: "u1", MerchantOrderNo: "m2",
		ProviderID: "epay", PluginID: "official-payment-epay",
		ProviderConfigID: "cfg-missing", ProviderConfigVersion: 1,
		Status: model.PaymentOrderPending, ExpiresAt: time.Now().Add(10 * time.Minute),
	}
	if err := db.Create(&order).Error; err != nil {
		t.Fatal(err)
	}
	err := svc.closePaymentOrder(context.Background(), &order)
	if !errors.Is(err, errPaymentProviderUnavailable) {
		t.Fatalf("expected errPaymentProviderUnavailable, got %v", err)
	}
	saved, lookupErr := svc.repo.PaymentOrder(order.ID)
	if lookupErr != nil || saved.Status != model.PaymentOrderPending {
		t.Fatalf("expected unexpired order to remain pending, got %+v err=%v", saved, lookupErr)
	}
}

func TestQueryPaymentOrderRecordsLastQueriedAtWhenRuntimeMissing(t *testing.T) {
	db, svc := openPaymentWorkerTestDB(t)
	order := model.PaymentOrder{
		ID: "ord-query-missing", UserID: "u1", MerchantOrderNo: "m3",
		ProviderID: "epay", PluginID: "official-payment-epay",
		ProviderConfigID: "cfg-missing", ProviderConfigVersion: 1,
		Status: model.PaymentOrderPending, ExpiresAt: time.Now().Add(10 * time.Minute),
	}
	if err := db.Create(&order).Error; err != nil {
		t.Fatal(err)
	}
	err := svc.queryPaymentOrder(context.Background(), &order)
	if !errors.Is(err, errPaymentProviderUnavailable) {
		t.Fatalf("expected errPaymentProviderUnavailable, got %v", err)
	}
	saved, lookupErr := svc.repo.PaymentOrder(order.ID)
	if lookupErr != nil {
		t.Fatal(lookupErr)
	}
	if saved.LastQueriedAt == nil {
		t.Fatal("expected LastQueriedAt to be recorded when payment runtime is missing")
	}
	if saved.ProviderStatus != "PROVIDER_UNAVAILABLE" {
		t.Fatalf("ProviderStatus = %q, want PROVIDER_UNAVAILABLE", saved.ProviderStatus)
	}
	due, err := svc.repo.PaymentOrdersNeedingQuery(time.Now().Add(-30*time.Second), 32)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 0 {
		t.Fatalf("expected order not to be immediately re-selected, got %d", len(due))
	}
}

func TestPaymentNotificationRetriesReferralCommission(t *testing.T) {
	db, svc := openPaymentWorkerTestDB(t)
	if err := db.AutoMigrate(&model.PaymentNotification{}, &model.User{}, &model.SystemSetting{}, &model.ReferralBinding{},
		&model.ReferralCommission{}, &model.CreditAccount{}, &model.CreditLedgerEntry{}); err != nil {
		t.Fatal(err)
	}
	saveReferralTestSetting(t, db, ReferralSetting{Enabled: true, Mode: ReferralModeAll, CommissionRateBasisPoints: 1_000})
	order := model.PaymentOrder{
		ID: "order", UserID: "buyer", MerchantOrderNo: "merchant", ProviderID: "provider",
		ProductKind: model.TopupProductKindCredits, Status: model.PaymentOrderPending,
		AmountFen: 1000, Currency: "CNY", ChargeAmountFen: 1000, ChargeCurrency: "CNY", CreditsMicrocredits: 100 * CreditScale,
	}
	for _, row := range []any{
		&model.User{ID: "inviter", Username: "inviter", Role: model.UserRoleUser, Status: model.UserStatusActive},
		&model.ReferralBinding{InviterUserID: "inviter", InviteeUserID: order.UserID, Code: "INV"},
		&order,
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	result := payment.Result{Paid: true, MerchantOrderNo: order.MerchantOrderNo, ProviderTradeNo: "trade", ProviderStatus: "paid", AmountFen: 1000, Currency: "CNY"}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	inbox := model.PaymentNotification{
		ID: "notification", ProviderID: order.ProviderID, ProviderEventID: "event", PaymentOrderID: order.ID,
		MerchantOrderNo: order.MerchantOrderNo, NormalizedJSON: string(encoded), Status: model.PaymentNotificationPending, NextAttemptAt: time.Now(),
	}
	if created, err := svc.repo.SavePaymentInboxItem(&inbox); err != nil || !created {
		t.Fatalf("save notification: created=%v err=%v", created, err)
	}

	// 让返佣流水写入失败，验证已提交的充值保留、返佣记录回滚且原通知仍能重试。
	if err := db.Exec("CREATE TRIGGER fail_commission BEFORE INSERT ON credit_ledger_entries WHEN NEW.type = 'referral_commission' BEGIN SELECT RAISE(ABORT, 'commission unavailable'); END").Error; err != nil {
		t.Fatal(err)
	}
	svc.drainPaymentNotifications(context.Background())
	var saved model.PaymentNotification
	if err := db.First(&saved, "id = ?", inbox.ID).Error; err != nil {
		t.Fatal(err)
	}
	if saved.Status != model.PaymentNotificationFailed || saved.Attempts != 1 || saved.ProcessedAt != nil || saved.LastError == "" || !saved.NextAttemptAt.After(inbox.NextAttemptAt) {
		t.Fatalf("first attempt: status=%s attempts=%d processed=%v next=%v", saved.Status, saved.Attempts, saved.ProcessedAt, saved.NextAttemptAt)
	}
	assertModelCount(t, db, &model.ReferralCommission{}, "payment_order_id = ?", 0, order.ID)
	assertModelCount(t, db, &model.CreditLedgerEntry{}, "payment_order_id = ?", 1, order.ID)
	buyer, err := svc.repo.CreditAccount(order.UserID)
	if err != nil || buyer.TopupAvailableMicrocredits != order.CreditsMicrocredits || buyer.AvailableMicrocredits != order.CreditsMicrocredits {
		t.Fatalf("buyer after commission failure: %+v err=%v", buyer, err)
	}
	if err := db.Exec("DROP TRIGGER fail_commission").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&saved).Update("next_attempt_at", time.Now().Add(-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	svc.drainPaymentNotifications(context.Background())
	if err := db.First(&saved, "id = ?", inbox.ID).Error; err != nil {
		t.Fatal(err)
	}
	if saved.Status != model.PaymentNotificationProcessed || saved.ProcessedAt == nil || saved.LastError != "" {
		t.Fatalf("retry: status=%s processed=%v", saved.Status, saved.ProcessedAt)
	}
	if err := svc.processPaymentNotification(&inbox); err != nil {
		t.Fatal(err)
	}
	assertModelCount(t, db, &model.ReferralCommission{}, "payment_order_id = ?", 1, order.ID)
	assertModelCount(t, db, &model.CreditLedgerEntry{}, "payment_order_id = ? AND type = ?", 1, order.ID, model.CreditLedgerPaymentTopup)
	assertModelCount(t, db, &model.CreditLedgerEntry{}, "payment_order_id = ? AND type = ?", 1, order.ID, model.CreditLedgerReferral)
	inviter, err := svc.repo.CreditAccount("inviter")
	if err != nil || inviter.GiftAvailableMicrocredits != 10*CreditScale || inviter.AvailableMicrocredits != 10*CreditScale {
		t.Fatalf("commission account: %+v err=%v", inviter, err)
	}
	buyer, err = svc.repo.CreditAccount(order.UserID)
	if err != nil || buyer.TopupAvailableMicrocredits != order.CreditsMicrocredits || buyer.AvailableMicrocredits != order.CreditsMicrocredits {
		t.Fatalf("buyer after replay: %+v err=%v", buyer, err)
	}
}
