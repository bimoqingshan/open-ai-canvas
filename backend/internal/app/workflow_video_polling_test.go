package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

func TestRunningHubPayloadStatus(t *testing.T) {
	for _, tc := range []struct {
		payload map[string]any
		want    int
		valid   bool
	}{
		{map[string]any{"status": "queued"}, 813, true},
		{map[string]any{"code": 0, "data": map[string]any{"status": "RUNNING"}}, 804, true},
		{map[string]any{"statusCode": 200, "taskStatus": "failed"}, 805, true},
		{map[string]any{"status": "succeeded"}, 0, true},
		{map[string]any{"code": "0"}, 0, true},
		{map[string]any{"code": json.Number("804")}, 804, true},
		{map[string]any{"code": "12x"}, 0, false},
		{map[string]any{"code": ""}, 0, false},
		{map[string]any{"code": json.Number("1.5")}, 0, false},
		{map[string]any{"status": "unknown-state"}, 0, false},
	} {
		if code, valid := runningHubPayloadCode(tc.payload); code != tc.want || valid != tc.valid {
			t.Errorf("runningHubPayloadCode(%#v) = %d, %t, want %d, %t", tc.payload, code, valid, tc.want, tc.valid)
		}
	}
}

func TestRunningHubSubmissionWithTaskStatus(t *testing.T) {
	allowLoopbackProviderTest(t)
	for _, tc := range []struct {
		reply string
		want  string
	}{
		{`{"code":0,"data":{"taskId":"a","taskStatus":"QUEUED"}}`, "poll failed"},
		{`{"data":{"taskId":"b","status":"running"}}`, "poll failed"},
		{`{"taskId":"c"}`, "poll failed"},
		{`{"data":{"taskId":"d","status":"failed","failReason":"submit failed"}}`, "submit failed"},
		{`{"status":"running"}`, "taskId"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/task/openapi/ai-app/run":
				_, _ = w.Write([]byte(tc.reply))
			case "/task/openapi/outputs":
				_, _ = w.Write([]byte(`{"code":805,"msg":"poll failed"}`))
			default:
				http.NotFound(w, r)
			}
		}))
		config := providerConfig{BaseURL: server.URL, APIKey: "test-key", WebappID: "app"}
		_, err := (&Service{}).runRunningHubWorkflow(t.Context(), canvasGenerationInput{Mode: "image", Config: config})
		server.Close()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("submission %s: got %v, want error containing %q", tc.reply, err, tc.want)
		}
	}
}

func TestRunningHubVideoPollHonorsTextStatusBehindGateway(t *testing.T) {
	allowLoopbackProviderTest(t)
	polls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		polls++
		switch polls {
		case 1:
			_, _ = w.Write([]byte(`{"code":0,"data":{"status":"queued"}}`))
		case 2:
			_, _ = w.Write([]byte(`{"code":0,"data":{"status":"running"}}`))
		default:
			_, _ = w.Write([]byte(`{"code":0,"data":{"status":"failed","failReason":"node failed"}}`))
		}
	}))
	defer server.Close()

	config := providerConfig{BaseURL: server.URL, APIKey: "test-key"}
	_, err := (&Service{}).pollRunningHubVideoWorkflowWithPolicy(t.Context(), config, server.URL, "provider-task", fastVideoPollPolicy())
	if err == nil || !strings.Contains(err.Error(), "node failed") || polls != 3 {
		t.Fatalf("got %d polls, error %v, want 3 polls and upstream failure", polls, err)
	}
}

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
	if result["mode"] != "video" || result["video"] == nil || result["videos"] != nil || pollCalls != 2 {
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
		case "/one.mp4", "/two.mp4", "/one.wav", "/two.wav":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("\x00" + r.URL.Path))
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

	urls := []string{server.URL + "/one.mp4", server.URL + "/one.wav", server.URL + "/two.mp4", server.URL + "/two.wav"}
	multiple, err := svc.downloadWorkflowVideoOutputs(ctx, urls, "task-rh-stream", fastVideoPollPolicy())
	if err != nil {
		t.Fatal(err)
	}
	for kind, extension := range map[string]string{"video": ".mp4", "audio": ".wav"} {
		pair := runningHubOutputPair(t, multiple, kind)
		for i, prefix := range []string{"/one", "/two"} {
			file, ok := pair[i][generatedMediaTempFileKey].(stagedGeneratedMediaFile)
			if !ok || pair[i]["dataUrl"] != nil {
				t.Fatalf("%s output %d was not staged: %v", kind, i, pair[i])
			}
			data, err := os.ReadFile(file.path)
			if err != nil || string(data) != "\x00"+prefix+extension {
				t.Fatalf("%s output %d = %q, err = %v", kind, i, data, err)
			}
			if err := os.Remove(file.path); err != nil {
				t.Fatal(err)
			}
		}
	}

	// 批次末项失败时清理本次所有暂存文件，但不能删除此前其他请求的成功结果。
	for _, invalid := range []string{server.URL + "/missing.mp4", "data:audio/wav;base64,!!!"} {
		if _, err := svc.downloadWorkflowVideoOutputs(ctx, append(urls, invalid), "task-rh-stream", fastVideoPollPolicy()); err == nil {
			t.Fatalf("expected download failure for %s", invalid)
		}
	}
	entries, readDirErr := os.ReadDir(svc.mediaStagingDir())
	if readDirErr != nil || len(entries) != 1 || entries[0].Name() != filepathBase(staged.path) {
		t.Fatalf("unexpected staged files after failed downloads: %v, err = %v", entries, readDirErr)
	}
}

func filepathBase(p string) string {
	idx := len(p) - 1
	for idx >= 0 && p[idx] != '/' && p[idx] != '\\' {
		idx--
	}
	return p[idx+1:]
}
