package database

import (
	"yingce/backend/internal/model"

	"gorm.io/gorm"
)

func migratePaymentOrderCompositeIndexesV153(db *gorm.DB) error {
	var specs []concurrentIndexSpec
	if hasAllColumns(db, &model.PaymentOrder{}, "user_id", "product_kind", "status", "membership_ends_at") {
		specs = append(specs, concurrentIndexSpec{
			entity: &model.PaymentOrder{},
			name:   "idx_payment_orders_user_kind_status_ends",
			body:   "ON payment_orders (user_id, product_kind, status, membership_ends_at)",
		})
	}
	if hasAllColumns(db, &model.PaymentOrder{}, "status", "last_queried_at", "created_at") {
		specs = append(specs, concurrentIndexSpec{
			entity: &model.PaymentOrder{},
			name:   "idx_payment_orders_status_queried",
			body:   "ON payment_orders (status, last_queried_at, created_at)",
		})
	}
	if len(specs) == 0 {
		return nil
	}
	return ensureConcurrentIndexes(db, specs)
}
