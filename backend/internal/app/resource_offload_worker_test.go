package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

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
