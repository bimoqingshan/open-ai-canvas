package app

import (
	"testing"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestResolveBillingOrderAtomicAndRejectsDuplicate(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.CreditAccount{}, &model.CreditLedgerEntry{}, &model.BillingOrder{}, &model.AdminAuditEvent{}); err != nil {
		t.Fatal(err)
	}
	repo := repository.New(db)
	svc := &Service{repo: repo}
	actor := &model.User{ID: "admin-1", Username: "admin-1", Role: model.UserRoleAdmin, Status: model.UserStatusActive}
	user := &model.User{ID: "user-1", Username: "user-1", Role: model.UserRoleUser, Status: model.UserStatusActive}
	if err := db.Create(actor).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(user).Error; err != nil {
		t.Fatal(err)
	}
	account := &model.CreditAccount{
		ID:                    "acct-1",
		Kind:                  model.CreditAccountPersonal,
		UserID:                user.ID,
		AvailableMicrocredits: 1000,
		ReservedMicrocredits:  500,
	}
	if err := db.Create(account).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	order := &model.BillingOrder{
		ID:                         "order-1",
		UserID:                     user.ID,
		BillingAccountID:           account.ID,
		Status:                     model.BillingStatusUncertain,
		ReservedAmountMicrocredits: 500,
		CreatedAt:                  now,
		UpdatedAt:                  now,
	}
	if err := db.Create(order).Error; err != nil {
		t.Fatal(err)
	}

	resolved, err := svc.resolveBillingOrder(actor, order.ID, "refund", "manual review refund")
	if err != nil {
		t.Fatalf("first resolveBillingOrder failed: %v", err)
	}
	if resolved.Status != model.BillingStatusRefunded || resolved.ResolvedBy != actor.ID {
		t.Fatalf("unexpected resolved order: status=%s resolvedBy=%s", resolved.Status, resolved.ResolvedBy)
	}
	var auditCount int64
	if err := db.Model(&model.AdminAuditEvent{}).Count(&auditCount).Error; err != nil {
		t.Fatal(err)
	}
	if auditCount != 1 {
		t.Fatalf("audit count = %d, want 1", auditCount)
	}

	// Second concurrent/duplicate resolve must fail with conflict and not create duplicate audit.
	if _, err := svc.resolveBillingOrder(actor, order.ID, "refund", "duplicate"); err == nil {
		t.Fatal("expected conflict error on duplicate resolveBillingOrder")
	}
	if err := db.Model(&model.AdminAuditEvent{}).Count(&auditCount).Error; err != nil {
		t.Fatal(err)
	}
	if auditCount != 1 {
		t.Fatalf("audit count after duplicate = %d, want 1", auditCount)
	}
}
