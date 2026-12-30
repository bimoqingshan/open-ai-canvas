package app

import (
	"testing"

	"yingce/backend/internal/model"
)

func TestExternalCLICanvasPromptRoundTrip(t *testing.T) {
	svc, db, _, _ := creationTestService(t)
	user := &model.User{ID: "cli-canvas", Username: "cli-canvas", Role: model.UserRoleUser, Status: model.UserStatusActive}
	if err := db.Create(user).Error; err != nil {
		t.Fatal(err)
	}
	media, _ := canvasCapabilityRegistry.Resolve("image")
	meta := media.Metadata("old")
	spec := meta["generationSpec"].(map[string]any)
	spec["options"] = map[string]any{"count": 2}
	canvas, err := svc.ExternalCLICreateCanvas(user, ExternalCLICreateCanvasRequest{
		Title: "同步提示词", Nodes: []ExternalCLICanvasNodeInput{
			{ID: "structured", Type: "image", Metadata: meta, Prompt: "created"},
			{ID: "flat", Type: "video", Metadata: map[string]any{"composerContent": "old", "seconds": "5"}, Prompt: "created"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, prompt := range []string{"created", "updated", ""} {
		if prompt != "created" {
			for _, id := range []string{"structured", "flat"} {
				if _, err := svc.ExternalCLIUpdateCanvasNode(user, canvas.CanvasID, id, ExternalCLIUpdateCanvasNodeRequest{Prompt: &prompt}); err != nil {
					t.Fatal(err)
				}
			}
		}
		doc, _, err := svc.readExternalCanvasDoc(user.ID, canvas.CanvasID)
		if err != nil {
			t.Fatal(err)
		}
		nodes := doc["nodes"].([]any)
		if len(nodes) != 2 {
			t.Fatalf("got %d nodes", len(nodes))
		}
		for _, raw := range nodes {
			node := raw.(map[string]any)
			got := node["metadata"].(map[string]any)
			if got["prompt"] != prompt || got["composerContent"] != prompt {
				t.Fatalf("reloaded %s prompt = %v, composerContent = %v, want %q", node["id"], got["prompt"], got["composerContent"], prompt)
			}
			if node["id"] == "structured" {
				current := got["generationSpec"].(map[string]any)
				if current["prompt"] != prompt || current["options"].(map[string]any)["count"] != float64(2) {
					t.Fatalf("unexpected generation spec: %+v", current)
				}
			} else if got["generationSpec"] != nil || got["seconds"] != "5" {
				t.Fatalf("flat media options changed: %+v", got)
			}
		}
	}
}
