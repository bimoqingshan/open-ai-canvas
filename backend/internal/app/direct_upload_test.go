package app

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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
	videoRes := &model.Resource{ID: "res-v1", UserID: user.ID, Kind: "video", Status: model.ResourceStatusReady, Provider: "local", ObjectKey: "k1", MimeType: "video/mp4", Size: largeVideoSize, DurationMs: 40_000, UploadKey: normalizedResourceUploadKey([]string{"work-key"})}
	coverRes := &model.Resource{ID: "res-c1", UserID: user.ID, Kind: "image", Status: model.ResourceStatusReady, Provider: "local", ObjectKey: "k2", MimeType: "image/png", Size: 1024}
	if err := svc.repo.CreateResource(videoRes); err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.CreateResource(coverRes); err != nil {
		t.Fatal(err)
	}
	replay := UploadSessionSpec{
		Purpose: UploadPurposeCommunityWorkVideo, CanvasProjectID: project.ID,
		Kind: "video", Size: videoRes.Size, DurationMs: videoRes.DurationMs, IdempotencyKey: "work-key",
	}
	if err := svc.ReserveUploadSessionWithSpec(user.ID, "work-replay", replay, expires, 32); err != nil {
		t.Fatalf("community replay of already charged video: %v", err)
	}
	if used, err := svc.repo.CommunityVideoDailyUsedBytes(user.ID, time.Now()); err != nil || used != videoRes.Size {
		t.Fatalf("community usage during replay=%d err=%v", used, err)
	}
	newVideo := replay
	newVideo.IdempotencyKey = "different-work-key"
	if err := svc.ReserveUploadSessionWithSpec(user.ID, "other-work", newVideo, expires, 32); err == nil {
		t.Fatal("different video must still respect community quota")
	}
	if err := svc.ReleaseChunkUploadSession(user.ID, "work-replay"); err != nil {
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
		IdempotencyKey:  "work-key",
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
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("ETag", `"direct-etag-1"`)
			w.WriteHeader(http.StatusOK)
		case http.MethodPut:
			if r.Header.Get("X-Amz-Copy-Source") != "" {
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`<CopyObjectResult><ETag>"direct-etag-1"</ETag></CopyObjectResult>`))
				return
			}
			http.Error(w, "unexpected", http.StatusBadRequest)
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

	spec := UploadSessionSpec{IdempotencyKey: idemKey, Size: int64(len(pngPayload))}
	if err := svc.ReserveUploadSessionWithSpec(userID, "sess-direct-retry", spec, time.Now().Add(time.Hour), 32); err != nil {
		t.Fatal(err)
	}
	if pending, err := svc.repo.UserPendingUploadReservationBytes(userID); err != nil || pending != spec.Size {
		t.Fatalf("failed resource retry pending bytes=%d err=%v", pending, err)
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
	if err := svc.ReserveUploadSessionWithSpec(userID, "sess-direct-dup", spec, time.Now().Add(time.Hour), 32); err != nil {
		t.Fatal(err)
	}
	if used, err := svc.repo.DailyUploadBytes(userID, time.Now().UTC().Format("2006-01-02")); err != nil || used != spec.Size {
		t.Fatalf("ready resource retry daily bytes=%d err=%v", used, err)
	}
	duplicateInput := DirectS3CompleteInput{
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
	}
	res2, err := svc.CompleteDirectS3ResourceUpload(context.Background(), userID, "sess-direct-dup", duplicateInput)
	if err != nil || res2.ID != failedRow.ID || deletedKeys != 2 {
		t.Fatalf("duplicate ready retry res2=%+v deletedKeys=%d err=%v", res2, deletedKeys, err)
	}
	if err := svc.ReserveUploadSessionWithSpec(userID, "sess-direct-lost", spec, time.Now().Add(time.Hour), 1); err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.DeleteResource(userID, res.ID); err != nil {
		t.Fatal(err)
	}
	duplicateInput.ObjectKey = "new/lost.png"
	if _, err := svc.CompleteDirectS3ResourceUpload(context.Background(), userID, "sess-direct-lost", duplicateInput); err == nil || deletedKeys != 3 {
		t.Fatalf("lost ready resource must reject replay and delete duplicate, deletedKeys=%d err=%v", deletedKeys, err)
	}
	if got, err := svc.resourceForUploadKey(userID, uploadKey); err != nil || got != nil {
		t.Fatalf("unexpected replacement resource=%+v err=%v", got, err)
	}
}

