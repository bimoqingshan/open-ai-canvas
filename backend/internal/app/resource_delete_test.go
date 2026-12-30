package app

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yingce/backend/internal/database"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"

	"gorm.io/gorm"
)

func TestCollectOwnedAssetDocumentReferences(t *testing.T) {
	resources := map[string]struct{}{}
	raw := `{
		"data":{"storageKey":"resource:resource-1","url":"/api/resources/resource-2/file"},
		"metadata":{"taskId":"task-1","referenceResourceIds":["resource-3"],"errorDetails":"failed near /api/resources/not-a-reference/file"}
	}`
	if err := collectOwnedAssetDocumentReferences(raw, resources); err != nil {
		t.Fatal(err)
	}
	for _, resourceID := range []string{"resource-1", "resource-2", "resource-3"} {
		if _, exists := resources[resourceID]; !exists {
			t.Fatalf("resource %q was not collected: %#v", resourceID, resources)
		}
	}
	if _, exists := resources["not-a-reference"]; exists {
		t.Fatalf("diagnostic text must not be treated as an actual resource reference: %#v", resources)
	}
}

func TestResourceReferenceFieldsUseExplicitSchema(t *testing.T) {
	resources := map[string]struct{}{}
	raw := `{
		"storage_key":"resource:legacy-snake-case",
		"resourceStorageKey":"resource:guessed-suffix",
		"errorMessage":"failed to load /api/resources/diagnostic-only/file",
		"artifacts":[{"id":"bare-id"}],
		"referenceResourceIds":["explicit-id"],
		"providerArtifactRef":"resource:explicit-artifact"
	}`
	if err := collectOwnedAssetDocumentReferences(raw, resources); err != nil {
		t.Fatal(err)
	}
	for _, resourceID := range []string{"explicit-id", "explicit-artifact"} {
		if _, exists := resources[resourceID]; !exists {
			t.Fatalf("explicit resource field %q was not collected: %#v", resourceID, resources)
		}
	}
	for _, resourceID := range []string{"legacy-snake-case", "guessed-suffix", "diagnostic-only", "bare-id"} {
		if _, exists := resources[resourceID]; exists {
			t.Fatalf("unregistered field inferred resource %q: %#v", resourceID, resources)
		}
	}
	arrayResources := map[string]struct{}{}
	if err := collectOwnedAssetDocumentReferences(`{"artifacts":["resource:array-text"]}`, arrayResources); err != nil {
		t.Fatal(err)
	}
	if _, exists := arrayResources["array-text"]; exists {
		t.Fatalf("unnamed array values must not become resource references: %#v", arrayResources)
	}
}

func TestDocumentReferencesResourcesUsesExactResourceID(t *testing.T) {
	candidates := map[string]struct{}{"resource-1": {}}
	if documentReferencesResources(`{"storageKey":"resource:resource-10"}`, candidates) {
		t.Fatal("resource-1 must not match resource-10")
	}
	if !documentReferencesResources(`{"storageKey":"resource:resource-1"}`, candidates) {
		t.Fatal("exact resource ID should match")
	}
	if documentReferencesResources(`generation failed for resource-1`, candidates) {
		t.Fatal("free-form diagnostic text must not be treated as a resource reference")
	}
	if !documentReferencesResources(`/api/resources/resource-1/file`, candidates) {
		t.Fatal("a direct resource locator should match")
	}
}

func TestResourceOccupiedMessageNamesBusinessRecord(t *testing.T) {
	message := resourceOccupiedMessage([]resourceUsage{
		{Kind: "画布", ID: "canvas-1", Title: "广告分镜"},
		{Kind: "画布", ID: "canvas-1", Title: "广告分镜"},
	})
	if !strings.Contains(message, "画布「广告分镜」") || !strings.Contains(message, "解除引用") {
		t.Fatalf("message = %q", message)
	}
}

