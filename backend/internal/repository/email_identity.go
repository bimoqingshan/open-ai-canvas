package repository

import (
	"errors"

	"yingce/backend/internal/emailidentity"
	"yingce/backend/internal/kernel"
	"yingce/backend/internal/model"

	"gorm.io/gorm"
)

var ErrBootstrapAdminExists = errors.New("bootstrap admin already exists")

// CheckEmailAvailable compares canonical mailbox equivalence using the indexed canonical_email column.
func (r *Repository) CheckEmailAvailable(email, ownID string) error {
	if email == "" {
		return nil
	}
	canonicalEmail := emailidentity.Canonical(email)
	var count int64
	if err := r.db.Model(&model.User{}).Where("id <> ? AND canonical_email = ?", ownID, canonicalEmail).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return kernel.BadAuthRequest("邮箱已被注册")
	}
	return nil
}

// LockRegistrationEmail serializes checks for the canonical email across instances.
func (r *Repository) LockRegistrationEmail(email string) error {
	return lockRegistrationEmail(r.db, email)
}

// All public registration paths lock before checking and writing, including
// registrations using different verification codes on different instances.
func lockRegistrationEmail(tx *gorm.DB, email string) error {
	if tx.Dialector.Name() == "postgres" {
		return tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?)::bigint)", "registration-email:"+emailidentity.Canonical(email)).Error
	}
	if tx.Dialector.Name() == "sqlite" {
		return tx.Exec("UPDATE users SET updated_at = updated_at WHERE 1 = 0").Error
	}
	return gorm.ErrInvalidData
}

func lockAdminBootstrap(tx *gorm.DB, user *model.User) error {
	if user == nil || user.Role != model.UserRoleAdmin {
		return nil
	}
	if tx.Dialector.Name() == "postgres" {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?)::bigint)", "bootstrap-first-admin").Error; err != nil {
			return err
		}
	} else if tx.Dialector.Name() == "sqlite" {
		if err := tx.Exec("UPDATE users SET updated_at = updated_at WHERE 1 = 0").Error; err != nil {
			return err
		}
	}
	var count int64
	if err := tx.Model(&model.User{}).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return ErrBootstrapAdminExists
	}
	return nil
}

func (r *Repository) CreateRegisteredUser(user *model.User) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := lockAdminBootstrap(tx, user); err != nil {
			return err
		}
		if err := lockRegistrationEmail(tx, user.Email); err != nil {
			return err
		}
		if err := New(tx).CheckEmailAvailable(user.Email, ""); err != nil {
			return err
		}
		return tx.Create(user).Error
	})
}