func TestCompleteDirectS3UploadEnqueuesDeletionOutboxWhenSupersededDeleteFails(t *testing.T) {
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
		&model.ResourceObject{},
		&model.CanvasSnapshotResource{},
		&model.ResourceDeletionJob{},
		&model.UploadReservation{},
		&model.UserDailyUploadUsage{},
		&model.UserStorageGrant{},
	); err != nil {
		t.Fatal(err)
	}
	svc := New(repository.New(db), t.TempDir())

	pngPayload := []byte{
		0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53, 0xde,
	}
	failDelete := true
	deleteCalls := 0
	s3Server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodHead:
			w.Header().Set("Content-Length", strconv.Itoa(len(pngPayload)))
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("ETag", `"direct-etag-outbox"`)
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			w.Header().Set("Content-Length", strconv.Itoa(len(pngPayload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(pngPayload)
		case http.MethodDelete:
			deleteCalls++
			if failDelete {
				http.Error(w, "oss unavailable", http.StatusForbidden)
				return
			}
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
		ID:        "loc-outbox",
		Scope:     "platform",
		Provider:  "s3",
		ValueJSON: string(encodedOSS),
		Active:    true,
	}).Error; err != nil {
		t.Fatal(err)
	}

	userID := "retry-user-outbox"
	idemKey := "local-file-retry-outbox"
	uploadKey := normalizedResourceUploadKey([]string{idemKey})
	failedRow := &model.Resource{
		ID:               "res-failed-outbox",
		UserID:           userID,
		Kind:             "image",
		Status:           model.ResourceStatusFailed,
		Provider:         "s3",
		Endpoint:         s3Server.URL,
		Bucket:           "linghua",
		StorageSettingID: "loc-outbox",
		ObjectKey:        "old/superseded-fail.png",
		MimeType:         "image/png",
		Size:             int64(len(pngPayload)),
		UploadKey:        uploadKey,
		Error:            "previous failure",
	}
	if err := db.Create(failedRow).Error; err != nil {
		t.Fatal(err)
	}

	if err := svc.ReserveChunkUploadSession(userID, "sess-direct-outbox", int64(len(pngPayload)), time.Now().Add(time.Hour), 32); err != nil {
		t.Fatal(err)
	}
	res, err := svc.CompleteDirectS3ResourceUpload(context.Background(), userID, "sess-direct-outbox", DirectS3CompleteInput{
		FileName:         "retry.png",
		Kind:             "image",
		MimeType:         "image/png",
		Size:             int64(len(pngPayload)),
		IdempotencyKey:   idemKey,
		Purpose:          UploadPurposeResource,
		StorageSettingID: "loc-outbox",
		Provider:         "s3",
		Endpoint:         s3Server.URL,
		Bucket:           "linghua",
		ObjectKey:        "new/retry-outbox.png",
		Multipart:        false,
	})
	if err != nil {
		t.Fatalf("expected upload completion to succeed even when superseded delete fails, got: %v", err)
	}
	if res.ID != failedRow.ID || res.ObjectKey != "new/retry-outbox.png" || deleteCalls != 1 {
		t.Fatalf("unexpected resource=%+v deleteCalls=%d", res, deleteCalls)
	}

	var jobs []model.ResourceDeletionJob
	if err := db.Find(&jobs).Error; err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 {
		t.Fatalf("expected 1 enqueued ResourceDeletionJob, got %d", len(jobs))
	}
	if jobs[0].ObjectKey != "old/superseded-fail.png" || jobs[0].Provider != "s3" || jobs[0].Bucket != "linghua" || jobs[0].StorageSettingID != "loc-outbox" || jobs[0].UserID != userID {
		t.Fatalf("unexpected outbox job: %+v", jobs[0])
	}

	// Draining outbox after OSS recovery deletes the superseded object and clears the job.
	failDelete = false
	svc.drainResourceDeletionJobs(1)
	if deleteCalls != 2 {
		t.Fatalf("expected outbox retry DELETE, got %d total calls", deleteCalls)
	}
	var remaining int64
	if err := db.Model(&model.ResourceDeletionJob{}).Count(&remaining).Error; err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("expected outbox to be drained, remaining=%d", remaining)
	}
}