func TestDeleteLocalResourceObjectRemovesOnlyResourceDirectoryFile(t *testing.T) {
	dataDir := t.TempDir()
	resourcePath := filepath.Join(dataDir, "resources", "users", "user-1", "image", "asset.png")
	if err := os.MkdirAll(filepath.Dir(resourcePath), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(resourcePath, []byte("image"), 0o640); err != nil {
		t.Fatal(err)
	}
	service := &Service{dataDir: dataDir}
	if err := service.deleteLocalResourceObject("users/user-1/image/asset.png"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(resourcePath); !os.IsNotExist(err) {
		t.Fatalf("resource file still exists or stat failed unexpectedly: %v", err)
	}

	outsidePath := filepath.Join(dataDir, "outside.txt")
	if err := os.WriteFile(outsidePath, []byte("keep"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := service.deleteLocalResourceObject("../outside.txt"); err == nil {
		t.Fatal("path traversal should be rejected")
	}
	if _, err := os.Stat(outsidePath); err != nil {
		t.Fatalf("outside file was changed: %v", err)
	}
}

func TestDeleteAssetDatabaseFailureLeavesPhysicalObjectAndNoOutbox(t *testing.T) {
	svc, db, dataDir := newResourceDeletionTestService(t)
	objectKey := "users/user-1/image/asset.png"
	resourcePath := filepath.Join(dataDir, "resources", filepath.FromSlash(objectKey))
	if err := os.MkdirAll(filepath.Dir(resourcePath), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(resourcePath, []byte("image"), 0o640); err != nil {
		t.Fatal(err)
	}
	resource := model.Resource{ID: "resource-1", UserID: "user-1", Provider: "local", ObjectKey: objectKey, Status: model.ResourceStatusReady}
	asset := model.Asset{ID: "asset-1", UserID: "user-1", Title: "test", PayloadJSON: `{"data":{"storageKey":"resource:resource-1"}}`}
	if err := db.Create(&resource).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&asset).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE TRIGGER fail_asset_delete BEFORE DELETE ON assets BEGIN SELECT RAISE(ABORT, 'forced asset delete failure'); END;").Error; err != nil {
		t.Fatal(err)
	}

	if err := svc.deleteUserAssetWithResources("user-1", "asset-1", false); err == nil {
		t.Fatal("forced database failure should be returned")
	}
	if _, err := os.Stat(resourcePath); err != nil {
		t.Fatalf("physical object changed before the database transaction committed: %v", err)
	}
	var assetCount, resourceCount, jobCount int64
	if err := db.Model(&model.Asset{}).Where("id = ?", asset.ID).Count(&assetCount).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Resource{}).Where("id = ?", resource.ID).Count(&resourceCount).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.ResourceDeletionJob{}).Count(&jobCount).Error; err != nil {
		t.Fatal(err)
	}
	if assetCount != 1 || resourceCount != 1 || jobCount != 0 {
		t.Fatalf("transaction was not rolled back: asset=%d resource=%d jobs=%d", assetCount, resourceCount, jobCount)
	}
}

func TestDeleteAssetKeepsResourceSharedByIndependentAsset(t *testing.T) {
	svc, db, _ := newResourceDeletionTestService(t)
	resource := model.Resource{ID: "resource-shared", UserID: "user-1", Provider: "local", ObjectKey: "users/user-1/image/shared.png", Status: model.ResourceStatusReady}
	target := model.Asset{ID: "asset-target", UserID: "user-1", Title: "待删除素材", PayloadJSON: `{"data":{"storageKey":"resource:resource-shared"}}`}
	independent := model.Asset{ID: "asset-independent", UserID: "user-1", Title: "生成图片", PayloadJSON: `{"data":{"storageKey":"resource:resource-shared"}}`}
	for _, item := range []any{&resource, &target, &independent} {
		if err := db.Create(item).Error; err != nil {
			t.Fatal(err)
		}
	}

	if err := svc.DeleteUserAsset("user-1", target.ID); err != nil {
		t.Fatalf("DeleteUserAsset() error = %v", err)
	}

	var targetCount, independentCount, resourceCount, jobCount int64
	if err := db.Model(&model.Asset{}).Where("id = ?", target.ID).Count(&targetCount).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Asset{}).Where("id = ?", independent.ID).Count(&independentCount).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Resource{}).Where("id = ?", resource.ID).Count(&resourceCount).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.ResourceDeletionJob{}).Count(&jobCount).Error; err != nil {
		t.Fatal(err)
	}
	if targetCount != 0 || independentCount != 1 || resourceCount != 1 || jobCount != 0 {
		t.Fatalf("unexpected delete result: target=%d independent=%d resource=%d jobs=%d", targetCount, independentCount, resourceCount, jobCount)
	}
}

func TestDeleteAssetStillRejectsLiveCanvasResourceReference(t *testing.T) {
	svc, db, _ := newResourceDeletionTestService(t)
	resource := model.Resource{ID: "resource-canvas", UserID: "user-1", Provider: "local", ObjectKey: "users/user-1/image/canvas.png", Status: model.ResourceStatusReady}
	asset := model.Asset{ID: "asset-canvas", UserID: "user-1", Title: "画布素材", PayloadJSON: `{"data":{"storageKey":"resource:resource-canvas"}}`}
	canvas := model.CanvasProject{ID: "canvas-live", UserID: "user-1", Title: "仍在使用的画布", PayloadJSON: `{"nodes":[{"data":{"storageKey":"resource:resource-canvas"}}]}`}
	for _, item := range []any{&resource, &asset, &canvas} {
		if err := db.Create(item).Error; err != nil {
			t.Fatal(err)
		}
	}

	err := svc.DeleteUserAsset("user-1", asset.ID)
	if err == nil || !strings.Contains(err.Error(), "画布「仍在使用的画布」") {
		t.Fatalf("DeleteUserAsset() error = %v, want live canvas reference", err)
	}

	var assetCount, resourceCount int64
	if err := db.Model(&model.Asset{}).Where("id = ?", asset.ID).Count(&assetCount).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Resource{}).Where("id = ?", resource.ID).Count(&resourceCount).Error; err != nil {
		t.Fatal(err)
	}
	if assetCount != 1 || resourceCount != 1 {
		t.Fatalf("blocked delete changed data: asset=%d resource=%d", assetCount, resourceCount)
	}
}

