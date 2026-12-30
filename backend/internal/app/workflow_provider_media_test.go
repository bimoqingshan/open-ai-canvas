package app

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestRunningHubBindsUploadsBySourcePosition(t *testing.T) {
	allowLoopbackProviderTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/task/openapi/upload":
			file, _, err := r.FormFile("file")
			if err != nil {
				t.Error(err)
				http.Error(w, "missing upload", http.StatusBadRequest)
				return
			}
			defer file.Close()
			data, err := io.ReadAll(file)
			if err != nil {
				t.Error(err)
				http.Error(w, "invalid upload", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"fileName": "uploaded-" + string(data)}})
		case "/task/openapi/ai-app/run":
			var body struct {
				NodeInfoList []struct{ NodeID, FieldValue string }
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				http.Error(w, "invalid submission", http.StatusBadRequest)
				return
			}
			got := map[string]string{}
			for _, item := range body.NodeInfoList {
				got[item.NodeID] = item.FieldValue
			}
			want := map[string]string{"1": "uploaded-left", "2": "uploaded-right", "3": "uploaded-clip", "4": "uploaded-voice", "5": "uploaded-mask"}
			if len(body.NodeInfoList) != len(want) || !maps.Equal(got, want) {
				t.Errorf("nodeInfoList = %+v, want %v", body.NodeInfoList, want)
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"taskId":"bound","taskStatus":"QUEUED"}}`)
		case "/task/openapi/outputs":
			_, _ = io.WriteString(w, `{"code":0,"data":[{"fileUrl":"data:image/png;base64,b2s="}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	input := canvasGenerationInput{
		Mode: "image",
		Config: providerConfig{
			BaseURL: server.URL, APIKey: "test", RunningHubUploadKey: "test-upload", WebappID: "app",
			WorkflowFields: []WorkflowField{
				{NodeID: "2", FieldName: "image", Source: "referenceImage", ImageOrder: 2},
				{NodeID: "1", FieldName: "image", Source: "referenceImage", SourceIndex: 0},
				{NodeID: "3", FieldName: "video", Source: "referenceVideo"},
				{NodeID: "4", FieldName: "audio", Source: "referenceAudio"},
				{NodeID: "5", FieldName: "mask", Source: "mask", SourceIndex: 1},
			},
		},
		ReferenceImages: []providerMedia{{DataURL: dataURL("image/png", []byte("left"))}, {DataURL: dataURL("image/png", []byte("right"))}},
		ReferenceVideos: []providerMedia{{ID: "same", DataURL: dataURL("video/mp4", []byte("clip"))}},
		ReferenceAudios: []providerMedia{{ID: "same", DataURL: dataURL("audio/wav", []byte("voice"))}},
		Mask:            &providerMedia{ID: "same", DataURL: dataURL("image/png", []byte("mask"))},
	}
	result, err := (&Service{}).runRunningHubWorkflow(t.Context(), input)
	if err != nil || result["mode"] != "image" {
		t.Fatalf("workflow result = %v, err = %v", result, err)
	}
}

func runningHubOutputPair(t *testing.T, result map[string]any, kind string) []map[string]any {
	t.Helper()
	items, _ := result[kind+"s"].([]map[string]any)
	primary, _ := result[kind].(map[string]any)
	if len(items) != 2 || primary == nil || reflect.ValueOf(primary).Pointer() != reflect.ValueOf(items[0]).Pointer() {
		t.Fatalf("expected two %s outputs and a shared first item, got %v", kind, result)
	}
	return items
}

func TestRunningHubPollKeepsOrderedMediaAndDeduplicatesAliases(t *testing.T) {
	allowLoopbackProviderTest(t)
	firstVideo := dataURL("video/mp4", []byte("first clip"))
	secondAudio := dataURL("audio/wav", []byte("second track"))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/task/openapi/outputs":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				" Videos ": []string{firstVideo, "/second.mp4"}, "fileUrl": "/second.mp4",
				"audios": []string{"/first.wav", secondAudio}, "AUDIO": secondAudio,
			}})
		case "/second.mp4":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = io.WriteString(w, "second clip")
		case "/first.wav":
			w.Header().Set("Content-Type", "audio/wav")
			_, _ = io.WriteString(w, "first track")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	config := providerConfig{BaseURL: server.URL, APIKey: "test"}
	result, err := (&Service{}).pollRunningHubVideoWorkflowWithPolicy(t.Context(), config, server.URL, "multi", fastVideoPollPolicy())
	if err != nil {
		t.Fatal(err)
	}
	videos := runningHubOutputPair(t, result, "video")
	audios := runningHubOutputPair(t, result, "audio")
	if result["mode"] != "audio" || videos[0]["dataUrl"] != firstVideo || videos[1]["dataUrl"] != dataURL("video/mp4", []byte("second clip")) ||
		audios[0]["dataUrl"] != dataURL("audio/wav", []byte("first track")) || audios[1]["dataUrl"] != secondAudio {
		t.Fatalf("unexpected mixed workflow outputs: %v", result)
	}
}
