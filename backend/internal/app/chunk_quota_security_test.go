package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"yingce/backend/internal/model"
)

func TestChunkQuotaRejectsSingleFileLimit(t *testing.T) {
	svc := newResourceTestService(t)
	if _, err := svc.reserveChunkedUploadQuota("user-1", megabytes(defaultRuntimePolicy().Resource.ResourceUploadMB)); err == nil {
		t.Fatal("chunked upload accepted a file at the exclusive single-file limit")
	}
}

func TestChunkQuotaReservedUploadConsumesOnce(t *testing.T) {
	svc := newResourceTestService(t)
	if err := svc.ReserveChunkUploadSession("user", "session", 7, time.Now().Add(time.Hour), 32); err != nil {
		t.Fatal(err)
	}
	day := time.Now().UTC().Format("2006-01-02")
	if used, _ := svc.repo.DailyUploadBytes("user", day); used != 7 {
		t.Fatalf("quota before receiving bytes=%d", used)
	}
	resource, err := svc.UploadReservedResourceFile("user", "session", "test.txt", 7, "file", 0, 0, 0, bytes.NewReader([]byte("payload")), "logical-key")
	if err != nil {
		t.Fatal(err)
	}
	if resource.Size != 7 {
		t.Fatalf("size=%d", resource.Size)
	}
	if used, _ := svc.repo.DailyUploadBytes("user", day); used != 7 {
		t.Fatalf("quota after completion=%d", used)
	}
	if err := svc.ReserveChunkUploadSession("user", "retry", 7, time.Now().Add(time.Hour), 32); err != nil {
		t.Fatal(err)
	}
	reused, err := svc.UploadReservedResourceFile("user", "retry", "test.txt", 7, "file", 0, 0, 0, bytes.NewReader([]byte("payload")), "logical-key")
	if err != nil || reused.ID != resource.ID {
		t.Fatalf("retry=%v err=%v", reused, err)
	}
	if used, _ := svc.repo.DailyUploadBytes("user", day); used != 7 {
		t.Fatalf("quota after replay=%d", used)
	}
}

func TestChunkQuotaFailedCompletionReleases(t *testing.T) {
	svc := newResourceTestService(t)
	if err := svc.ReserveChunkUploadSession("user", "failed", 7, time.Now().Add(time.Hour), 32); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UploadReservedResourceFile("user", "failed", "test.txt", 7, "file", 0, 0, 0, nil); err == nil {
		t.Fatal("nil file accepted")
	}
	if used, _ := svc.repo.DailyUploadBytes("user", time.Now().UTC().Format("2006-01-02")); used != 0 {
		t.Fatalf("failed upload retained quota=%d", used)
	}
}

func TestReservedLargeS3VideoUploadUsesMultipart(t *testing.T) {
	t.Setenv("CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS", "127.0.0.1")
	const videoSize = 50<<20 + 1
	var uploaded atomic.Int64
	var parts atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		switch {
		case r.Method == http.MethodPost && query.Has("uploads"):
			_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>video-upload</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == http.MethodPut && query.Get("uploadId") == "video-upload":
			count, err := io.Copy(io.Discard, r.Body)
			if err != nil {
				t.Errorf("read S3 part: %v", err)
				http.Error(w, "incomplete part", http.StatusBadRequest)
				return
			}
			uploaded.Add(count)
			parts.Add(1)
			w.Header().Set("ETag", strconv.Quote("part-"+query.Get("partNumber")))
		case r.Method == http.MethodPost && query.Get("uploadId") == "video-upload":
			_, _ = io.WriteString(w, `<CompleteMultipartUploadResult><ETag>"video-etag"</ETag></CompleteMultipartUploadResult>`)
		default:
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `<Error><Code>SignatureDoesNotMatch</Code></Error>`)
		}
	}))
	defer origin.Close()

	svc := newResourceTestService(t)
	policy := defaultRuntimePolicy()
	policy.Resource.ResourceUploadMB = 100
	value, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.SaveSystemSetting(&model.SystemSetting{Key: runtimePolicySettingKey, ValueJSON: string(value)}); err != nil {
		t.Fatal(err)
	}
	setting := ossSettingValue{
		Enabled: true, Provider: s3Provider, Region: "us-east-1", Endpoint: origin.URL,
		Bucket: "bucket", AccessKeyID: "test-key", AccessKeySecret: "test-signing-value",
	}
	value, err = json.Marshal(setting)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.SaveSystemSetting(&model.SystemSetting{Key: ossSettingKey, ValueJSON: string(value)}); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(t.TempDir(), "video.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := fmt.Fprint(file, "\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"); err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(videoSize); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReserveChunkUploadSession("user", "session", videoSize, time.Now().Add(time.Hour), 32); err != nil {
		t.Fatal(err)
	}
	resource, err := svc.UploadReservedResourceFile("user", "session", "video.mp4", videoSize, "video", 0, 0, 30_000, file)
	if err != nil {
		t.Fatal(err)
	}
	if resource.Provider != s3Provider || resource.Status != model.ResourceStatusReady || resource.ETag != "video-etag" || uploaded.Load() != videoSize || parts.Load() != 11 {
		t.Fatalf("upload result: provider=%s status=%s etag=%s bytes=%d parts=%d", resource.Provider, resource.Status, resource.ETag, uploaded.Load(), parts.Load())
	}
}