func TestDeleteGeneratedAssetTaskReferences(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status model.TaskStatus
		input  bool
		canvas bool
		block  bool
	}{
		{name: "completed output", status: model.TaskStatusSucceeded},
		{name: "failed output", status: model.TaskStatusFailed},
		{name: "cancelled output", status: model.TaskStatusCancelled},
		{name: "running output", status: model.TaskStatusRunning, block: true},
		{name: "queued output", status: model.TaskStatusQueued, block: true},
		{name: "unknown status", block: true},
		{name: "completed input", status: model.TaskStatusSucceeded, input: true},
		{name: "failed input", status: model.TaskStatusFailed, input: true},
		{name: "cancelled input", status: model.TaskStatusCancelled, input: true},
		{name: "running input", status: model.TaskStatusRunning, input: true, block: true},
		{name: "queued input", status: model.TaskStatusQueued, input: true, block: true},
		{name: "unknown input", status: "unknown", input: true, block: true},
		{name: "completed output on canvas", status: model.TaskStatusSucceeded, canvas: true, block: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// 每个子用例独立建库、迁移并启动自己的删除 worker，互不共享状态，可以并行。
			t.Parallel()
			svc, db, _ := newResourceDeletionTestService(t)
			payload := `{"url":"/api/resources/generated-resource/file"}`
			resource := model.Resource{ID: "generated-resource", UserID: "user-1", Provider: "unsupported-test-provider", ObjectKey: "generated.png", Status: model.ResourceStatusReady}
			asset := model.Asset{ID: "generated-asset", UserID: "user-1", Title: "生成图片", PayloadJSON: payload}
			task := model.Task{ID: "generation-task", UserID: "user-1", Prompt: "生成图片", Status: tc.status, InputJSON: `{}`, ResultJSON: payload}
			if tc.input {
				task.InputJSON = payload
				task.ResultJSON = "{}"
			}
			items := []any{&resource, &asset, &task,
				&model.TaskLog{ID: "generation-log", UserID: "user-1", TaskID: task.ID, Payload: payload},
				&model.Result{ID: "generation-result", UserID: "user-1", TaskID: task.ID, URL: "/api/resources/generated-resource/file", Payload: payload},
			}
			if tc.canvas {
				items = append(items, &model.CanvasProject{ID: "canvas", UserID: "user-1", Title: "使用中的画布", PayloadJSON: payload})
			}
			for _, item := range items {
				if err := db.Create(item).Error; err != nil {
					t.Fatal(err)
				}
			}
			// 自动孤儿清理仍须保留生成历史中的产物，不能扩大为自动删除。
			if err := svc.cleanupDetachedUserResources("user-1", []model.Resource{resource}); err != nil {
				t.Fatal(err)
			}
			remaining, err := svc.repo.ResourcesForUserIDs("user-1", []string{resource.ID})
			if err != nil || len(remaining) != 1 {
				t.Fatalf("automatic cleanup must keep task output: resources=%v, error=%v", remaining, err)
			}
			err = svc.DeleteUserAsset("user-1", asset.ID)
			if (err != nil) != tc.block {
				t.Fatalf("DeleteUserAsset() = %v, want blocked=%v", err, tc.block)
			}
			wantRemaining, wantJobs := int64(0), int64(1)
			if tc.block {
				wantRemaining, wantJobs = 1, 0
			}
			for _, check := range []struct {
				model any
				want  int64
			}{
				{&model.Asset{}, wantRemaining}, {&model.Resource{}, wantRemaining},
				{&model.ResourceDeletionJob{}, wantJobs},
				{&model.Task{}, 1}, {&model.TaskLog{}, 1}, {&model.Result{}, 1},
			} {
				var count int64
				if err := db.Model(check.model).Count(&count).Error; err != nil {
					t.Fatal(err)
				}
				if count != check.want {
					t.Fatalf("%T count=%d, want %d", check.model, count, check.want)
				}
			}
		})
	}
}

