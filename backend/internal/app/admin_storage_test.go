package app

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestAdminStorageListStatsAndPreview(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&model.User{}, &model.Resource{}, &model.ResourceOffloadJob{}, &model.UserOSSSetting{}, &model.StorageLocation{}, &model.SystemSetting{}); err != nil {
		t.Fatal(err)
	}
	users := []model.User{
		{ID: "admin", Username: "admin", DisplayName: "管理员", Role: model.UserRoleAdmin, Status: model.UserStatusActive},
		{ID: "user-1", Username: "creator", Email: "creator@example.com", DisplayName: "创作者", Role: model.UserRoleUser, Status: model.UserStatusActive},
	}
	if err := db.Create(&users).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	resources := []model.Resource{
		{ID: "image-ready", UserID: "user-1", Kind: "image", Status: model.ResourceStatusReady, Provider: "", ObjectKey: "users/user-1/image/ready.png", MimeType: "image/png", Size: 128, CreatedAt: now.Add(-time.Minute), UpdatedAt: now},
		{ID: "image-failed", UserID: "user-1", Kind: "image", Status: model.ResourceStatusFailed, Provider: "local", ObjectKey: "users/user-1/image/failed.png", MimeType: "image/png", Size: 64, CreatedAt: now.Add(-2 * time.Minute), UpdatedAt: now},
		{ID: "video-ready", UserID: "admin", Kind: "video", Status: model.ResourceStatusReady, Provider: "s3", Bucket: "media", ObjectKey: "video/ready.mp4", MimeType: "video/mp4", Size: 256, CreatedAt: now.Add(-3 * time.Minute), UpdatedAt: now},
		{ID: "image-shared", UserID: "admin", Kind: "image", Status: model.ResourceStatusReady, Provider: "local", ObjectKey: "users/user-1/image/ready.png", MimeType: "image/png", Size: 128, CreatedAt: now.Add(-4 * time.Minute), UpdatedAt: now},
	}
	if err := db.Create(&resources).Error; err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	filePath := filepath.Join(dataDir, "resources", filepath.FromSlash(resources[0].ObjectKey))
	if err := os.MkdirAll(filepath.Dir(filePath), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filePath, []byte("image-data"), 0o640); err != nil {
		t.Fatal(err)
	}
	svc := New(repository.New(db), dataDir)
	admin := &users[0]

	page, err := svc.AdminResourcePage(admin, AdminResourceQuery{Kind: "image", Provider: "local", Page: 1, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 3 || len(page.Items) != 3 || page.Items[0].UserName != "创作者" {
		t.Fatalf("page = %+v", page)
	}
	if page.Items[0].PhysicalBytes != 128 || page.Items[1].PhysicalBytes != 0 {
		t.Fatalf("physical bytes = %+v", page.Items)
	}

	for _, userQuery := range []string{"user-1", "creator", "创作者", "creator@example.com"} {
		filtered, filterErr := svc.AdminResourcePage(admin, AdminResourceQuery{UserQuery: userQuery, Page: 1, Limit: 20})
		if filterErr != nil {
			t.Fatalf("AdminResourcePage(UserQuery=%q) error = %v", userQuery, filterErr)
		}
		if filtered.Total != 2 || len(filtered.Items) != 2 {
			t.Fatalf("AdminResourcePage(UserQuery=%q) = %+v", userQuery, filtered)
		}
		for _, item := range filtered.Items {
			if item.UserID != "user-1" {
				t.Fatalf("AdminResourcePage(UserQuery=%q) returned user %q", userQuery, item.UserID)
			}
		}
	}
	missing, missingErr := svc.AdminResourcePage(admin, AdminResourceQuery{UserQuery: "missing-user", Page: 1, Limit: 20})
	if missingErr != nil {
		t.Fatal(missingErr)
	}
	if missing.Total != 0 || len(missing.Items) != 0 {
		t.Fatalf("missing user filter returned resources: %+v", missing)
	}

	stats, err := svc.AdminStorageStats(admin)
	if err != nil {
		t.Fatal(err)
	}
	if stats.ResourceCount != 4 || stats.ReadyCount != 3 || stats.LogicalBytes != 576 || stats.PhysicalBytes != 384 || stats.LocalBytes != 128 || stats.RemoteBytes != 256 {
		t.Fatalf("stats = %+v", stats)
	}
	if len(stats.ByKind) != 2 || stats.ByKind[0].Kind != "image" || stats.ByKind[0].PhysicalBytes != 128 {
		t.Fatalf("kind stats = %+v", stats.ByKind)
	}

	stream, err := svc.OpenResourceRangeAsAdmin(admin, resources[0].ID, "")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	data, err := io.ReadAll(stream.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "image-data" {
		t.Fatalf("preview data = %q", data)
	}
}

func TestAdminStorageRejectsNonAdminAndInvalidFilters(t *testing.T) {
	svc := &Service{}
	user := &model.User{ID: "user", Role: model.UserRoleUser, Status: model.UserStatusActive}
	if _, err := svc.AdminResourcePage(user, AdminResourceQuery{}); err == nil {
		t.Fatal("expected non-admin resource list to be rejected")
	}
	if _, _, _, err := normalizeAdminResourceQuery(AdminResourceQuery{Provider: "unknown"}); err == nil {
		t.Fatal("expected invalid provider filter to be rejected")
	}
	if _, _, _, err := normalizeAdminResourceQuery(AdminResourceQuery{Status: "unknown"}); err == nil {
		t.Fatal("expected invalid status filter to be rejected")
	}
	if _, _, _, err := normalizeAdminResourceQuery(AdminResourceQuery{UserQuery: strings.Repeat("x", 161)}); err == nil {
		t.Fatal("expected oversized user filter to be rejected")
	}
	if _, err := svc.AdminStorageStats(user); err == nil {
		t.Fatal("expected non-admin stats to be rejected")
	}
}

func TestAdminStorageStatsCacheDeepCopyAndSingleflight(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&model.User{}, &model.Resource{}, &model.ResourceOffloadJob{}); err != nil {
		t.Fatal(err)
	}
	admin := &model.User{ID: "admin", Username: "admin", Role: model.UserRoleAdmin, Status: model.UserStatusActive}
	pendingAt := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	if err := db.Create(admin).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Resource{ID: "res-1", UserID: "admin", Kind: "image", Status: model.ResourceStatusReady, Provider: "local", Size: 100}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.ResourceOffloadJob{ID: "job-1", ResourceID: "res-1", UserID: "admin", Status: "pending", CreatedAt: pendingAt, UpdatedAt: pendingAt}).Error; err != nil {
		t.Fatal(err)
	}

	svc := New(repository.New(db), t.TempDir())
	stats1, err := svc.AdminStorageStatsContext(context.Background(), admin)
	if err != nil {
		t.Fatal(err)
	}
	if len(stats1.ByKind) == 0 || stats1.Offload.OldestPending == nil {
		t.Fatalf("unexpected initial stats: %+v", stats1)
	}
	origKind := stats1.ByKind[0].Kind
	origTime := *stats1.Offload.OldestPending
	stats1.ByKind[0].Kind = "mutated"
	*stats1.Offload.OldestPending = origTime.Add(24 * time.Hour)

	stats2, err := svc.AdminStorageStatsContext(context.Background(), admin)
	if err != nil {
		t.Fatal(err)
	}
	if stats2.ByKind[0].Kind != origKind {
		t.Fatalf("cached ByKind mutated: got %q want %q", stats2.ByKind[0].Kind, origKind)
	}
	if stats2.Offload.OldestPending == nil || !stats2.Offload.OldestPending.Equal(origTime) {
		t.Fatalf("cached OldestPending mutated: got %v want %v", stats2.Offload.OldestPending, origTime)
	}

	// Reset cache and verify concurrent cold-cache callers coalesce via singleflight while canceled caller returns context.Canceled cleanly.
	svc.adminStorageStatsMu.Lock()
	svc.adminStorageStatsCache = nil
	svc.adminStorageStatsAt = time.Time{}
	svc.adminStorageStatsMu.Unlock()

	var queryCount atomic.Int32
	if err := db.Callback().Query().After("gorm:query").Register("admin_stats_sf_count", func(tx *gorm.DB) {
		if tx.Statement.Table == "resources" || tx.Statement.Table == "resource_offload_jobs" {
			queryCount.Add(1)
			time.Sleep(15 * time.Millisecond)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove("admin_stats_sf_count") })

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.AdminStorageStatsContext(canceledCtx, admin); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled for pre-canceled ctx, got %v", err)
	}

	const waiters = 6
	var wg sync.WaitGroup
	errs := make(chan error, waiters)
	for i := 0; i < waiters; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, callErr := svc.AdminStorageStatsContext(context.Background(), admin)
			if callErr != nil {
				errs <- callErr
				return
			}
			if res.ResourceCount != 1 {
				errs <- errors.New("unexpected resource count")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for callErr := range errs {
		t.Fatal(callErr)
	}
	// ResourceStorageBreakdown + ResourceOffloadSummary should execute once for all concurrent callers.
	if got := queryCount.Load(); got > 5 {
		t.Fatalf("expected singleflight coalescing (~4 queries), got %d", got)
	}
}
