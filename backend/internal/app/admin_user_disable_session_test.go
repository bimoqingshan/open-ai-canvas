package app

import (
	"path/filepath"
	"testing"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestUpdateUserDisableRevokesSessions(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.AuthSession{}, &model.AdminAuditEvent{}); err != nil {
		t.Fatal(err)
	}
	svc := &Service{repo: repository.New(db)}
	actor := &model.User{ID: "admin", Username: "admin", Role: model.UserRoleAdmin, Status: model.UserStatusActive}
	user := model.User{ID: "member", Username: "member", Role: model.UserRoleUser, Status: model.UserStatusActive}
	other := model.User{ID: "other", Username: "other", Role: model.UserRoleUser, Status: model.UserStatusActive}
	for _, u := range []*model.User{actor, &user, &other} {
		if err := db.Create(u).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, session := range []model.AuthSession{
		{ID: "one", UserID: user.ID, TokenHash: hashToken("token-one"), ExpiresAt: time.Now().Add(time.Hour)},
		{ID: "two", UserID: user.ID, TokenHash: hashToken("token-two"), ExpiresAt: time.Now().Add(time.Hour)},
		{ID: "other", UserID: other.ID, TokenHash: hashToken("token-other"), ExpiresAt: time.Now().Add(time.Hour)},
	} {
		if err := db.Create(&session).Error; err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.UpdateUser(actor, user.ID, UpdateUserRequest{DisplayName: "Creator"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CurrentUser("one.token-one"); err != nil {
		t.Fatalf("profile edit revoked session: %v", err)
	}
	if _, err := svc.UpdateUser(actor, user.ID, UpdateUserRequest{Status: model.UserStatusDisabled}); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.Model(&model.AuthSession{}).Where("user_id = ?", user.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Errorf("disabled user session count = %d, want 0", count)
	}
	if _, err := svc.UpdateUser(actor, user.ID, UpdateUserRequest{Status: model.UserStatusActive}); err != nil {
		t.Fatal(err)
	}
	for _, cookie := range []string{"one.token-one", "two.token-two"} {
		if _, err := svc.CurrentUser(cookie); err == nil {
			t.Errorf("old cookie revived after re-enable: %s", cookie)
		}
	}
	if _, err := svc.CurrentUser("other.token-other"); err != nil {
		t.Fatalf("other user's session revoked: %v", err)
	}
}

func TestUpdateUserPartialColumnsAndLastAdminGuard(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.AuthSession{}, &model.AdminAuditEvent{}); err != nil {
		t.Fatal(err)
	}
	svc := &Service{repo: repository.New(db)}
	loginAt := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	actor := &model.User{ID: "admin-only", Username: "admin-only", DisplayName: "Only Admin", Role: model.UserRoleAdmin, Status: model.UserStatusActive, LastLoginAt: &loginAt}
	if err := db.Create(actor).Error; err != nil {
		t.Fatal(err)
	}
	// Demoting the sole active admin must be rejected.
	if _, err := svc.UpdateUser(actor, actor.ID, UpdateUserRequest{Role: model.UserRoleUser}); err == nil {
		t.Fatal("expected error when demoting the last active admin")
	}
	// Partial update must not clobber untouched columns like LastLoginAt.
	if _, err := svc.UpdateUser(actor, actor.ID, UpdateUserRequest{DisplayName: "Renamed Admin"}); err != nil {
		t.Fatal(err)
	}
	var reloaded model.User
	if err := db.First(&reloaded, "id = ?", actor.ID).Error; err != nil {
		t.Fatal(err)
	}
	if reloaded.DisplayName != "Renamed Admin" {
		t.Fatalf("DisplayName = %q, want Renamed Admin", reloaded.DisplayName)
	}
	if reloaded.LastLoginAt == nil || !reloaded.LastLoginAt.UTC().Equal(loginAt) {
		t.Fatalf("LastLoginAt = %v, want %v", reloaded.LastLoginAt, loginAt)
	}
}

func TestAdminUpdateUserSyncsCanonicalEmail(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "admin_email.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	defer sqlDB.Close()
	if err := db.AutoMigrate(&model.User{}, &model.AuthSession{}, &model.AdminAuditEvent{}); err != nil {
		t.Fatal(err)
	}
	actor := &model.User{ID: "admin-1", Username: "admin1", Role: model.UserRoleAdmin, Status: model.UserStatusActive, Email: "admin@example.com", CanonicalEmail: "admin@example.com"}
	target := &model.User{ID: "user-1", Username: "user1", Role: model.UserRoleUser, Status: model.UserStatusActive, Email: "old@example.com", CanonicalEmail: "old@example.com"}
	if err := db.Create(actor).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(target).Error; err != nil {
		t.Fatal(err)
	}
	svc := New(repository.New(db), t.TempDir())
	if _, err := svc.UpdateUser(actor, target.ID, UpdateUserRequest{
		DisplayName: "User One",
		Email:       "New.Name+tag@gmail.com",
		Role:        model.UserRoleUser,
		Status:      model.UserStatusActive,
	}); err != nil {
		t.Fatal(err)
	}
	var updated model.User
	if err := db.First(&updated, "id = ?", target.ID).Error; err != nil {
		t.Fatal(err)
	}
	if updated.CanonicalEmail != "newname@gmail.com" {
		t.Fatalf("canonical_email = %q, want newname@gmail.com", updated.CanonicalEmail)
	}
	if err := svc.repo.CheckEmailAvailable("newname@gmail.com", ""); err == nil {
		t.Fatal("expected canonical equivalent of new email to be unavailable")
	}
	if err := svc.repo.CheckEmailAvailable("old@example.com", ""); err != nil {
		t.Fatalf("expected old email to be available after update, got %v", err)
	}
}
