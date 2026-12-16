package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
	"yingce/backend/internal/storage"
)

func TestReserveUploadSessionSeparatesCommunityWorkVideoLimitAndAntiAbuse(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(
		&model.SystemSetting{},
		&model.AdminAuditEvent{},
		&model.CanvasProject{},
		&model.Resource{},
		&model.UploadReservation{},
		&model.UserDailyUploadUsage{},
		&model.UserStorageGrant{},
		&model.CommunityWork{},
	); err != nil {
		t.Fatal(err)
	}
	svc := New(repository.New(db), t.TempDir())
	admin := &model.User{ID: "admin-1", Role: model.UserRoleAdmin, Status: "active"}
	user := &model.User{ID: "creator-1", Username: "creator1", Role: "user", Status: "active"}
	project := &model.CanvasProject{ID: "canvas-1", UserID: user.ID, Title: "测试画布"}
	if err := svc.repo.UpsertCanvasProject(project); err != nil {
		t.Fatal(err)
	}

	policy := defaultRuntimePolicy()
	policy.Resource.ResourceUploadMB = 50
	policy.Resource.CommunityWorkVideoUploadMB = 400
	policy.Resource.CommunityWorkDailyUploadMB = 500
	policy.Resource.DailyUploadMB = 2048
	policy.Resource.StoredFileGB = 5
	if _, err := svc.UpdateRuntimePolicySetting(admin, policy); err != nil {
		t.Fatal(err)
	}

	expires := time.Now().Add(time.Hour)
	largeVideoSize := int64(300 << 20) // 300MB > 50MB normal limit, <= 400MB community limit

	// 1. 普通通道必须拦截 300MB 文件。
	if err := svc.ReserveUploadSessionWithSpec(user.ID, "sess-normal", UploadSessionSpec{
		Purpose:  UploadPurposeResource,
		Kind:     "video",
		FileName: "work.mp4",
		Size:     largeVideoSize,
	}, expires, 32); err == nil {
		t.Fatal("expected normal resource upload > 50MB to fail")
	}

	// 2. 社区视频通道缺少画布绑定 / 时长不足 / 非视频类型 / 团队空间必须拦截。
	if err := svc.ReserveUploadSessionWithSpec(user.ID, "sess-no-canvas", UploadSessionSpec{
		Purpose:    UploadPurposeCommunityWorkVideo,
		Kind:       "video",
		FileName:   "work.mp4",
		Size:       largeVideoSize,
		DurationMs: 45_000,
	}, expires, 32); err == nil {
		t.Fatal("expected community upload without canvasProjectId to fail")
	}
	if err := svc.ReserveUploadSessionWithSpec(user.ID, "sess-short", UploadSessionSpec{
		Purpose:         UploadPurposeCommunityWorkVideo,
		CanvasProjectID: project.ID,
		Kind:            "video",
		FileName:        "work.mp4",
		Size:            largeVideoSize,
		DurationMs:      10_000,
	}, expires, 32); err == nil {
		t.Fatal("expected community upload < 30s to fail")
	}
	if err := svc.ReserveUploadSessionWithSpec(user.ID, "sess-not-video", UploadSessionSpec{
		Purpose:         UploadPurposeCommunityWorkVideo,
		CanvasProjectID: project.ID,
		Kind:            "image",
		FileName:        "big.png",
		Size:            largeVideoSize,
		DurationMs:      45_000,
	}, expires, 32); err == nil {
		t.Fatal("expected community upload with non-video kind to fail")
	}

	// 3. 合法社区作品视频（300MB）可以放行。
	if err := svc.ReserveUploadSessionWithSpec(user.ID, "sess-ok-1", UploadSessionSpec{
		Purpose:         UploadPurposeCommunityWorkVideo,
		CanvasProjectID: project.ID,
		Kind:            "video",
		FileName:        "work.mp4",
		Size:            largeVideoSize,
		DurationMs:      45_000,
	}, expires, 32); err != nil {
		t.Fatalf("expected valid community video upload to succeed, got: %v", err)
	}

	// 4. 第二次再传 300MB（合计 600MB > 500MB 社区日总量上限）必须拦截防刷。
	if err := svc.ReserveUploadSessionWithSpec(user.ID, "sess-over-daily", UploadSessionSpec{
		Purpose:         UploadPurposeCommunityWorkVideo,
		CanvasProjectID: project.ID,
		Kind:            "video",
		FileName:        "work2.mp4",
		Size:            largeVideoSize,
		DurationMs:      45_000,
	}, expires, 32); err == nil {
		t.Fatal("expected second 300MB upload exceeding 500MB community daily quota to fail")
	}

	// 释放会话后，若该画布已有审核中作品，再次通过社区视频通道上传也必须拦截。
	if err := svc.ReleaseChunkUploadSession(user.ID, "sess-ok-1"); err != nil {
		t.Fatal(err)
	}
	videoRes := &model.Resource{ID: "res-v1", UserID: user.ID, Kind: "video", Status: model.ResourceStatusReady, Provider: "local", ObjectKey: "k1", MimeType: "video/mp4", Size: 1024, DurationMs: 40_000}
	coverRes := &model.Resource{ID: "res-c1", UserID: user.ID, Kind: "image", Status: model.ResourceStatusReady, Provider: "local", ObjectKey: "k2", MimeType: "image/png", Size: 1024}
	if err := svc.repo.CreateResource(videoRes); err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.CreateResource(coverRes); err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.CreateCommunityWork(&model.CommunityWork{
		ID:              "work-1",
		UserID:          user.ID,
		CanvasProjectID: project.ID,
		VideoResourceID: videoRes.ID,
		CoverResourceID: coverRes.ID,
		Title:           "已提交作品",
		Description:     "desc",
		Status:          model.CommunityWorkPending,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReserveUploadSessionWithSpec(user.ID, "sess-dup-work", UploadSessionSpec{
		Purpose:         UploadPurposeCommunityWorkVideo,
		CanvasProjectID: project.ID,
		Kind:            "video",
		FileName:        "work3.mp4",
		Size:            largeVideoSize,
		DurationMs:      45_000,
	}, expires, 32); err == nil {
		t.Fatal("expected community video upload for canvas with pending work to fail")
	}
}

func TestCompleteDirectS3UploadReusesFailedIdempotentResource(t *testing.T) {
	t.Setenv("CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS", "127.0.0.1")
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(
		&model.SystemSetting{},
		&model.StorageLocation{},
		&model.UserOSSSetting{},
		&model.Resource{},
		&model.UploadReservation{},
		&model.UserDailyUploadUsage{},
		&model.UserStorageGrant{},
	); err != nil {
		t.Fatal(err)
	}
	svc := New(repository.New(db), t.TempDir())

	// 1x1 PNG bytes so mimetype detects image/png cleanly.
	pngPayload := []byte{
		0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53, 0xde,
	}
	deletedKeys := 0
	s3Server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodHead:
			w.Header().Set("Content-Length", strconv.Itoa(len(pngPayload)))
			w.Header().Set("ETag", `"direct-etag-1"`)
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			w.Header().Set("Content-Length", strconv.Itoa(len(pngPayload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(pngPayload)
		case http.MethodDelete:
			deletedKeys++
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected", http.StatusBadRequest)
		}
	}))
	defer s3Server.Close()

	ossCfg := storage.Settings{
		Enabled:         true,
		Provider:        "s3",
		Region:          "cn-nb2",
		Endpoint:        s3Server.URL,
		Bucket:          "linghua",
		AccessKeyID:     "ak",
		AccessKeySecret: "sk",
		PathStyle:       true,
	}
	encodedOSS, err := json.Marshal(ossCfg)
	if err != nil {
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

	userID := "retry-user-1"
	idemKey := "local-file-retry-key"
	uploadKey := normalizedResourceUploadKey([]string{idemKey})
	// 先制造一条历史失败记录（占用 (user_id, upload_key) 唯一约束）。
	failedRow := &model.Resource{
		ID:               "res-failed-old",
		UserID:           userID,
		Kind:             "image",
		Status:           model.ResourceStatusFailed,
		Provider:         "s3",
		Endpoint:         s3Server.URL,
		Bucket:           "linghua",
		StorageSettingID: "loc-1",
		ObjectKey:        "old/failed.png",
		MimeType:         "image/png",
		Size:             int64(len(pngPayload)),
		UploadKey:        uploadKey,
		Error:            "SignatureDoesNotMatch",
	}
	if err := db.Create(failedRow).Error; err != nil {
		t.Fatal(err)
	}

	if err := svc.ReserveChunkUploadSession(userID, "sess-direct-retry", int64(len(pngPayload)), time.Now().Add(time.Hour), 32); err != nil {
		t.Fatal(err)
	}
	res, err := svc.CompleteDirectS3ResourceUpload(context.Background(), userID, "sess-direct-retry", DirectS3CompleteInput{
		FileName:         "retry.png",
		Kind:             "image",
		MimeType:         "image/png",
		Size:             int64(len(pngPayload)),
		IdempotencyKey:   idemKey,
		Purpose:          UploadPurposeResource,
		StorageSettingID: "loc-1",
		Provider:         "s3",
		Endpoint:         s3Server.URL,
		Bucket:           "linghua",
		ObjectKey:        "new/retry.png",
		Multipart:        false,
	})
	if err != nil {
		t.Fatalf("expected direct retry over failed upload_key to succeed, got: %v", err)
	}
	if res.ID != failedRow.ID || res.Status != model.ResourceStatusReady || res.Error != "" || res.ObjectKey != "new/retry.png" || deletedKeys != 1 {
		t.Fatalf("unexpected recovered resource: %+v deletedKeys=%d", res, deletedKeys)
	}

	// 再次用相同幂等键提交应直接复用已就绪记录并清理重复对象。
	if err := svc.ReserveChunkUploadSession(userID, "sess-direct-dup", int64(len(pngPayload)), time.Now().Add(time.Hour), 32); err != nil {
		t.Fatal(err)
	}
	res2, err := svc.CompleteDirectS3ResourceUpload(context.Background(), userID, "sess-direct-dup", DirectS3CompleteInput{
		FileName:         "retry.png",
		Kind:             "image",
		MimeType:         "image/png",
		Size:             int64(len(pngPayload)),
		IdempotencyKey:   idemKey,
		Purpose:          UploadPurposeResource,
		StorageSettingID: "loc-1",
		Provider:         "s3",
		Endpoint:         s3Server.URL,
		Bucket:           "linghua",
		ObjectKey:        "new/dup.png",
		Multipart:        false,
	})
	if err != nil || res2.ID != failedRow.ID || deletedKeys != 2 {
		t.Fatalf("duplicate ready retry res2=%+v deletedKeys=%d err=%v", res2, deletedKeys, err)
	}
}
