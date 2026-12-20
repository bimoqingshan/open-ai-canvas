package app

import (
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

func newExternalCLITokenTestService(t *testing.T) (*Service, *gorm.DB, *model.User) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "ext_cli.db")+"?_journal_mode=WAL&_busy_timeout=5000"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.ExternalAccessToken{}); err != nil {
		t.Fatal(err)
	}
	user := &model.User{ID: "cli-limit-user", Username: "cli_limit_user", Role: model.UserRoleUser, Status: model.UserStatusActive}
	if err := db.Create(user).Error; err != nil {
		t.Fatal(err)
	}
	return &Service{repo: repository.New(db)}, db, user
}

func TestCreateExternalAccessTokenEnforcesActiveAndTotalCaps(t *testing.T) {
	svc, db, user := newExternalCLITokenTestService(t)

	// Fill up to ExternalMaxActiveTokens (20).
	createdIDs := make([]string, 0, ExternalMaxActiveTokens)
	for i := 0; i < ExternalMaxActiveTokens; i++ {
		res, err := svc.CreateExternalAccessToken(user, CreateExternalAccessTokenRequest{
			Name:   fmt.Sprintf("tok-%d", i),
			Scopes: []string{ExternalScopeRead},
		})
		if err != nil {
			t.Fatalf("create token %d failed: %v", i, err)
		}
		createdIDs = append(createdIDs, res.Token.ID)
	}

	// 21st active token must be rejected.
	if _, err := svc.CreateExternalAccessToken(user, CreateExternalAccessTokenRequest{
		Name:   "tok-overflow",
		Scopes: []string{ExternalScopeRead},
	}); err == nil {
		t.Fatal("expected active token limit to reject 21st active token")
	}

	// Revoke all 20 and insert 80 more revoked tokens to reach ExternalMaxTotalTokens (100).
	now := time.Now().UTC()
	for _, id := range createdIDs {
		if _, err := svc.RevokeExternalAccessToken(user, id); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < ExternalMaxTotalTokens-ExternalMaxActiveTokens; i++ {
		rec := model.ExternalAccessToken{
			ID:          fmt.Sprintf("revoked-seed-%03d", i),
			UserID:      user.ID,
			Name:        "old",
			TokenPrefix: "lhtv_old...old",
			TokenHash:   fmt.Sprintf("hash-seed-%03d", i),
			ScopesJSON:  `["read"]`,
			RevokedAt:   &now,
			CreatedAt:   now.Add(-time.Minute),
			UpdatedAt:   now.Add(-time.Minute),
		}
		if err := db.Create(&rec).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Now active=0, total=100 -> creating another token must hit total cap.
	if _, err := svc.CreateExternalAccessToken(user, CreateExternalAccessTokenRequest{
		Name:   "tok-total-overflow",
		Scopes: []string{ExternalScopeRead},
	}); err == nil {
		t.Fatal("expected total token limit to reject 101st stored token")
	}

	// Deleting one revoked token frees space under the total cap.
	if err := svc.DeleteExternalAccessToken(user, createdIDs[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateExternalAccessToken(user, CreateExternalAccessTokenRequest{
		Name:   "tok-after-delete",
		Scopes: []string{ExternalScopeRead},
	}); err != nil {
		t.Fatalf("expected token creation to succeed after deleting old token: %v", err)
	}
}

func TestCreateExternalAccessTokenConcurrentCapAndListLimit(t *testing.T) {
	svc, db, user := newExternalCLITokenTestService(t)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	// SQLite file DB in WAL mode handles serialized writers cleanly with 1 writer connection.
	sqlDB.SetMaxOpenConns(1)

	// Seed 18 active tokens, leaving 2 slots.
	for i := 0; i < ExternalMaxActiveTokens-2; i++ {
		if _, err := svc.CreateExternalAccessToken(user, CreateExternalAccessTokenRequest{
			Name:   fmt.Sprintf("seed-%d", i),
			Scopes: []string{ExternalScopeRead},
		}); err != nil {
			t.Fatal(err)
		}
	}

	var succeeded atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if _, err := svc.CreateExternalAccessToken(user, CreateExternalAccessTokenRequest{
				Name:   fmt.Sprintf("race-%d", idx),
				Scopes: []string{ExternalScopeRead},
			}); err == nil {
				succeeded.Add(1)
			}
		}(i)
	}
	wg.Wait()

	if succeeded.Load() != 2 {
		t.Fatalf("concurrent creates succeeded = %d, want 2", succeeded.Load())
	}
	activeCount, err := svc.repo.CountActiveExternalAccessTokens(user.ID, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if activeCount != ExternalMaxActiveTokens {
		t.Fatalf("activeCount = %d, want %d", activeCount, ExternalMaxActiveTokens)
	}

	// Verify ListExternalAccessTokens applies defensive Limit(200).
	now := time.Now().UTC()
	for i := 0; i < 210; i++ {
		rec := model.ExternalAccessToken{
			ID:          fmt.Sprintf("bulk-%03d", i),
			UserID:      user.ID,
			Name:        "bulk",
			TokenPrefix: "lhtv_blk...blk",
			TokenHash:   fmt.Sprintf("hash-bulk-%03d", i),
			ScopesJSON:  `["read"]`,
			RevokedAt:   &now,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if err := db.Create(&rec).Error; err != nil {
			t.Fatal(err)
		}
	}
	listed, err := svc.ListExternalAccessTokens(user)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 200 {
		t.Fatalf("ListExternalAccessTokens returned %d tokens, want defensive cap 200", len(listed))
	}
}