func TestPurgeTeamAssetWithTaskInput(t *testing.T) {
	svc, db, _ := newResourceDeletionTestService(t)
	owner := model.TeamContentKey("team-1")
	asset := model.Asset{ID: "team-input", UserID: owner, Status: model.AssetVersionStatusArchived, PayloadJSON: `{}`}
	task := model.Task{ID: "team-task", UserID: owner, Status: model.TaskStatusQueued, InputJSON: `{"assetId":"team-input"}`}
	for _, item := range []any{&asset, &task} {
		if err := db.Create(item).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.PurgeUserAsset(owner, asset.ID); err == nil || !strings.Contains(err.Error(), "team-task") {
		t.Fatalf("queued team task should block deletion: %v", err)
	}
	if err := db.Model(&task).Update("status", model.TaskStatusCancelled).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.PurgeUserAsset(owner, asset.ID); err != nil {
		t.Fatalf("cancelled team task blocked deletion: %v", err)
	}
}

func TestPurgeConfirmedAssetRejectsActiveTaskReferences(t *testing.T) {
	svc, db, _ := newResourceDeletionTestService(t)
	payload := `{"url":"/api/resources/purge-confirmed-resource/file"}`
	resource := model.Resource{
		ID: "purge-confirmed-resource", UserID: "user-1", Provider: "unsupported-test-provider",
		ObjectKey: "purge-confirmed.png", Status: model.ResourceStatusReady,
	}
	asset := model.Asset{
		ID: "purge-confirmed-asset", UserID: "user-1", Title: "本地已在回收站的素材",
		Status: model.AssetVersionStatusConfirmed, PayloadJSON: payload,
	}
	task := model.Task{
		ID: "purge-confirmed-task", UserID: "user-1", Prompt: "将图片拆分为可独立编辑的图层",
		Status: model.TaskStatusRunning, InputJSON: payload, ResultJSON: payload,
	}
	for _, item := range []any{&resource, &asset, &task} {
		if err := db.Create(item).Error; err != nil {
			t.Fatal(err)
		}
	}

	if err := svc.PurgeUserAsset("user-1", asset.ID); err == nil || !strings.Contains(err.Error(), task.Prompt) {
		t.Fatalf("expected active task reference, got %v", err)
	}
	for _, check := range []struct {
		model any
		want  int64
	}{
		{&model.Asset{}, 1},
		{&model.Resource{}, 1},
		{&model.ResourceDeletionJob{}, 0},
		{&model.Task{}, 1},
	} {
		var count int64
		if err := db.Model(check.model).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != check.want {
			t.Fatalf("%T count=%d, want %d", check.model, count, check.want)
		}
	}
}

func TestResourceDeletionWorkerRemovesObjectAndCompletesOutbox(t *testing.T) {
	svc, db, dataDir := newResourceDeletionTestService(t)
	objectKey := "users/user-1/image/queued.png"
	resourcePath := filepath.Join(dataDir, "resources", filepath.FromSlash(objectKey))
	if err := os.MkdirAll(filepath.Dir(resourcePath), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(resourcePath, []byte("image"), 0o640); err != nil {
		t.Fatal(err)
	}
	job := model.ResourceDeletionJob{
		ID: "deletion-1", UserID: "user-1", ResourceID: "resource-1",
		Provider: "local", ObjectKey: objectKey,
		Status: model.ResourceDeletionStatusPending, NextAttemptAt: time.Now().Add(-time.Second),
	}
	if err := db.Create(&job).Error; err != nil {
		t.Fatal(err)
	}

	svc.drainResourceDeletionJobs(1)
	if _, err := os.Stat(resourcePath); !os.IsNotExist(err) {
		t.Fatalf("queued physical object was not deleted: %v", err)
	}
	var count int64
	if err := db.Model(&model.ResourceDeletionJob{}).Where("id = ?", job.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("completed deletion job was not removed")
	}
}

func TestResourceDeletionWorkerSlowsRepeatedFailuresAndRecovers(t *testing.T) {
	svc, db, dataDir := newResourceDeletionTestService(t)
	// 目录不能作为文件删除。恢复成文件后，同一条待办应能正常完成。
	job := model.ResourceDeletionJob{
		ID: "retry-job", UserID: "user-1", ResourceID: "retry-resource",
		Provider: "local", ObjectKey: "users/user-1/image/private-name.png",
		Status: model.ResourceDeletionStatusPending, Attempts: 28, NextAttemptAt: time.Now().Add(-time.Minute),
	}
	target := filepath.Join(dataDir, "resources", job.ObjectKey)
	if err := os.MkdirAll(target, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	for i, delay := range []time.Duration{64 * time.Minute, 24 * time.Hour, 24 * time.Hour} {
		attempt := 29 + i
		logs.Reset()
		before := time.Now()
		svc.drainResourceDeletionJobs(1)
		var stored model.ResourceDeletionJob
		if err := db.First(&stored, "id = ?", job.ID).Error; err != nil {
			t.Fatal(err)
		}
		if stored.Status != model.ResourceDeletionStatusPending || stored.Attempts != attempt || stored.LastError == "" || stored.LeaseOwner != "" || stored.LeaseExpiresAt != nil {
			t.Fatalf("unexpected retry state: %+v", stored)
		}
		if stored.NextAttemptAt.Before(before.Add(delay)) || stored.NextAttemptAt.After(time.Now().Add(delay)) {
			t.Fatalf("attempt %d scheduled for %v, want %v delay", attempt, stored.NextAttemptAt, delay)
		}
		output := logs.String()
		alerted := strings.Contains(output, "level=ERROR") && strings.Contains(output, job.ID) && strings.Contains(output, job.ResourceID)
		if alerted != (attempt >= 30) || strings.Contains(output, job.ObjectKey) || strings.Contains(output, stored.LastError) {
			t.Fatalf("unexpected alert for attempt %d: %q", attempt, output)
		}
		if err := db.Model(&job).Update("next_attempt_at", time.Now().Add(-time.Second)).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("image"), 0o640); err != nil {
		t.Fatal(err)
	}
	svc.drainResourceDeletionJobs(1)
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("recovered object was not removed: %v", err)
	}
	assertModelCount(t, db, &model.ResourceDeletionJob{}, "id = ?", 0, job.ID)
}

func TestExpiredArchivedAssetCleanupDeletesReferencedAssetAndUsesDeletionOutbox(t *testing.T) {
	svc, db, _ := newResourceDeletionTestService(t)
	old := time.Now().Add(-45 * 24 * time.Hour)
	resource := model.Resource{
		ID: "resource-expired-archive", UserID: "user-1", Provider: "unsupported-test-provider",
		ObjectKey: "users/user-1/image/expired.png", Status: model.ResourceStatusReady,
	}
	asset := model.Asset{
		ID: "asset-expired-archive", UserID: "user-1", Title: "过期回收站素材",
		Status: model.AssetVersionStatusArchived, PayloadJSON: `{"data":{"storageKey":"resource:resource-expired-archive"}}`,
		CreatedAt: old, UpdatedAt: old,
	}
	canvas := model.CanvasProject{
		ID: "canvas-expired-archive", UserID: "user-1", Title: "仍引用回收站素材的画布",
		PayloadJSON: `{"nodes":[{"data":{"storageKey":"resource:resource-expired-archive"}}]}`,
	}
	task := model.Task{ID: "archive-task", UserID: asset.UserID, Status: model.TaskStatusQueued, InputJSON: asset.PayloadJSON}
	for _, item := range []any{&resource, &asset, &canvas, &task} {
		if err := db.Create(item).Error; err != nil {
			t.Fatal(err)
		}
	}

	svc.cleanupExpiredArchivedAssets()
	if stored, err := svc.repo.AssetsForUserIDs(asset.UserID, []string{asset.ID}); err != nil || len(stored) != 1 {
		t.Fatalf("archived input for a queued task must be kept: %v, %v", stored, err)
	}
	if err := db.Model(&task).Update("status", model.TaskStatusSucceeded).Error; err != nil {
		t.Fatal(err)
	}
	svc.cleanupExpiredArchivedAssets()
	var assetCount, resourceCount, jobCount int64
	if err := db.Model(&model.Asset{}).Where("id = ?", asset.ID).Count(&assetCount).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Resource{}).Where("id = ?", resource.ID).Count(&resourceCount).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.ResourceDeletionJob{}).Where("resource_id = ?", resource.ID).Count(&jobCount).Error; err != nil {
		t.Fatal(err)
	}
	if assetCount != 0 || resourceCount != 0 || jobCount != 1 {
		t.Fatalf("referenced archived asset was not force deleted through outbox: asset=%d resource=%d jobs=%d", assetCount, resourceCount, jobCount)
	}
}

