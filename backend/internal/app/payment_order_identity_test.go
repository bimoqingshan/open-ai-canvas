package app

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"yingce/backend/internal/database"
	"yingce/backend/internal/model"
	"yingce/backend/internal/payment"
	"yingce/backend/internal/repository"
)

func TestPaymentOrderIdentityOnlyInAdminList(t *testing.T) {
	base := PaymentOrderView{ID: "order", UserID: "user", MerchantOrderNo: "merchant"}
	ordinary, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ordinary), `"user":`) || strings.Contains(string(ordinary), `"email":`) {
		t.Fatalf("ordinary response includes identity: %s", ordinary)
	}
	admin, err := json.Marshal(AdminPaymentOrderView{PaymentOrderView: base, User: &AdminPaymentOrderUser{ID: "user", Username: "alice", DisplayName: "小林", Email: "alice@example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		ID   string                 `json:"id"`
		User *AdminPaymentOrderUser `json:"user"`
	}
	if err := json.Unmarshal(admin, &result); err != nil {
		t.Fatal(err)
	}
	if result.ID != "order" || result.User == nil || result.User.Email != "alice@example.com" {
		t.Fatalf("invalid admin response: %s", admin)
	}
	missing, err := json.Marshal(AdminPaymentOrderView{PaymentOrderView: base})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(missing), `"user":null`) || !strings.Contains(string(missing), `"userId":"user"`) {
		t.Fatalf("missing user loses original identity: %s", missing)
	}
}

func TestProcessPaymentNotificationHandlesClosedUnpaidNotification(t *testing.T) {
	db := newSQLiteTestDB(t)
	if err := database.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	svc := New(repository.New(db), t.TempDir())
	t.Cleanup(func() { _ = svc.Close() })

	order := model.PaymentOrder{
		ID: "pay-ord-closed", UserID: "u-pay", IdempotencyKey: "idem-closed",
		MerchantOrderNo: "M-CLOSED-1", ProductID: "p1", ProviderID: "zhifufm",
		AmountFen: 1000, ChargeAmountFen: 1000, Currency: "CNY", ChargeCurrency: "CNY",
		Status: model.PaymentOrderPending, ExpiresAt: time.Now().Add(time.Hour),
	}
	if err := db.Create(&order).Error; err != nil {
		t.Fatal(err)
	}
	normalized, _ := json.Marshal(payment.Result{
		MerchantOrderNo: order.MerchantOrderNo,
		ProviderStatus:  "2",
		AmountFen:       1000,
		Currency:        "CNY",
		Paid:            false,
		Closed:          true,
	})
	inbox := &model.PaymentNotification{
		ID: "notif-closed-1", ProviderID: "zhifufm", ProviderEventID: "M-CLOSED-1:2:10.00",
		MerchantOrderNo: order.MerchantOrderNo, PaymentOrderID: order.ID,
		NormalizedJSON: string(normalized), Status: model.PaymentNotificationPending,
		NextAttemptAt: time.Now(),
	}
	if err := db.Create(inbox).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.processPaymentNotification(inbox); err != nil {
		t.Fatalf("processPaymentNotification(closed) error = %v", err)
	}
	updatedOrder, err := svc.repo.PaymentOrder(order.ID)
	if err != nil || updatedOrder.Status != model.PaymentOrderClosed {
		t.Fatalf("order status = %v, err=%v, want closed", updatedOrder, err)
	}
	var updatedNotif model.PaymentNotification
	if err := db.First(&updatedNotif, "id = ?", inbox.ID).Error; err != nil {
		t.Fatal(err)
	}
	if updatedNotif.Status != model.PaymentNotificationProcessed {
		t.Fatalf("notification status = %q, want processed", updatedNotif.Status)
	}
}

func TestProcessPaymentNotificationCompletesNonTerminalWithoutRetry(t *testing.T) {
	db := newSQLiteTestDB(t)
	if err := database.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	svc := New(repository.New(db), t.TempDir())
	t.Cleanup(func() { _ = svc.Close() })

	order := model.PaymentOrder{
		ID: "pay-ord-wait", UserID: "u-pay", IdempotencyKey: "idem-wait",
		MerchantOrderNo: "M-WAIT-1", ProductID: "p1", ProviderID: "zhifufm",
		AmountFen: 1000, ChargeAmountFen: 1000, Currency: "CNY", ChargeCurrency: "CNY",
		Status: model.PaymentOrderPending, ExpiresAt: time.Now().Add(time.Hour),
	}
	if err := db.Create(&order).Error; err != nil {
		t.Fatal(err)
	}
	normalized, _ := json.Marshal(payment.Result{
		MerchantOrderNo: order.MerchantOrderNo,
		ProviderStatus:  "WAIT_BUYER_PAY",
		AmountFen:       1000,
		Currency:        "CNY",
		Paid:            false,
		Closed:          false,
	})
	inbox := &model.PaymentNotification{
		ID: "notif-wait-1", ProviderID: "zhifufm", ProviderEventID: "M-WAIT-1:wait",
		MerchantOrderNo: order.MerchantOrderNo, PaymentOrderID: order.ID,
		NormalizedJSON: string(normalized), Status: model.PaymentNotificationPending,
		NextAttemptAt: time.Now(),
	}
	if err := db.Create(inbox).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.processPaymentNotification(inbox); err != nil {
		t.Fatalf("non-terminal notification should complete without error, got %v", err)
	}
	var updatedNotif model.PaymentNotification
	if err := db.First(&updatedNotif, "id = ?", inbox.ID).Error; err != nil {
		t.Fatal(err)
	}
	if updatedNotif.Status != model.PaymentNotificationProcessed || updatedNotif.Attempts != 0 {
		t.Fatalf("notification = %+v, want processed with 0 attempts", updatedNotif)
	}
	updatedOrder, err := svc.repo.PaymentOrder(order.ID)
	if err != nil || updatedOrder.Status != model.PaymentOrderPending {
		t.Fatalf("order status = %v, err=%v, want pending", updatedOrder, err)
	}
}
