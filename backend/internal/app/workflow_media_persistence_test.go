package app

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"yingce/backend/internal/model"
)

func TestWorkflowAudioPrimaryStoredOnce(t *testing.T) {
	svc, db, _, user := newAppearanceTestService(t)
	t.Cleanup(func() { _ = svc.Close() })
	first, second := voiceTestWAV(1), voiceTestWAV(2)
	items := []map[string]any{
		{"dataUrl": dataURL("audio/wav", first), "mimeType": "audio/wav"},
		{"dataUrl": dataURL("audio/wav", second), "mimeType": "audio/wav"},
	}
	stored, err := svc.persistGeneratedMediaResult(user.ID, map[string]any{"mode": "audio", "audio": items[0], "audios": items})
	if err != nil {
		t.Fatal(err)
	}
	assertModelCount(t, db, &model.Resource{}, "user_id = ?", 2, user.ID)
	assertModelCount(t, db, &model.UploadReservation{}, "user_id = ?", 0, user.ID)
	checkStoredWorkflowMedia(t, svc, user.ID, stored, "audio", len(first), len(second))

	items[1] = map[string]any{"dataUrl": "data:audio/wav;base64,!!!"}
	if _, err := svc.persistGeneratedMediaResult(user.ID, map[string]any{"mode": "audio", "audio": items[0], "audios": items}); err == nil {
		t.Fatal("a broken second output must fail the whole save")
	}
	assertModelCount(t, db, &model.Resource{}, "user_id = ?", 2, user.ID)
	assertModelCount(t, db, &model.UploadReservation{}, "user_id = ?", 0, user.ID)
}

func TestRunningHubResumedVideosPersistInOrder(t *testing.T) {
	allowLoopbackProviderTest(t)
	svc, db, _, user := newAppearanceTestService(t)
	t.Cleanup(func() { _ = svc.Close() })
	task := model.Task{ID: newID(), UserID: user.ID, Type: "canvas_video", Status: model.TaskStatusRunning, ProviderRequestID: "already-submitted"}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	first := append([]byte("\x00\x00\x00\x18ftypmp42"), bytes.Repeat([]byte("first"), 128)...)
	second := append([]byte("\x00\x00\x00\x18ftypmp42"), bytes.Repeat([]byte("second"), 128)...)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/task/openapi/outputs":
			var body struct {
				TaskID string `json:"taskId"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.TaskID != task.ProviderRequestID {
				t.Errorf("poll did not reuse the accepted task: %q, %v", body.TaskID, err)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"code":0,"data":[{"fileUrl":"/a.mp4"},{"fileUrl":"/b.mp4"}]}`)
		case "/a.mp4", "/b.mp4":
			w.Header().Set("Content-Type", "video/mp4")
			if r.URL.Path == "/a.mp4" {
				_, _ = w.Write(first)
			} else {
				_, _ = w.Write(second)
			}
		default:
			t.Errorf("unexpected request on resume: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	ctx := withProviderAnalytics(t.Context(), svc, task)
	config := providerConfig{BaseURL: server.URL, APIKey: "test"}
	result, err := svc.pollRunningHubVideoWorkflowWithPolicy(ctx, config, server.URL, resumedProviderRequestID(ctx), fastVideoPollPolicy())
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupGeneratedMediaTempFiles(result)
	videos, ok := result["videos"].([]map[string]any)
	if !ok || len(videos) != 2 {
		t.Fatal("missing complete video list on resume")
	}
	var paths []string
	for _, video := range videos {
		staged, ok := video[generatedMediaTempFileKey].(stagedGeneratedMediaFile)
		if !ok {
			t.Fatal("worker did not stream the file to disk")
		}
		paths = append(paths, staged.path)
	}
	stored, err := svc.persistGeneratedMediaResultContext(ctx, user.ID, result)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("staging file not removed: %v", err)
		}
	}
	assertModelCount(t, db, &model.Resource{}, "user_id = ?", 2, user.ID)
	checkStoredWorkflowMedia(t, svc, user.ID, stored, "video", len(first), len(second))
}

func checkStoredWorkflowMedia(t *testing.T, svc *Service, userID string, stored map[string]any, kind string, first, second int) {
	t.Helper()
	if total, err := svc.repo.UserStoredFileBytes(userID); err != nil || total != int64(first+second) {
		t.Fatalf("stored bytes = %d, %v, want %d", total, err, first+second)
	}
	data, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("__yingce_staged_media_")) || bytes.Contains(data, []byte(generatedMediaTempFileKey)) {
		t.Fatal("persisted media contains internal staging fields")
	}
	primary, ok := stored[kind].(map[string]any)
	if !ok || primary["resourceId"] == nil {
		t.Fatal("missing primary result")
	}
	view := buildExternalCLITaskView(model.Task{Type: "canvas_" + kind, ResultJSON: string(data)})
	if len(view.Outputs) != 2 || view.Outputs[0].ResourceID != primary["resourceId"] || view.Outputs[0].ResourceID == view.Outputs[1].ResourceID {
		t.Fatalf("unexpected task outputs: %+v", view.Outputs)
	}
	for i, size := range []int{first, second} {
		item := view.Outputs[i]
		resource, err := svc.repo.ResourceForUser(userID, item.ResourceID)
		if err != nil || item.Kind != kind || item.DownloadPath == "" || resource.Size != int64(size) {
			t.Fatalf("output %d not available in order: %+v, %v", i, item, err)
		}
	}
}
