package app

import (
	"strings"
	"testing"

	"yingce/backend/internal/model"
)

func TestExternalCLICanvasMediaBindings(t *testing.T) {
	svc, db, _, _ := creationTestService(t)
	user := &model.User{ID: "user"}
	resources := []model.Resource{
		{ID: "photo-a", UserID: user.ID, Kind: "image", MimeType: "image/png", Width: 640, Height: 400, Size: 512, Status: model.ResourceStatusReady},
		{ID: "photo-b", UserID: user.ID, Kind: "image", MimeType: "image/webp", Width: 800, Height: 600, Size: 432, Status: model.ResourceStatusReady},
		{ID: "track", UserID: user.ID, Kind: "audio", MimeType: "audio/wav", DurationMs: 4800, Size: 1536, Status: model.ResourceStatusReady},
		{ID: "clip", UserID: user.ID, Kind: "video", MimeType: "video/mp4", DurationMs: 6000, Size: 2048, Status: model.ResourceStatusReady},
	}
	if err := db.Create(&resources).Error; err != nil {
		t.Fatal(err)
	}
	project, err := svc.ExternalCLICreateCanvas(user, ExternalCLICreateCanvasRequest{
		Nodes: []ExternalCLICanvasNodeInput{
			{ID: "first", Type: "image", ResourceID: "photo-a", Prompt: "主场景"},
			{ID: "second", Type: "image", ResourceID: "photo-a"},
			{ID: "sound", Type: "audio", ResourceID: "track"},
			{ID: "video", Type: "video", ResourceID: "clip"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	nodes := func() map[string]map[string]any {
		t.Helper()
		doc, _, err := svc.readExternalCanvasDoc(user.ID, project.CanvasID)
		if err != nil {
			t.Fatal(err)
		}
		result := make(map[string]map[string]any)
		for _, node := range extractCanvasObjects(doc["nodes"]) {
			result[stringValue(node["id"])] = node["metadata"].(map[string]any)
		}
		return result
	}
	initial := nodes()
	first := initial["first"]
	assetID := stringValue(first["assetId"])
	if assetID == "" || initial["second"]["assetId"] != assetID || first["content"] != resourceFileURL("photo-a") || first["naturalWidth"] != float64(640) || first["naturalHeight"] != float64(400) {
		t.Fatalf("unexpected image bindings: %v", initial)
	}
	if initial["sound"]["durationMs"] != float64(4800) || initial["video"]["durationMs"] != float64(6000) {
		t.Fatalf("missing media duration: %v", initial)
	}
	added, err := svc.ExternalCLIAddCanvasNode(user, project.CanvasID, ExternalCLICanvasNodeInput{
		ID: "third", Type: "image", ResourceID: "photo-a", ConnectFromNodeID: "first",
	})
	if err != nil {
		t.Fatal(err)
	}
	if added.Node["metadata"].(map[string]any)["assetId"] != assetID || added.Connection["toNodeId"] != "third" {
		t.Fatalf("existing asset not reused, or missing connection: %+v", added)
	}
	replacement := "photo-b"
	if _, err := svc.ExternalCLIUpdateCanvasNode(user, project.CanvasID, "first", ExternalCLIUpdateCanvasNodeRequest{ResourceID: &replacement}); err != nil {
		t.Fatal(err)
	}
	changed := nodes()
	first = changed["first"]
	if first["assetId"] == assetID || stringValue(first["assetId"]) == "" || first["storageKey"] != "resource:photo-b" || first["naturalWidth"] != float64(800) || first["prompt"] != "主场景" || changed["second"]["assetId"] != assetID {
		t.Fatalf("replacement changed the wrong fields: %v", changed)
	}
	empty := ""
	if _, err := svc.ExternalCLIUpdateCanvasNode(user, project.CanvasID, "first", ExternalCLIUpdateCanvasNodeRequest{ResourceID: &empty}); err != nil {
		t.Fatal(err)
	}
	first = nodes()["first"]
	if first["content"] != nil || first["storageKey"] != nil || first["assetId"] != nil || first["imageUrl"] != nil || first["naturalWidth"] != nil || first["prompt"] != "主场景" {
		t.Fatalf("stale media after detach: %v", first)
	}
	if assets, err := svc.repo.Assets(user.ID); err != nil || len(assets) != 4 {
		t.Fatalf("want one library asset per resource, got %d: %v", len(assets), err)
	}
}

func TestExternalCLICanvasMediaConcurrentBindingPostgres(t *testing.T) {
	second, db := newProjectNameConflictPostgresService(t)
	first, _, _, _ := creationTestServiceOnDatabase(t, db)
	second.dataDir = first.dataDir
	user := &model.User{ID: "user"}
	res := model.Resource{ID: "shared-photo", UserID: user.ID, Kind: "image", MimeType: "image/png", Status: model.ResourceStatusReady}
	if err := db.Create(&res).Error; err != nil {
		t.Fatal(err)
	}

	// 两个服务有各自的进程锁，但同时写入同一个账号的两个画布。
	start := make(chan struct{})
	done := make(chan error, 2)
	for _, svc := range []*Service{first, second} {
		go func() {
			<-start
			_, err := svc.ExternalCLICreateCanvas(user, ExternalCLICreateCanvasRequest{
				Nodes: []ExternalCLICanvasNodeInput{{Type: "image", ResourceID: res.ID}},
			})
			done <- err
		}()
	}
	close(start)
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if assets, err := first.repo.Assets(user.ID); err != nil || len(assets) != 1 {
		t.Fatalf("expected a single shared asset, got %d: %v", len(assets), err)
	}
}

func TestExternalCLICanvasMediaValidationAndRollback(t *testing.T) {
	svc, db, _, _ := creationTestService(t)
	user := &model.User{ID: "user"}
	resources := []model.Resource{
		{ID: "a", UserID: user.ID, Kind: "image", MimeType: "image/png", Status: model.ResourceStatusReady},
		{ID: "b", UserID: user.ID, Kind: "image", MimeType: "image/png", Status: model.ResourceStatusReady},
		{ID: "other", UserID: "other", Kind: "image", MimeType: "image/png", Status: model.ResourceStatusReady},
		{ID: "pending", UserID: user.ID, Kind: "image", MimeType: "image/png", Status: model.ResourceStatusPending},
		{ID: "wrong", UserID: user.ID, Kind: "video", MimeType: "video/mp4", Status: model.ResourceStatusReady},
	}
	if err := db.Create(&resources).Error; err != nil {
		t.Fatal(err)
	}
	project, err := svc.ExternalCLICreateCanvas(user, ExternalCLICreateCanvasRequest{
		Nodes: []ExternalCLICanvasNodeInput{{ID: "taken", Type: "text"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"other", "pending", "wrong", "missing"} {
		if _, err := svc.ExternalCLIAddCanvasNode(user, project.CanvasID, ExternalCLICanvasNodeInput{Type: "image", ResourceID: id}); err == nil {
			t.Fatalf("invalid resource accepted: %s", id)
		}
	}
	if _, err := svc.ExternalCLIAddCanvasNode(user, project.CanvasID, ExternalCLICanvasNodeInput{ID: "taken", Type: "image", ResourceID: "a"}); err == nil || !strings.Contains(err.Error(), "已存在") {
		t.Fatalf("expected a node conflict after binding, got %v", err)
	}
	policy := defaultRuntimePolicy()
	policy.Resource.AssetCount = 1
	if _, err := svc.UpdateRuntimePolicySetting(&model.User{ID: "admin", Role: model.UserRoleAdmin}, policy); err != nil {
		t.Fatal(err)
	}
	_, err = svc.ExternalCLICreateCanvas(user, ExternalCLICreateCanvasRequest{
		Nodes: []ExternalCLICanvasNodeInput{{Type: "image", ResourceID: "a"}, {Type: "image", ResourceID: "b"}},
	})
	if err == nil || !strings.Contains(err.Error(), "素材数量") {
		t.Fatalf("expected cumulative quota error, got %v", err)
	}
	if assets, err := svc.repo.Assets(user.ID); err != nil || len(assets) != 0 {
		t.Fatalf("partial assets on rollback: %v, %v", assets, err)
	}
	detail, err := svc.ExternalCLICanvasDetail(user, project.CanvasID)
	if err != nil || detail.Revision != project.Revision || detail.NodeCount != 1 {
		t.Fatalf("original canvas changed after failures: %+v, %v", detail, err)
	}
}