func makeSyntheticMP4Bytes(timescale, duration uint32, mdatSize int, moovAtTail bool) []byte {
	ftyp := make([]byte, 24)
	binary.BigEndian.PutUint32(ftyp[0:4], 24)
	copy(ftyp[4:8], "ftyp")
	copy(ftyp[8:12], "isom")
	binary.BigEndian.PutUint32(ftyp[12:16], 0x200)
	copy(ftyp[16:20], "isom")
	copy(ftyp[20:24], "mp41")

	mvhdBody := make([]byte, 100) // version 0 mvhd body
	mvhdBody[0] = 0
	binary.BigEndian.PutUint32(mvhdBody[12:16], timescale)
	binary.BigEndian.PutUint32(mvhdBody[16:20], duration)
	mvhd := make([]byte, 8+len(mvhdBody))
	binary.BigEndian.PutUint32(mvhd[0:4], uint32(len(mvhd)))
	copy(mvhd[4:8], "mvhd")
	copy(mvhd[8:], mvhdBody)

	moov := make([]byte, 8+len(mvhd))
	binary.BigEndian.PutUint32(moov[0:4], uint32(len(moov)))
	copy(moov[4:8], "moov")
	copy(moov[8:], mvhd)

	mdat := make([]byte, 8+mdatSize)
	binary.BigEndian.PutUint32(mdat[0:4], uint32(len(mdat)))
	copy(mdat[4:8], "mdat")

	var buf bytes.Buffer
	buf.Write(ftyp)
	if moovAtTail {
		buf.Write(mdat)
		buf.Write(moov)
	} else {
		buf.Write(moov)
		buf.Write(mdat)
	}
	return buf.Bytes()
}