func TestDetachedResourceCleanupRemovesOrphanAndKeepsAssetBackedResource(t *testing.T) {
	svc, db, _ := newResourceDeletionTestService(t)
	old := time.Now().Add(-48 * time.Hour)
	orphan := model.Resource{
		ID: "resource-detached", UserID: "user-1", Status: model.ResourceStatusReady,
		Provider: "unsupported-test-provider", ObjectKey: "users/user-1/image/detached.png",
		CreatedAt: old, UpdatedAt: old,
	}
	backed := model.Resource{
		ID: "resource-backed", UserID: "user-1", Status: model.ResourceStatusReady,
		Provider: "local", ObjectKey: "users/user-1/image/backed.png",
		CreatedAt: old, UpdatedAt: old,
	}
	asset := model.Asset{
		ID: "asset-backed", UserID: "user-1", Title: "素材库图片",
		PayloadJSON: `{"data":{"storageKey":"resource:resource-backed"}}`, CreatedAt: old, UpdatedAt: old,
	}
	for _, item := range []any{&orphan, &backed, &asset} {
		if err := db.Create(item).Error; err != nil {
			t.Fatal(err)
		}
	}

	if err := svc.cleanupDetachedUserResources("user-1", []model.Resource{orphan, backed}); err != nil {
		t.Fatalf("cleanupDetachedUserResources() error = %v", err)
	}

	var orphanCount, backedCount int64
	if err := db.Model(&model.Resource{}).Where("id = ?", orphan.ID).Count(&orphanCount).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Resource{}).Where("id = ?", backed.ID).Count(&backedCount).Error; err != nil {
		t.Fatal(err)
	}
	if orphanCount != 0 || backedCount != 1 {
		t.Fatalf("cleanup result: orphan=%d backed=%d", orphanCount, backedCount)
	}
}

