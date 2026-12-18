package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

func TestRunningHubVideoPollRecoversFromTransientGatewayFailure(t *testing.T) {
	allowLoopbackProviderTest(t)
	pollCalls := 0
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/task/openapi/outputs":
			pollCalls++
			w.Header().Set("Content-Type", "application/json")
			if pollCalls == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			_, _ = w.Write([]byte(`{"code":0,"data":[{"fileUrl":"` + server.URL + `/result.mp4"}]}`))
		case "/result.mp4":
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write([]byte("video"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	config := providerConfig{BaseURL: server.URL, APIKey: "test-key"}
	ctx := context.Background()
	result, err := (&Service{}).pollRunningHubVideoWorkflowWithPolicy(ctx, config, server.URL, "provider-task-1", fastVideoPollPolicy())
	if err != nil {
		t.Fatal(err)
	}
	if result["mode"] != "video" || pollCalls != 2 {
		t.Fatalf("result = %#v, poll calls = %d", result, pollCalls)
	}
}

func TestRunningHubDownloadStreamsVideoToStagedFileWhenWorkerContextPresent(t *testing.T) {
	allowLoopbackProviderTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.mp4":
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write([]byte("streamed-video-bytes"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.SystemSetting{}); err != nil {
		t.Fatal(err)
	}
	svc := New(repository.New(db), t.TempDir())
	t.Cleanup(func() { _ = svc.Close() })
	ctx := context.WithValue(context.Background(), providerAnalyticsKey{}, providerAnalyticsContext{
		Service: svc,
		TaskID:  "task-rh-stream",
	})

	result, err := svc.downloadWorkflowVideoOutputs(ctx, []string{server.URL + "/ok.mp4"}, "task-rh-stream", fastVideoPollPolicy())
	if err != nil {
		t.Fatalf("downloadWorkflowVideoOutputs: %v", err)
	}
	videoMap, _ := result["video"].(map[string]any)
	staged, ok := videoMap[generatedMediaTempFileKey].(stagedGeneratedMediaFile)
	if !ok || staged.path == "" {
		t.Fatalf("expected stagedGeneratedMediaFile, got %#v", videoMap)
	}
	t.Cleanup(func() { _ = os.Remove(staged.path) })
	raw, readErr := os.ReadFile(staged.path)
	if readErr != nil || string(raw) != "streamed-video-bytes" {
		t.Fatalf("staged file = %q, err=%v", string(raw), readErr)
	}

	// Verify cleanup on downstream URL download error (no leaked temp files in staging dir).
	if _, err := svc.downloadWorkflowVideoOutputs(ctx, []string{server.URL + "/ok.mp4", server.URL + "/missing.mp4"}, "task-rh-stream", fastVideoPollPolicy()); err == nil {
		t.Fatal("expected error when second URL returns 404")
	}
	entries, readDirErr := os.ReadDir(svc.mediaStagingDir())
	if readDirErr == nil {
		for _, e := range entries {
			if e.Name() != filepathBase(staged.path) {
				t.Fatalf("unexpected leaked staged temp file: %s", e.Name())
			}
		}
	}
}

func filepathBase(p string) string {
	idx := len(p) - 1
	for idx >= 0 && p[idx] != '/' && p[idx] != '\\' {
		idx--
	}
	return p[idx+1:]
}