func TestCompleteDirectS3CommunityVideoValidationAndMultipartOrphanCleanup(t *testing.T) {
	t.Setenv("CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS", "127.0.0.1")
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(
		&model.SystemSetting{},
		&model.AdminAuditEvent{},
		&model.CanvasProject{},
		&model.CommunityWork{},
		&model.StorageLocation{},
		&model.UserOSSSetting{},
		&model.Resource{},
		&model.UploadReservation{},
		&model.UserDailyUploadUsage{},
		&model.UserStorageGrant{},
		&model.DirectUploadSession{},
	); err != nil {
		t.Fatal(err)
	}
	svc := New(repository.New(db), t.TempDir())

	var mu sync.Mutex
	objects := map[string][]byte{
		"video/bogus.mp4":      bytes.Repeat([]byte{0x01, 0x02, 0x03, 0x04}, 64),
		"video/short.mp4":      makeSyntheticMP4Bytes(1000, 10_000, 1024, false),
		"video/tail-valid.mp4": makeSyntheticMP4Bytes(1000, 45_000, 2048, true),
		"video/multipart.mp4":  makeSyntheticMP4Bytes(1000, 5_000, 1024, false),
		"video/orphan.mp4":     makeSyntheticMP4Bytes(1000, 45_000, 128, false),
	}
	deletedKeys := map[string]int{}
	failDelete := map[string]bool{"video/multipart.mp4": true}
	failHead := map[string]int{}

	s3Server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/linghua/")
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodPost:
			if r.URL.Query().Get("uploadId") != "" {
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`<CompleteMultipartUploadResult><ETag>"mp-etag-1"</ETag></CompleteMultipartUploadResult>`))
				return
			}
		case http.MethodPut:
			if r.Header.Get("X-Amz-Copy-Source") != "" {
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`<CopyObjectResult><ETag>"etag-1"</ETag></CopyObjectResult>`))
				return
			}
		case http.MethodHead:
			if failHead[key] > 0 {
				failHead[key]--
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			data, ok := objects[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("ETag", `"etag-1"`)
			w.WriteHeader(http.StatusOK)
			return
		case http.MethodGet:
			data, ok := objects[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			rangeHdr := r.Header.Get("Range")
			start, end := 0, len(data)-1
			if strings.HasPrefix(rangeHdr, "bytes=") {
				parts := strings.Split(strings.TrimPrefix(rangeHdr, "bytes="), "-")
				if len(parts) == 2 {
					if s, err := strconv.Atoi(parts[0]); err == nil {
						start = s
					}
					if e, err := strconv.Atoi(parts[1]); err == nil && e < end {
						end = e
					}
				}
			}
			if start >= len(data) {
				w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
				return
			}
			slice := data[start : end+1]
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
			w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(slice)
			return
		case http.MethodDelete:
			if r.URL.Query().Get("uploadId") != "" {
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`<Error><Code>NoSuchUpload</Code><Message>already completed</Message></Error>`))
				return
			}
			if failDelete[key] {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			deletedKeys[key]++
			delete(objects, key)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.Error(w, "unexpected", http.StatusBadRequest)
	}))
	defer s3Server.Close()

	ossCfg := storage.Settings{
		Enabled: true, Provider: "s3", Region: "cn-nb2",
		Endpoint: s3Server.URL, Bucket: "linghua",
		AccessKeyID: "ak", AccessKeySecret: "sk", PathStyle: true,
	}
	encodedOSS, _ := json.Marshal(ossCfg)
	if err := db.Create(&model.StorageLocation{ID: "loc-1", Scope: "platform", Provider: "s3", ValueJSON: string(encodedOSS), Active: true}).Error; err != nil {
		t.Fatal(err)
	}
	userID := "creator-s3"
	if err := svc.repo.UpsertCanvasProject(&model.CanvasProject{ID: "c-1", UserID: userID, Title: "作品"}); err != nil {
		t.Fatal(err)
	}

	reserve := func(sessID string, size int64) {
		t.Helper()
		if err := svc.ReserveUploadSessionWithSpec(userID, sessID, UploadSessionSpec{
			Purpose: UploadPurposeCommunityWorkVideo, CanvasProjectID: "c-1",
			Kind: "video", FileName: "v.mp4", MimeType: "video/mp4", Size: size, DurationMs: 45_000,
		}, time.Now().Add(time.Hour), 32); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Disguised octet-stream must be rejected (no fallback to input.MimeType) and deleted.
	reserve("sess-bogus", int64(len(objects["video/bogus.mp4"])))
	if _, err := svc.CompleteDirectS3ResourceUpload(context.Background(), userID, "sess-bogus", DirectS3CompleteInput{
		FileName: "bogus.mp4", Kind: "video", MimeType: "video/mp4", Size: int64(len(objects["video/bogus.mp4"])),
		DurationMs: 45_000, Purpose: UploadPurposeCommunityWorkVideo,
		StorageSettingID: "loc-1", Provider: "s3", Endpoint: s3Server.URL, Bucket: "linghua", ObjectKey: "video/bogus.mp4",
	}); err == nil {
		t.Fatal("expected octet-stream payload disguised as video/mp4 to be rejected")
	}
	if deletedKeys["video/bogus.mp4"] != 1 {
		t.Fatalf("expected bogus object to be deleted, deleted=%d", deletedKeys["video/bogus.mp4"])
	}

	// 2. Short MP4 (10s in mvhd) claiming 45s must be rejected and deleted.
	reserve("sess-short", int64(len(objects["video/short.mp4"])))
	if _, err := svc.CompleteDirectS3ResourceUpload(context.Background(), userID, "sess-short", DirectS3CompleteInput{
		FileName: "short.mp4", Kind: "video", MimeType: "video/mp4", Size: int64(len(objects["video/short.mp4"])),
		DurationMs: 45_000, Purpose: UploadPurposeCommunityWorkVideo,
		StorageSettingID: "loc-1", Provider: "s3", Endpoint: s3Server.URL, Bucket: "linghua", ObjectKey: "video/short.mp4",
	}); err == nil {
		t.Fatal("expected 10s MP4 claiming 45s to be rejected")
	}
	if deletedKeys["video/short.mp4"] != 1 {
		t.Fatalf("expected short video object to be deleted, deleted=%d", deletedKeys["video/short.mp4"])
	}

	// 3. Valid MP4 with moov/mvhd at tail (45s) succeeds and stores server-probed 45_000 ms.
	reserve("sess-valid", int64(len(objects["video/tail-valid.mp4"])))
	res, err := svc.CompleteDirectS3ResourceUpload(context.Background(), userID, "sess-valid", DirectS3CompleteInput{
		FileName: "tail-valid.mp4", Kind: "video", MimeType: "video/mp4", Size: int64(len(objects["video/tail-valid.mp4"])),
		DurationMs: 99_000, Purpose: UploadPurposeCommunityWorkVideo,
		StorageSettingID: "loc-1", Provider: "s3", Endpoint: s3Server.URL, Bucket: "linghua", ObjectKey: "video/tail-valid.mp4",
	})
	if err != nil {
		t.Fatalf("expected valid tail-moov MP4 to succeed, got: %v", err)
	}
	if res.DurationMs != 45_000 {
		t.Fatalf("probed durationMs = %d, want 45000", res.DurationMs)
	}

	// 4. Multipart Complete succeeds, DB session is immediately marked finalized (Multipart=false, S3UploadID=""),
	// subsequent validation fails and immediate delete fails transiently -> expired cleanup deletes finalized object.
	mpSize := int64(len(objects["video/multipart.mp4"]))
	reserve("sess-mp", mpSize)
	if err := svc.RecordDirectS3UploadSession(&model.DirectUploadSession{
		ID: "sess-mp", UserID: userID, StorageSettingID: "loc-1", Provider: "s3",
		Endpoint: s3Server.URL, Bucket: "linghua", ObjectKey: "video/multipart.mp4",
		Multipart: true, S3UploadID: "upload-id-mp", ExpiresAt: time.Now().Add(-time.Minute), CreatedAt: time.Now().Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CompleteDirectS3ResourceUpload(context.Background(), userID, "sess-mp", DirectS3CompleteInput{
		FileName: "mp.mp4", Kind: "video", MimeType: "video/mp4", Size: mpSize,
		DurationMs: 45_000, Purpose: UploadPurposeCommunityWorkVideo,
		StorageSettingID: "loc-1", Provider: "s3", Endpoint: s3Server.URL, Bucket: "linghua", ObjectKey: "video/multipart.mp4",
		Multipart: true, S3UploadID: "upload-id-mp", ExpectedPartCount: 1,
		Parts: []DirectS3CompletedPart{{PartNumber: 1, ETag: `"p1"`}},
	}); err == nil {
		t.Fatal("expected 5s multipart MP4 to fail duration validation")
	}
	persisted, err := svc.repo.DirectUploadSessionForUser(userID, "sess-mp")
	if err != nil {
		t.Fatalf("expected failed cleanup to keep persisted session for retry: %v", err)
	}
	if persisted.Multipart || persisted.S3UploadID != "" {
		t.Fatalf("expected persisted session to clear multipart/uploadId after completion, got %+v", persisted)
	}
	// Re-enable delete on S3 so expired session cleanup can reclaim the finalized object.
	mu.Lock()
	delete(failDelete, "video/multipart.mp4")
	mu.Unlock()
	// Also test NoSuchUpload fallback when session still had Multipart=true & S3UploadID!="".
	if err := svc.RecordDirectS3UploadSession(&model.DirectUploadSession{
		ID: "sess-orphan", UserID: userID, StorageSettingID: "loc-1", Provider: "s3",
		Endpoint: s3Server.URL, Bucket: "linghua", ObjectKey: "video/orphan.mp4",
		Multipart: true, S3UploadID: "upload-id-already-done", ExpiresAt: time.Now().Add(-time.Minute), CreatedAt: time.Now().Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	svc.cleanupExpiredDirectS3UploadSessions(context.Background())
	if deletedKeys["video/multipart.mp4"] != 1 || deletedKeys["video/orphan.mp4"] != 1 {
		t.Fatalf("expected expired cleanup to delete both finalized objects, deleted=%v", deletedKeys)
	}

	// 5. Transient HeadS3Object 500 error after multipart completion must NOT delete the finalized S3 object
	// or clear the persisted session, allowing subsequent retry to succeed.
	objects["video/transient-head.mp4"] = makeSyntheticMP4Bytes(1000, 45_000, 2048, true)
	transientSize := int64(len(objects["video/transient-head.mp4"]))
	reserve("sess-transient-head", transientSize)
	if err := svc.RecordDirectS3UploadSession(&model.DirectUploadSession{
		ID: "sess-transient-head", UserID: userID, StorageSettingID: "loc-1", Provider: "s3",
		Endpoint: s3Server.URL, Bucket: "linghua", ObjectKey: "video/transient-head.mp4",
		Multipart: true, S3UploadID: "upload-id-th", ExpectedPartCount: 1, ExpiresAt: time.Now().Add(time.Hour), CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	failHead["video/transient-head.mp4"] = 5
	mu.Unlock()
	if _, err := svc.CompleteDirectS3ResourceUpload(context.Background(), userID, "sess-transient-head", DirectS3CompleteInput{
		FileName: "th.mp4", Kind: "video", MimeType: "video/mp4", Size: transientSize,
		DurationMs: 45_000, Purpose: UploadPurposeCommunityWorkVideo,
		StorageSettingID: "loc-1", Provider: "s3", Endpoint: s3Server.URL, Bucket: "linghua", ObjectKey: "video/transient-head.mp4",
		Multipart: true, S3UploadID: "upload-id-th", ExpectedPartCount: 1,
		Parts: []DirectS3CompletedPart{{PartNumber: 1, ETag: `"p1"`}}, RequirePersistedSession: true,
	}); err == nil {
		t.Fatal("expected transient HeadS3Object 500 error to fail first attempt")
	}
	if deletedKeys["video/transient-head.mp4"] != 0 {
		t.Fatalf("transient HeadS3Object error deleted finalized object! deleted=%d", deletedKeys["video/transient-head.mp4"])
	}
	retryRes, err := svc.CompleteDirectS3ResourceUpload(context.Background(), userID, "sess-transient-head", DirectS3CompleteInput{
		FileName: "th.mp4", Kind: "video", MimeType: "video/mp4", Size: transientSize,
		DurationMs: 45_000, Purpose: UploadPurposeCommunityWorkVideo,
		StorageSettingID: "loc-1", Provider: "s3", Endpoint: s3Server.URL, Bucket: "linghua", ObjectKey: "video/transient-head.mp4",
		Multipart: true, S3UploadID: "upload-id-th", ExpectedPartCount: 1,
		Parts: []DirectS3CompletedPart{{PartNumber: 1, ETag: `"p1"`}}, RequirePersistedSession: true,
	})
	if err != nil || retryRes == nil || retryRes.Status != model.ResourceStatusReady {
		t.Fatalf("expected retry after transient HeadS3Object error to succeed, got res=%+v err=%v", retryRes, err)
	}
}

func TestCommunityDailyQuotaDoesNotResetAfterVideoDeletion(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(
		&model.SystemSetting{},
		&model.AdminAuditEvent{},
		&model.CanvasProject{},
		&model.CommunityWork{},
		&model.Resource{},
		&model.UploadReservation{},
		&model.UserDailyUploadUsage{},
		&model.UserStorageGrant{},
	); err != nil {
		t.Fatal(err)
	}
	svc := New(repository.New(db), t.TempDir())
	admin := &model.User{ID: "admin-1", Role: model.UserRoleAdmin, Status: "active"}
	userID := "creator-mono"
	if err := svc.repo.UpsertCanvasProject(&model.CanvasProject{ID: "canvas-mono", UserID: userID, Title: "画布"}); err != nil {
		t.Fatal(err)
	}
	policy := defaultRuntimePolicy()
	policy.Resource.CommunityWorkVideoUploadMB = 400
	policy.Resource.CommunityWorkDailyUploadMB = 500
	policy.Resource.DailyUploadMB = 2048
	policy.Resource.StoredFileGB = 5
	if _, err := svc.UpdateRuntimePolicySetting(admin, policy); err != nil {
		t.Fatal(err)
	}

	size := int64(300 << 20)
	if err := svc.ReserveUploadSessionWithSpec(userID, "sess-1", UploadSessionSpec{
		Purpose: UploadPurposeCommunityWorkVideo, CanvasProjectID: "canvas-mono",
		Kind: "video", FileName: "v1.mp4", Size: size, DurationMs: 45_000,
	}, time.Now().Add(time.Hour), 32); err != nil {
		t.Fatal(err)
	}
	res := &model.Resource{
		ID: "vid-1", UserID: userID, Kind: "video", Status: model.ResourceStatusReady,
		Provider: "local", ObjectKey: "u/v1.mp4", MimeType: "video/mp4", Size: size, DurationMs: 45_000,
	}
	if err := svc.saveResourceWithinStorageLimit(res, "sess-1"); err != nil {
		t.Fatal(err)
	}
	// Delete the uploaded video row: monotonic video daily usage must remain.
	if err := db.Delete(&model.Resource{}, "id = ?", res.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.ReserveUploadSessionWithSpec(userID, "sess-2", UploadSessionSpec{
		Purpose: UploadPurposeCommunityWorkVideo, CanvasProjectID: "canvas-mono",
		Kind: "video", FileName: "v2.mp4", Size: size, DurationMs: 45_000,
	}, time.Now().Add(time.Hour), 32); err == nil {
		t.Fatal("expected community daily quota to stay enforced after deleting uploaded video")
	}
}

func TestRetryStoredResourceRespectsCommunityPurposeLimitAndCleansUpOnCommitError(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(
		&model.SystemSetting{},
		&model.AdminAuditEvent{},
		&model.Resource{},
		&model.CanvasSnapshotResource{},
		&model.UploadReservation{},
		&model.UserDailyUploadUsage{},
		&model.UserStorageGrant{},
		&model.UserStorageState{},
		&model.UserDailyActivity{},
	); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	svc := New(repository.New(db), dataDir)
	admin := &model.User{ID: "admin-1", Role: model.UserRoleAdmin, Status: "active"}
	userID := "retry-video-user"

	policy := defaultRuntimePolicy()
	policy.Resource.ResourceUploadMB = 1
	policy.Resource.CommunityWorkVideoUploadMB = 10
	policy.Resource.CommunityWorkDailyUploadMB = 20
	policy.Resource.DailyUploadMB = 100
	policy.Resource.StoredFileGB = 1
	if _, err := svc.UpdateRuntimePolicySetting(admin, policy); err != nil {
		t.Fatal(err)
	}

	// Build a 2MB valid MP4 (> ResourceUploadMB=1MB, <= CommunityWorkVideoUploadMB=10MB).
	mp4Data := makeSyntheticMP4Bytes(1000, 45_000, 2<<20, false)
	uploadKey := normalizedResourceUploadKey([]string{"retry-community-key"})
	failed := &model.Resource{
		ID: "res-retry-comm", UserID: userID, Kind: "video", Status: model.ResourceStatusFailed,
		Provider: "local", ObjectKey: "users/" + userID + "/video/retry.mp4",
		MimeType: "video/mp4", Size: int64(len(mp4Data)), UploadKey: uploadKey,
	}
	if err := db.Create(failed).Error; err != nil {
		t.Fatal(err)
	}

	// 1. Retrying under UploadPurposeCommunityWorkVideo succeeds despite > ResourceUploadMB (1MB).
	res, err := svc.uploadResourceFileWithPurpose(userID, "", UploadPurposeCommunityWorkVideo, "retry.mp4", int64(len(mp4Data)), "video", 0, 0, 45_000, bytes.NewReader(mp4Data), "retry-community-key")
	if err != nil {
		t.Fatalf("expected community video retry > ResourceUploadMB to succeed, got: %v", err)
	}
	if res.Status != model.ResourceStatusReady {
		t.Fatalf("expected ready resource, got %s", res.Status)
	}

	// 2. When saveResourceWithinStorageLimit fails (storage capacity full), retry must delete newly written physical file.
	if err := db.Create(&model.Resource{
		ID: "res-fill", UserID: userID, Kind: "file", Status: model.ResourceStatusReady,
		Provider: "local", ObjectKey: "users/" + userID + "/file/fill.bin",
		MimeType: "application/octet-stream", Size: (1 << 30) - 1024,
	}).Error; err != nil {
		t.Fatal(err)
	}
	cleanupKey := normalizedResourceUploadKey([]string{"retry-cleanup-key"})
	failed2 := &model.Resource{
		ID: "res-retry-cleanup", UserID: userID, Kind: "video", Status: model.ResourceStatusFailed,
		Provider: "local", ObjectKey: "users/" + userID + "/video/cleanup.mp4",
		MimeType: "video/mp4", Size: int64(len(mp4Data)), UploadKey: cleanupKey,
	}
	if err := db.Create(failed2).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.uploadResourceFileWithPurpose(userID, "", UploadPurposeCommunityWorkVideo, "cleanup.mp4", int64(len(mp4Data)), "video", 0, 0, 45_000, bytes.NewReader(mp4Data), "retry-cleanup-key"); err == nil {
		t.Fatal("expected retry to fail when storage capacity is full")
	}
	physicalPath := filepath.Join(dataDir, "resources", filepath.FromSlash(failed2.ObjectKey))
	if _, statErr := os.Stat(physicalPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected newly stored physical file to be cleaned up after commit failure, statErr=%v", statErr)
	}
}

func TestSubmitCommunityWorkBackfillsUnknownDurationMs(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(
		&model.User{},
		&model.CanvasProject{},
		&model.CanvasShare{},
		&model.Resource{},
		&model.CommunityWork{},
		&model.CreatorChallenge{},
	); err != nil {
		t.Fatal(err)
	}
	svc := New(repository.New(db), t.TempDir())
	actor := &model.User{ID: "creator-backfill", Username: "creator_bf", Role: "user", Status: "active"}
	project := &model.CanvasProject{ID: "canvas-bf", UserID: actor.ID, Title: "回填时长画布"}
	video := &model.Resource{
		ID: "res-video-0", UserID: actor.ID, Kind: "video", Status: model.ResourceStatusReady,
		Provider: "local", ObjectKey: "users/creator-backfill/video/v.mp4", MimeType: "video/mp4",
		Size: 9 << 20, DurationMs: 0,
	}
	cover := &model.Resource{
		ID: "res-cover-0", UserID: actor.ID, Kind: "image", Status: model.ResourceStatusReady,
		Provider: "local", ObjectKey: "users/creator-backfill/image/c.png", MimeType: "image/png",
		Size: 1024,
	}
	for _, rec := range []any{actor, project, video, cover} {
		if err := db.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
	}

	StubStoredResourceMediaDurationForTest(t, 45_000)

	work, err := svc.SubmitCommunityWorkContext(context.Background(), actor, CommunityWorkSubmission{
		CanvasProjectID: project.ID,
		VideoResourceID: video.ID,
		CoverResourceID: cover.ID,
		Title:           "非 faststart 视频作品",
		Description:     "验证未回填时长或 >8MB 非 faststart 视频可正常投稿",
		TermsAccepted:   true,
	})
	if err != nil {
		t.Fatalf("SubmitCommunityWorkContext() error = %v", err)
	}
	if work == nil || work.VideoResourceID != video.ID {
		t.Fatalf("unexpected work: %+v", work)
	}
	var updated model.Resource
	if err := db.First(&updated, "id = ?", video.ID).Error; err != nil {
		t.Fatal(err)
	}
	if updated.DurationMs != 45_000 {
		t.Fatalf("updated DurationMs = %d, want 45000", updated.DurationMs)
	}
}

func TestConsumeDirectUploadFallbackCleansUpAndChecksUTCDay(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(
		&model.DirectUploadSession{},
		&model.UploadReservation{},
		&model.UserDailyUploadUsage{},
	); err != nil {
		t.Fatal(err)
	}
	svc := New(repository.New(db), t.TempDir())
	ctx := context.Background()
	now := time.Now().UTC()
	today := now.Format("2006-01-02")

	seed := func(id, userID, purpose string, createdAt, expiresAt time.Time) {
		t.Helper()
		if err := db.Create(&model.UploadReservation{
			ID: id, UserID: userID, Size: 1024, Day: createdAt.UTC().Format("2006-01-02"), ExpiresAt: expiresAt,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.DirectUploadSession{
			ID: id, UserID: userID, Purpose: purpose, Kind: "image", Size: 1024,
			CreatedAt: createdAt, ExpiresAt: expiresAt,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	assertExists := func(id string, want bool) {
		t.Helper()
		var sessCount, resCount int64
		db.Model(&model.DirectUploadSession{}).Where("id = ?", id).Count(&sessCount)
		db.Model(&model.UploadReservation{}).Where("id = ?", id).Count(&resCount)
		wantCount := int64(0)
		if want {
			wantCount = 1
		}
		if sessCount != wantCount || resCount != wantCount {
			t.Fatalf("session %s: direct_upload_sessions=%d upload_reservations=%d, want %d", id, sessCount, resCount, wantCount)
		}
	}

	// 1. 当日未过期的 resource 会话应清理并返回 true。
	seed("fb-resource-today", "user-a", UploadPurposeResource, now, now.Add(time.Hour))
	if !svc.ConsumeDirectUploadFallback(ctx, "user-a", "fb-resource-today", UploadPurposeResource) {
		t.Fatal("expected same-day resource fallback to return true")
	}
	assertExists("fb-resource-today", false)

	// 2. 当日未过期的 community_work_video 会话应清理并返回 true。
	seed("fb-community-today", "user-a", UploadPurposeCommunityWorkVideo, now, now.Add(time.Hour))
	if !svc.ConsumeDirectUploadFallback(ctx, "user-a", "fb-community-today", UploadPurposeCommunityWorkVideo) {
		t.Fatal("expected same-day community fallback to return true")
	}
	assertExists("fb-community-today", false)

	// 3. 跨 UTC 自然日但尚未过期的会话仍应清理预留，但返回 false（不豁免当日社区上传频控）。
	yesterday := time.Date(now.Year(), now.Month(), now.Day()-1, 23, 50, 0, 0, time.UTC)
	seed("fb-yesterday", "user-a", UploadPurposeCommunityWorkVideo, yesterday, now.Add(time.Hour))
	if svc.ConsumeDirectUploadFallback(ctx, "user-a", "fb-yesterday", UploadPurposeCommunityWorkVideo) {
		t.Fatal("expected cross-UTC-day fallback to return false for rate-limit exemption")
	}
	assertExists("fb-yesterday", false)

	// 4. 错误用户或用途不匹配不得清理会话且返回 false。
	seed("fb-guarded", "user-a", UploadPurposeResource, now, now.Add(time.Hour))
	if svc.ConsumeDirectUploadFallback(ctx, "user-b", "fb-guarded", UploadPurposeResource) {
		t.Fatal("expected wrong-user fallback to return false")
	}
	if svc.ConsumeDirectUploadFallback(ctx, "user-a", "fb-guarded", UploadPurposeCommunityWorkVideo) {
		t.Fatal("expected mismatched-purpose fallback to return false")
	}
	assertExists("fb-guarded", true)

	// 防止 unused 变量警告。
	_ = today
}