func TestDetachedResourceCleanupKeepsAppearanceAssets(t *testing.T) {
	for _, setting := range []string{
		`{"logoResourceId":"logo","darkLogoResourceId":"dark","authVideoResourceId":"video","authVideoPosterResourceId":"poster"}`,
		`{invalid`,
	} {
		svc, db, _ := newResourceDeletionTestService(t)
		if err := db.Create(&model.SystemSetting{Key: appearanceSettingKey, ValueJSON: setting}).Error; err != nil {
			t.Fatal(err)
		}
		var resources []model.Resource
		for _, id := range []string{"logo", "dark", "video", "poster"} {
			resource := model.Resource{ID: id, UserID: "admin", Status: model.ResourceStatusReady, Provider: "local", ObjectKey: id, CreatedAt: time.Now().Add(-48 * time.Hour)}
			if err := db.Create(&resource).Error; err != nil {
				t.Fatal(err)
			}
			resources = append(resources, resource)
		}
		if err := svc.cleanupDetachedUserResources("admin", resources); err != nil {
			t.Fatal(err)
		}
		var count, jobs int64
		db.Model(&model.Resource{}).Count(&count)
		db.Model(&model.ResourceDeletionJob{}).Count(&jobs)
		if count != 4 || jobs != 0 {
			t.Fatalf("appearance cleanup: resources=%d jobs=%d", count, jobs)
		}
	}
}

func TestResourceCleanupCandidatesUseStatusSpecificRetention(t *testing.T) {
	_, db, _ := newResourceDeletionTestService(t)
	now := time.Now()
	resources := []model.Resource{
		{ID: "pending-old", UserID: "user-1", Status: model.ResourceStatusPending, CreatedAt: now, UpdatedAt: now.Add(-2 * time.Hour)},
		{ID: "pending-fresh", UserID: "user-1", Status: model.ResourceStatusPending, CreatedAt: now, UpdatedAt: now.Add(-30 * time.Minute)},
		{ID: "ready-old", UserID: "user-1", Status: model.ResourceStatusReady, CreatedAt: now.Add(-25 * time.Hour), UpdatedAt: now},
		{ID: "ready-fresh", UserID: "user-1", Status: model.ResourceStatusReady, CreatedAt: now.Add(-23 * time.Hour), UpdatedAt: now},
	}
	for index := range resources {
		if err := db.Create(&resources[index]).Error; err != nil {
			t.Fatal(err)
		}
	}

	candidates, err := repository.New(db).ResourceCleanupCandidates(now.Add(-time.Hour), now.Add(-24*time.Hour), 100)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, resource := range candidates {
		ids[resource.ID] = true
	}
	if !ids["pending-old"] || !ids["ready-old"] || ids["pending-fresh"] || ids["ready-fresh"] {
		t.Fatalf("cleanup candidates = %#v", ids)
	}
}

func TestDetachedFailedResourceWithoutObjectKeyNeedsNoDeletionJob(t *testing.T) {
	svc, db, _ := newResourceDeletionTestService(t)
	resource := model.Resource{
		ID: "resource-failed-empty", UserID: "user-1", Status: model.ResourceStatusFailed,
		CreatedAt: time.Now().Add(-2 * time.Hour), UpdatedAt: time.Now().Add(-2 * time.Hour),
	}
	if err := db.Create(&resource).Error; err != nil {
		t.Fatal(err)
	}

	if err := svc.cleanupDetachedUserResources(resource.UserID, []model.Resource{resource}); err != nil {
		t.Fatal(err)
	}
	var resourceCount, jobCount int64
	if err := db.Model(&model.Resource{}).Where("id = ?", resource.ID).Count(&resourceCount).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.ResourceDeletionJob{}).Where("resource_id = ?", resource.ID).Count(&jobCount).Error; err != nil {
		t.Fatal(err)
	}
	if resourceCount != 0 || jobCount != 0 {
		t.Fatalf("cleanup result: resource=%d jobs=%d", resourceCount, jobCount)
	}
}

