package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"yingce/backend/internal/model"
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
