package database

import (
	"fmt"

	"gorm.io/gorm"
)

func migrateDropRedundantIndexesV157(db *gorm.DB) error {
	names := []string{
		// Strictly subsumed by v154 idx_tasks_pending_media_checkpoint (id, updated_at) with identical WHERE clause.
		"idx_tasks_pending_media_recovery",
		// Strictly subsumed by idx_task_logs_user_task_created (user_id, task_id, created_at ASC).
		"idx_task_logs_user_task",
		// Strictly subsumed by idx_payment_orders_user_status_product_created (user_id, status, product_id, created_at).
		"idx_payment_orders_user_status",
	}
	return dropIndexesSafely(db, names)
}

func migrateDropLinghuaRedundantIndexesV14(db *gorm.DB) error {
	names := []string{
		// Superseded by v10 idx_linghua_community_works_feed_all / idx_linghua_community_works_feed_cat.
		"idx_linghua_community_works_public_feed",
		"idx_linghua_community_works_status_position",
	}
	return dropIndexesSafely(db, names)
}

func dropIndexesSafely(db *gorm.DB, names []string) error {
	prefix := "DROP INDEX IF EXISTS "
	if db.Dialector.Name() == "postgres" {
		prefix = "DROP INDEX CONCURRENTLY IF EXISTS "
	}
	for _, name := range names {
		if err := db.Exec(prefix + name).Error; err != nil {
			return fmt.Errorf("drop redundant index %s: %w", name, err)
		}
	}
	return nil
}