func TestDeleteLocalResourceWithoutObjectIDRemovesPlaybackTranscode(t *testing.T) {
	svc, db, dataDir := newResourceDeletionTestService(t)

	// 1. Direct deleteStoredResourceObject on local resource without ObjectID.
	directKey := "users/user-1/video/direct-hevc.mp4"
	directPlaybackKey := "direct-hevc-playback.mp4"
	directSrc := filepath.Join(dataDir, "resources", filepath.FromSlash(directKey))
	directPlayback := filepath.Join(dataDir, playbackDirName, directPlaybackKey)
	for _, p := range []string{directSrc, directPlayback} {
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("mp4"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	directRes := &model.Resource{
		ID: "res-local-direct", UserID: "user-1", Provider: "local", ObjectID: "",
		ObjectKey: directKey, PlaybackStatus: model.PlaybackStatusReady, PlaybackObjectKey: directPlaybackKey,
	}
	if err := svc.deleteStoredResourceObject("user-1", directRes); err != nil {
		t.Fatalf("deleteStoredResourceObject failed: %v", err)
	}
	if _, err := os.Stat(directSrc); !os.IsNotExist(err) {
		t.Fatalf("direct local source still exists: %v", err)
	}
	if _, err := os.Stat(directPlayback); !os.IsNotExist(err) {
		t.Fatalf("direct local playback file still exists: %v", err)
	}

	// 2. Full asset purge + outbox drain on local resource without ObjectID.
	outboxKey := "users/user-1/video/outbox-hevc.mp4"
	outboxPlaybackKey := "outbox-hevc-playback.mp4"
	outboxSrc := filepath.Join(dataDir, "resources", filepath.FromSlash(outboxKey))
	outboxPlayback := filepath.Join(dataDir, playbackDirName, outboxPlaybackKey)
	for _, p := range []string{outboxSrc, outboxPlayback} {
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("mp4"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	res := model.Resource{
		ID: "res-local-outbox", UserID: "user-1", Kind: "video", Status: model.ResourceStatusReady,
		Provider: "local", ObjectID: "", ObjectKey: outboxKey,
		PlaybackStatus: model.PlaybackStatusReady, PlaybackObjectKey: outboxPlaybackKey,
	}
	asset := model.Asset{
		ID: "asset-local-outbox", UserID: "user-1", Title: "本地 H.265 视频",
		Status:      model.AssetVersionStatusConfirmed,
		PayloadJSON: `{"data":{"storageKey":"resource:res-local-outbox"}}`,
	}
	if err := db.Create(&res).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&asset).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.PurgeUserAsset("user-1", asset.ID); err != nil {
		t.Fatalf("PurgeUserAsset failed: %v", err)
	}
	svc.drainResourceDeletionJobs(4)
	if _, err := os.Stat(outboxSrc); !os.IsNotExist(err) {
		t.Fatalf("outbox local source still exists: %v", err)
	}
	if _, err := os.Stat(outboxPlayback); !os.IsNotExist(err) {
		t.Fatalf("outbox local playback file still exists: %v", err)
	}
}

func newResourceDeletionTestService(t *testing.T) (*Service, *gorm.DB, string) {
	t.Helper()
	db := newSQLiteTestDB(t)
	if err := database.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	svc := New(repository.New(db), dataDir)
	startDeletionTestWorkers(t, svc)
	return svc, db, dataDir
}

func TestPurgeUserAssetBlocksSiteWideAnnouncementAndRemainingAssetInTx(t *testing.T) {
	svc, db, _ := newResourceDeletionTestService(t)
	resAnn := model.Resource{
		ID: "res-ann-1", UserID: "user-1", Provider: "local",
		ObjectKey: "ann.png", Status: model.ResourceStatusReady,
	}
	assetAnn := model.Asset{
		ID: "asset-ann-1", UserID: "user-1", Title: "公告配图",
		Status: model.AssetVersionStatusConfirmed, PayloadJSON: `{"storageKey":"resource:res-ann-1"}`,
	}
	ann := model.Announcement{
		ID: "ann-1", Title: "系统公告", ImageResourceID: "res-ann-1",
	}
	resShared := model.Resource{
		ID: "res-shared-tx", UserID: "user-1", Provider: "local",
		ObjectKey: "shared.png", Status: model.ResourceStatusReady,
	}
	assetPrimary := model.Asset{
		ID: "asset-primary-tx", UserID: "user-1", Title: "主素材",
		Status: model.AssetVersionStatusConfirmed, PayloadJSON: `{"storageKey":"resource:res-shared-tx"}`,
	}
	assetOther := model.Asset{
		ID: "asset-other-tx", UserID: "user-1", Title: "并发引用素材",
		Status: model.AssetVersionStatusConfirmed, PayloadJSON: `{"storageKey":"resource:res-shared-tx"}`,
	}
	for _, rec := range []any{&resAnn, &assetAnn, &ann, &resShared, &assetPrimary, &assetOther} {
		if err := db.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
	}

	if err := svc.PurgeUserAsset("user-1", assetAnn.ID); err == nil || !strings.Contains(err.Error(), "公告") {
		t.Fatalf("expected announcement reference error during purge, got %v", err)
	}
	err := svc.repo.DeleteAssetsAndResources("user-1", []string{assetPrimary.ID}, []string{resShared.ID}, nil, true)
	if !errors.Is(err, repository.ErrResourceCleanupStillReferenced) {
		t.Fatalf("expected ErrResourceCleanupStillReferenced for remaining asset in tx, got %v", err)
	}
}

func TestDetachedCleanupPreservesCrossAdminAnnouncementImageAndAdvancesCursor(t *testing.T) {
	svc, db, _ := newResourceDeletionTestService(t)
	past := time.Now().Add(-48 * time.Hour)
	resAnn := model.Resource{
		ID: "res-cross-ann", UserID: "admin-b", Provider: "local",
		ObjectKey: "cross-ann.png", Status: model.ResourceStatusReady,
		CreatedAt: past, UpdatedAt: past,
	}
	ann := model.Announcement{
		ID: "ann-cross-1", Title: "跨管理员公告", CreatedBy: "admin-a", ImageResourceID: resAnn.ID,
	}
	resOrphan := model.Resource{
		ID: "res-orphan-after-ann", UserID: "user-c", Provider: "local",
		ObjectKey: "orphan.png", Status: model.ResourceStatusReady,
		CreatedAt: past.Add(time.Minute), UpdatedAt: past.Add(time.Minute),
	}
	for _, rec := range []any{&resAnn, &ann, &resOrphan} {
		if err := db.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
	}

	detached, err := svc.findDetachedCandidates("admin-b", []model.Resource{resAnn})
	if err != nil {
		t.Fatal(err)
	}
	if len(detached) != 0 {
		t.Fatalf("cross-admin announcement image misclassified as detached: %+v", detached)
	}

	svc.cleanupDetachedResourcesContext(t.Context())

	var count int64
	if err := db.Model(&model.Resource{}).Where("id = ?", resAnn.ID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("announcement image deleted or missing: count=%d err=%v", count, err)
	}
	if err := db.Model(&model.Resource{}).Where("id = ?", resOrphan.ID).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("orphan resource was not cleaned up: count=%d err=%v", count, err)
	}
}

func TestDetachedCleanupPreservesArkPortraitAssetResource(t *testing.T) {
	svc, db, _ := newResourceDeletionTestService(t)
	past := time.Now().Add(-48 * time.Hour)
	resPortrait := model.Resource{
		ID: "res-ark-portrait-1", UserID: "user-portrait", Provider: "local",
		ObjectKey: "portrait.png", Status: model.ResourceStatusReady,
		CreatedAt: past, UpdatedAt: past,
	}
	portrait := model.ArkPortraitAsset{
		ID: "ark-asset-1", GroupID: "group-1", UserID: "user-portrait",
		ResourceID: resPortrait.ID, Name: "版权IP", Status: "pending_review",
	}
	for _, rec := range []any{&resPortrait, &portrait} {
		if err := db.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
	}

	detached, err := svc.findDetachedCandidates("user-portrait", []model.Resource{resPortrait})
	if err != nil {
		t.Fatal(err)
	}
	if len(detached) != 0 {
		t.Fatalf("ark portrait resource misclassified as detached: %+v", detached)
	}

	svc.cleanupDetachedResourcesContext(t.Context())

	var count int64
	if err := db.Model(&model.Resource{}).Where("id = ?", resPortrait.ID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("ark portrait resource deleted or missing: count=%d err=%v", count, err)
	}

	result, err := svc.DeleteAdminResources(&model.User{ID: "admin", Role: model.UserRoleAdmin}, AdminResourceDeleteRequest{ResourceIDs: []string{resPortrait.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Blocked) != 1 || result.Blocked[0].ID != resPortrait.ID {
		t.Fatalf("expected DeleteAdminResources to block ark portrait resource, got %+v", result)
	}
}
