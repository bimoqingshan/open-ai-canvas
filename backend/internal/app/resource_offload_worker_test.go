package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"

	"gorm.io/gorm"
)

func TestResourceOffloadRedactsInitialAndRetryErrors(t *testing.T) {
	db := newSQLiteTestDB(t)
	if err := db.AutoMigrate(&model.ResourceOffloadJob{}, &model.Task{}, &model.TaskLog{}); err != nil {
		t.Fatal(err)
	}
	svc := &Service{repo: repository.New(db), dataDir: t.TempDir()}
	staged := filepath.Join(t.TempDir(), "staged.png")
	if err := os.WriteFile(staged, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	task := &model.Task{ID: "task", UserID: "owner"}
	if err := db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	res := &model.Resource{ID: "image", UserID: task.UserID, Kind: "image", MimeType: "image/png", Size: 4, Provider: "s3", ObjectKey: "image.png"}
	// 签名链接可能长于错误字段上限，脱敏后仍应保留结尾的失败原因。
	signed := "https://store.example.invalid/image?X-Amz-Signature=" + strings.Repeat("a", 1100)
	cause := errors.New("Put " + signed + ": dial tcp 192.0.2.10:443: connect: timeout")
	if err := svc.fallbackTaskMediaToLocal(task, res, staged, cause); err != nil {
		t.Fatal(err)
	}
	check := func(code, detail string) {
		t.Helper()
		var stored model.ResourceOffloadJob
		if err := db.Where("resource_id = ?", res.ID).First(&stored).Error; err != nil {
			t.Fatal(err)
		}
		if stored.Status != model.ResourceOffloadStatusPending || stored.LeaseOwner != "" || stored.LastErrorCode != code {
			t.Fatalf("offload state=%s lease=%q code=%q", stored.Status, stored.LeaseOwner, stored.LastErrorCode)
		}
		if strings.Contains(stored.LastError, "store.example.invalid") || strings.Contains(stored.LastError, "X-Amz-Signature") || strings.Contains(stored.LastError, "192.0.2.") {
			t.Error("stored offload error includes a URL or IP address")
		}
		if !strings.Contains(stored.LastError, detail) {
			t.Errorf("stored offload error lost the cause %q", detail)
		}
	}
	check(classifyStorageError(cause).Label(), "connect: timeout")
	if err := db.Model(&model.ResourceOffloadJob{}).Where("resource_id = ?", res.ID).Update("next_attempt_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	job, err := svc.repo.ClaimNextResourceOffloadJobForLocalOwner(svc.resourceOffloadLocalOwner(), "worker", time.Minute)
	if err != nil || job == nil {
		t.Fatalf("claim: %v", err)
	}
	svc.retryResourceOffload(job, "worker", "upload_failed", "Put "+signed+": write tcp 192.0.2.11:443: broken pipe")
	check("upload_failed", "broken pipe")
}

func TestCancelResourceOffloadPreservesSharedOSSObject(t *testing.T) {
	db := newSQLiteTestDB(t)
	if err := db.AutoMigrate(&model.SystemSetting{}, &model.UserOSSSetting{}, &model.StorageLocation{}, &model.Resource{}, &model.ResourceObject{}, &model.CanvasSnapshotResource{}, &model.ResourceOffloadJob{}); err != nil {
		t.Fatal(err)
	}
	svc := &Service{repo: repository.New(db), dataDir: t.TempDir()}

	deleteCalls := 0
	s3Server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleteCalls++
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer s3Server.Close()

	t.Setenv("CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS", "127.0.0.1")
	encodedOSS, err := json.Marshal(ossSettingValue{
		Enabled:         true,
		Provider:        "s3",
		Region:          "us-east-1",
		Endpoint:        s3Server.URL,
		Bucket:          "shared-bucket",
		AccessKeyID:     "ak",
		AccessKeySecret: "sk",
		PathStyle:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.SystemSetting{Key: "oss", ValueJSON: string(encodedOSS)}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.StorageLocation{
		ID:        "loc-1",
		Scope:     "platform",
		Provider:  "s3",
		ValueJSON: string(encodedOSS),
		Active:    true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	// 原资源已删除，但另一个资源仍在共享引用同一远端对象键。
	if err := db.Create(&model.Resource{
		ID:               "shared-res",
		UserID:           "user-2",
		Status:           model.ResourceStatusReady,
		Provider:         "s3",
		Endpoint:         s3Server.URL,
		Bucket:           "shared-bucket",
		StorageSettingID: "loc-1",
		ObjectKey:        "objects/shared.mp4",
	}).Error; err != nil {
		t.Fatal(err)
	}
	job := model.ResourceOffloadJob{
		ID:                     "job-1",
		ResourceID:             "deleted-res",
		UserID:                 "user-1",
		LocalObjectKey:         "local/deleted.mp4",
		TargetProvider:         "s3",
		TargetEndpoint:         s3Server.URL,
		TargetBucket:           "shared-bucket",
		TargetStorageSettingID: "loc-1",
		TargetObjectKey:        "objects/shared.mp4",
		Status:                 model.ResourceOffloadStatusProcessing,
		LeaseOwner:             "worker-1",
	}
	if err := db.Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	svc.processResourceOffloadJob(context.Background(), &job, "worker-1", map[string]bool{})
	if deleteCalls != 0 {
		t.Fatalf("expected shared OSS object not to be deleted, got %d DELETE calls", deleteCalls)
	}
	var updated model.ResourceOffloadJob
	if err := db.First(&updated, "id = ?", job.ID).Error; err != nil {
		t.Fatal(err)
	}
	if updated.Status != model.ResourceOffloadStatusCancelled {
		t.Fatalf("job status = %s, want cancelled", updated.Status)
	}

	// 无任何引用时应正常清理远端孤儿对象。
	orphanJob := model.ResourceOffloadJob{
		ID:                     "job-orphan",
		ResourceID:             "deleted-res-2",
		UserID:                 "user-1",
		LocalObjectKey:         "local/deleted-2.mp4",
		TargetProvider:         "s3",
		TargetEndpoint:         s3Server.URL,
		TargetBucket:           "shared-bucket",
		TargetStorageSettingID: "loc-1",
		TargetObjectKey:        "objects/orphan.mp4",
		Status:                 model.ResourceOffloadStatusProcessing,
		LeaseOwner:             "worker-1",
	}
	if err := db.Create(&orphanJob).Error; err != nil {
		t.Fatal(err)
	}
	svc.processResourceOffloadJob(context.Background(), &orphanJob, "worker-1", map[string]bool{})
	if deleteCalls != 1 {
		t.Fatalf("expected unreferenced OSS object to be deleted once, got %d DELETE calls", deleteCalls)
	}
}

func TestResourceOffloadSwitchMissRetriesOnLookupError(t *testing.T) {
	db := newSQLiteTestDB(t)
	if err := db.AutoMigrate(&model.SystemSetting{}, &model.StorageLocation{}, &model.Resource{}, &model.ResourceOffloadJob{}); err != nil {
		t.Fatal(err)
	}
	svc := &Service{repo: repository.New(db), dataDir: t.TempDir()}
	res := model.Resource{
		ID: "video", UserID: "user-1", Kind: "video", MimeType: "video/mp4", Size: 4,
		Status: model.ResourceStatusReady, Provider: "local", ObjectKey: "local/video.mp4",
	}
	if err := db.Create(&res).Error; err != nil {
		t.Fatal(err)
	}
	localPath := filepath.Join(svc.dataDir, "resources", res.ObjectKey)
	if err := os.MkdirAll(filepath.Dir(localPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(localPath, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS", "127.0.0.1")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/bucket/remote/video.mp4" {
			t.Errorf("unexpected object request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if data, err := io.ReadAll(r.Body); err != nil || string(data) != "data" {
			t.Errorf("uploaded body = %q, err = %v", data, err)
		}
		// 上传期间开始转码，让切换事务读到真实冲突，保留本地资源。
		if err := db.Model(&model.Resource{}).Where("id = ?", res.ID).Update("playback_status", model.PlaybackStatusProcessing).Error; err != nil {
			t.Error(err)
		}
		w.Header().Set("ETag", `"video-etag"`)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	setting, err := json.Marshal(ossSettingValue{
		Enabled: true, Provider: "s3", Region: "us-east-1", Endpoint: server.URL,
		Bucket: "bucket", AccessKeyID: "ak", AccessKeySecret: "sk", PathStyle: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.StorageLocation{ID: "loc", Scope: "platform", Provider: "s3", ValueJSON: string(setting), Active: true}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.ResourceOffloadJob{
		ID: "job", ResourceID: res.ID, UserID: res.UserID, Size: res.Size, LocalObjectKey: res.ObjectKey,
		TargetProvider: "s3", TargetEndpoint: server.URL, TargetBucket: "bucket", TargetStorageSettingID: "loc",
		TargetObjectKey: "remote/video.mp4", Status: model.ResourceOffloadStatusPending, NextAttemptAt: time.Now(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	job, err := svc.repo.ClaimNextResourceOffloadJobForLocalOwner("", "worker", time.Minute)
	if err != nil || job == nil {
		t.Fatalf("claim offload job: %v", err)
	}

	// 仅让切换事务锁定读取之后的那次复查失败，任务表仍可写入。
	failNextLookup := false
	if err := db.Callback().Query().Before("gorm:query").Register("test:offload_switch_lookup", func(tx *gorm.DB) {
		if tx.Statement.Table != "resources" {
			return
		}
		if _, locked := tx.Statement.Clauses["FOR"]; locked {
			failNextLookup = true
		} else if failNextLookup {
			failNextLookup = false
			tx.AddError(errors.New("temporary resource lookup failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	svc.processResourceOffloadJob(context.Background(), job, "worker", map[string]bool{})

	var stored model.ResourceOffloadJob
	if err := db.First(&stored, "id = ?", job.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Status != model.ResourceOffloadStatusPending || stored.LastErrorCode != "switch_check_failed" {
		t.Fatalf("status = %s, code = %q, error = %q", stored.Status, stored.LastErrorCode, stored.LastError)
	}
	if stored.LeaseOwner != "" || stored.LeaseExpiresAt != nil || !stored.NextAttemptAt.After(time.Now()) {
		t.Fatalf("lease = %q, expires = %v, next attempt = %v", stored.LeaseOwner, stored.LeaseExpiresAt, stored.NextAttemptAt)
	}
	if data, err := os.ReadFile(localPath); err != nil || string(data) != "data" {
		t.Fatalf("local fallback after retry = %q, err = %v", data, err)
	}
}

func TestCompleteResourceOffloadSwitchAtomicallyRecordsPlaybackKey(t *testing.T) {
	db := newSQLiteTestDB(t)
	if err := db.AutoMigrate(&model.Resource{}, &model.ResourceOffloadJob{}); err != nil {
		t.Fatal(err)
	}
	repo := repository.New(db)
	res := model.Resource{
		ID:                "res-1",
		UserID:            "user-1",
		Status:            model.ResourceStatusReady,
		Provider:          "local",
		ObjectKey:         "local/a.mp4",
		PlaybackStatus:    model.PlaybackStatusReady,
		PlaybackObjectKey: "local/a.playback.mp4",
	}
	if err := db.Create(&res).Error; err != nil {
		t.Fatal(err)
	}
	job := model.ResourceOffloadJob{
		ID:                     "job-2",
		ResourceID:             res.ID,
		UserID:                 res.UserID,
		LocalObjectKey:         res.ObjectKey,
		TargetProvider:         "s3",
		TargetEndpoint:         "https://oss.example.com",
		TargetBucket:           "bucket",
		TargetStorageSettingID: "loc-1",
		TargetObjectKey:        "remote/a.mp4",
		Status:                 model.ResourceOffloadStatusProcessing,
		LeaseOwner:             "worker-1",
	}
	if err := db.Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	deleteAfter := time.Now().Add(time.Hour)
	switched, err := repo.CompleteResourceOffloadSwitch(&job, "worker-1", "etag-1", deleteAfter)
	if err != nil || !switched {
		t.Fatalf("CompleteResourceOffloadSwitch() = %v, %v", switched, err)
	}
	var updatedRes model.Resource
	if err := db.First(&updatedRes, "id = ?", res.ID).Error; err != nil {
		t.Fatal(err)
	}
	if updatedRes.Provider != "s3" || updatedRes.ObjectKey != "remote/a.mp4" || updatedRes.PlaybackObjectKey != "" {
		t.Fatalf("updated resource = %#v", updatedRes)
	}
	var updatedJob model.ResourceOffloadJob
	if err := db.First(&updatedJob, "id = ?", job.ID).Error; err != nil {
		t.Fatal(err)
	}
	if updatedJob.Status != model.ResourceOffloadStatusDone || updatedJob.LocalPlaybackKey != "local/a.playback.mp4" || updatedJob.LeaseOwner != "" {
		t.Fatalf("updated job = %#v", updatedJob)
	}
}

func TestCancelResourceOffloadEnqueuesDeletionOutboxOnOSSFailure(t *testing.T) {
	db := newSQLiteTestDB(t)
	if err := db.AutoMigrate(
		&model.SystemSetting{},
		&model.UserOSSSetting{},
		&model.StorageLocation{},
		&model.Resource{},
		&model.ResourceObject{},
		&model.CanvasSnapshotResource{},
		&model.ResourceOffloadJob{},
		&model.ResourceDeletionJob{},
	); err != nil {
		t.Fatal(err)
	}
	svc := &Service{repo: repository.New(db), dataDir: t.TempDir()}

	failDelete := true
	deleteCalls := 0
	s3Server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleteCalls++
			if failDelete {
				http.Error(w, "temporary oss failure", http.StatusForbidden)
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer s3Server.Close()

	t.Setenv("CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS", "127.0.0.1")
	encodedOSS, err := json.Marshal(ossSettingValue{
		Enabled:         true,
		Provider:        "s3",
		Region:          "us-east-1",
		Endpoint:        s3Server.URL,
		Bucket:          "orphan-bucket",
		AccessKeyID:     "ak",
		AccessKeySecret: "sk",
		PathStyle:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.StorageLocation{
		ID:        "loc-fail-1",
		Scope:     "platform",
		Provider:  "s3",
		ValueJSON: string(encodedOSS),
		Active:    true,
	}).Error; err != nil {
		t.Fatal(err)
	}

	job := model.ResourceOffloadJob{
		ID:                     "job-fail-delete",
		ResourceID:             "deleted-res-fail",
		UserID:                 "user-1",
		LocalObjectKey:         "local/deleted-fail.mp4",
		TargetProvider:         "s3",
		TargetEndpoint:         s3Server.URL,
		TargetBucket:           "orphan-bucket",
		TargetStorageSettingID: "loc-fail-1",
		TargetObjectKey:        "objects/orphan-fail.mp4",
		Status:                 model.ResourceOffloadStatusProcessing,
		LeaseOwner:             "worker-1",
	}
	if err := db.Create(&job).Error; err != nil {
		t.Fatal(err)
	}

	svc.processResourceOffloadJob(context.Background(), &job, "worker-1", map[string]bool{})
	if deleteCalls != 1 {
		t.Fatalf("expected 1 DELETE attempt during cancel, got %d", deleteCalls)
	}
	var outbox []model.ResourceDeletionJob
	if err := db.Find(&outbox).Error; err != nil {
		t.Fatal(err)
	}
	if len(outbox) != 1 {
		t.Fatalf("expected 1 enqueued ResourceDeletionJob, got %d", len(outbox))
	}
	if outbox[0].ObjectKey != job.TargetObjectKey || outbox[0].Provider != "s3" || outbox[0].Bucket != "orphan-bucket" || outbox[0].StorageSettingID != "loc-fail-1" || outbox[0].UserID != "user-1" || outbox[0].ResourceID != job.ResourceID {
		t.Fatalf("unexpected outbox job: %+v", outbox[0])
	}

	// Once OSS recovers, draining the outbox retries and completes cleanup.
	failDelete = false
	svc.drainResourceDeletionJobs(1)
	if deleteCalls != 2 {
		t.Fatalf("expected outbox worker retry DELETE, got %d total calls", deleteCalls)
	}
	var remaining int64
	if err := db.Model(&model.ResourceDeletionJob{}).Count(&remaining).Error; err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("expected outbox to be drained, remaining=%d", remaining)
	}
}
