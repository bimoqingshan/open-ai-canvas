package database

import (
	"gorm.io/gorm"

	"yingce/backend/internal/emailidentity"
	"yingce/backend/internal/model"
)

func migrateCanonicalEmailAndCleanupAssetIndexV155(tx *gorm.DB) error {
	baseTx := tx.Session(&gorm.Session{NewDB: true})
	if err := baseTx.AutoMigrate(&model.User{}); err != nil {
		return err
	}
	if baseTx.Migrator().HasTable(&model.User{}) {
		const batchSize = 500
		lastID := ""
		for {
			var users []struct {
				ID             string
				Email          string
				CanonicalEmail string
			}
			err := baseTx.Table("users").
				Select("id, email, canonical_email").
				Where("id > ? AND email <> '' AND (canonical_email IS NULL OR canonical_email = '')", lastID).
				Order("id ASC").
				Limit(batchSize).
				Scan(&users).Error
			if err != nil {
				return err
			}
			if len(users) == 0 {
				break
			}
			for _, u := range users {
				canonical := emailidentity.Canonical(u.Email)
				if canonical == "" || canonical == u.CanonicalEmail {
					continue
				}
				if err := baseTx.Table("users").Where("id = ?", u.ID).Update("canonical_email", canonical).Error; err != nil {
					return err
				}
			}
			lastID = users[len(users)-1].ID
			if len(users) < batchSize {
				break
			}
		}
		if err := baseTx.Exec("CREATE INDEX IF NOT EXISTS idx_users_canonical_email_nonempty ON users (canonical_email) WHERE canonical_email <> ''").Error; err != nil {
			return err
		}
	}
	return baseTx.Exec("DROP INDEX IF EXISTS idx_assets_expired_page").Error
}
