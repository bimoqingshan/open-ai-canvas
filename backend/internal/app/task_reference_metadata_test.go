package app

import (
	"encoding/json"
	"strings"
	"testing"

	"yingce/backend/internal/model"
)

func TestStoredReferenceAdmissionUsesWorkspaceAndRejectsUnavailableBeforeBilling(t *testing.T) {
	svc, db, req := newTextTaskSubmission(t)
	profile := DefaultModelCapabilityConfigForModel(string(model.ChannelInterfaceOpenAIResponse), "gpt-4o-mini")
	profile.Text.References.MaxImages = 1
	if err := db.Model(&model.ChannelModel{}).Where("id = ?", "cm-idem").Update("capability_config_json", mustEncodeModelCapabilityConfig(t, profile)).Error; err != nil {
		t.Fatal(err)
	}
	team := model.TeamContentKey("team")
	resources := []model.Resource{
		{ID: "pending", UserID: "user-a", Status: model.ResourceStatusPending},
		{ID: "private", UserID: "user-a", Status: model.ResourceStatusReady},
		{ID: "team-image", UserID: team, Kind: "image", Status: model.ResourceStatusReady, MimeType: "image/png", Size: 8192, Width: 640, Height: 480},
	}
	if err := db.Create(&resources).Error; err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ owner, id, want string }{
		{"", " ", "缺少资源 ID"},
		{"", "missing", "不存在或不属于"},
		{"", "pending", "尚未就绪"},
		{"", "team-image", "不存在或不属于"},
		{team, "private", "不存在或不属于"},
	} {
		req.ownerKey = tc.owner
		req.Input["referenceImages"] = []any{map[string]any{"storageKey": "resource:" + tc.id}}
		if _, err := svc.CreateTask("user-a", req); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("owner=%q id=%q error=%v, want %q", tc.owner, tc.id, err, tc.want)
		}
	}
	for _, row := range []any{&model.Task{}, &model.BillingOrder{}, &model.CreditLedgerEntry{}} {
		var count int64
		if err := db.Model(row).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("unexpected %T writes = %d, err = %v", row, count, err)
		}
	}
	req.ownerKey = team
	req.creationPrepare = &creationTaskPreparation{}
	image := map[string]any{"storageKey": "resource:team-image", "bytes": 1, "width": 1, "height": 1}
	req.Input["referenceImages"] = []any{image}
	task, err := svc.CreateTask("user-a", req)
	if err != nil {
		t.Fatal(err)
	}
	var saved canvasGenerationInput
	if err := json.Unmarshal([]byte(task.InputJSON), &saved); err != nil || len(saved.ReferenceImages) != 1 {
		t.Fatalf("missing reference: %#v, err=%v", saved.ReferenceImages, err)
	}
	ref := saved.ReferenceImages[0]
	if ref.Bytes != 8192 || ref.Width != 640 || ref.Height != 480 || ref.MimeType != "image/png" || image["bytes"] != 1 {
		t.Fatalf("workspace reference = %#v, original = %#v", ref, image)
	}
}

func TestStoredReferenceVideoLimitsAndBillingUseCorrectedMetadata(t *testing.T) {
	svc, db := newTimelineTaskTestService(t)
	resource := model.Resource{ID: "video", UserID: "user", Status: model.ResourceStatusReady, Kind: "video", Size: 4096, DurationMs: 8000}
	if err := db.Create(&resource).Error; err != nil {
		t.Fatal(err)
	}
	const protocol = "newapi-channel-2"
	profile := DefaultModelCapabilityConfigForModel(protocol, "custom-video")
	profile.Video.References.MaxVideos = 1
	profile.Video.References.MaxVideoBytes = 1024
	input := map[string]any{
		"mode": "video", "prompt": "参考视频",
		"config":          map[string]any{"interfaceType": protocol, "model": "custom-video", "videoSeconds": "5", "size": "16:9", "vquality": "720p", "capabilityConfig": profile},
		"referenceVideos": []any{map[string]any{"storageKey": "resource:video", "bytes": 1, "durationMs": 1}},
	}
	if err := svc.applyStoredReferenceMediaMetadata("user", input); err != nil {
		t.Fatal(err)
	}
	if err := svc.ValidateTaskCapability(input); err == nil || !strings.Contains(err.Error(), "大小限制") {
		t.Fatalf("expected size rejection, got %v", err)
	}
	limit := 7
	profile.Video.References.MaxVideoBytes = 4096
	profile.Video.References.MaxTotalVideoDuration = &limit
	if err := svc.ValidateTaskCapability(input); err == nil || !strings.Contains(err.Error(), "参考视频总时长") {
		t.Fatalf("expected duration rejection, got %v", err)
	}
	estimate := svc.estimateTaskBilling("user", input, "video")
	// (5 秒生成 + 8 秒参考) × 1280 × 720 × 24 / 1024。
	if estimate.Err != nil || estimate.Video.FormulaTokens != 280800 || estimate.ReferenceVideos.RecordedMillis != 8000 || estimate.ReferenceVideos.Measure == nil {
		t.Fatalf("video billing = %#v, reference = %#v", estimate.Video, estimate.ReferenceVideos)
	}
}

func TestStoredReferenceOfficialHistoryAndExternalMedia(t *testing.T) {
	svc, db := newTimelineTaskTestService(t)
	if err := db.AutoMigrate(&model.OfficialAsset{}, &model.OfficialAssetImport{}); err != nil {
		t.Fatal(err)
	}
	for _, record := range []any{
		&model.Resource{ID: "video", UserID: "official", Kind: "video", Status: model.ResourceStatusReady, Size: 4096},
		&model.OfficialAsset{ID: "published", ResourceID: "video", Status: model.OfficialAssetStatusPublished},
		&model.Resource{ID: "audio", UserID: "official", Kind: "audio", Status: model.ResourceStatusReady, DurationMs: 4500, MimeType: "audio/mp3"},
		&model.OfficialAsset{ID: "old", ResourceID: "audio", Status: model.OfficialAssetStatusUnpublished},
		&model.OfficialAssetImport{ID: "imported", OwnerID: "user", Scope: model.OfficialAssetImportScopeLibrary, OfficialAssetID: "old"},
	} {
		if err := db.Create(record).Error; err != nil {
			t.Fatal(err)
		}
	}
	video := map[string]any{"storageKey": "resource:video", "durationMs": 10, "width": 1280, "height": 720}
	audio := map[string]any{"storageKey": "resource:audio", "durationMs": 1, "mimeType": "audio/mpeg"}
	external := map[string]any{"url": "asset://example", "bytes": 10}
	input := map[string]any{"referenceImages": []any{external}, "referenceVideos": []any{video}, "referenceAudios": []any{audio}}
	if err := svc.applyStoredReferenceMediaMetadata("user", input); err != nil {
		t.Fatal(err)
	}
	if video["bytes"] != int64(4096) || video["width"] != 1280 || video["height"] != 720 || audio["durationMs"] != int64(4500) || audio["mimeType"] != "audio/mpeg" || external["bytes"] != 10 {
		t.Fatalf("unexpected references: %#v", input)
	}
	millis, estimated, err := referenceVideoUsageFromInput(input).perSecondMillis()
	if err != nil || !estimated || millis != referenceVideoQuoteFallbackMillis {
		t.Fatalf("unknown stored duration = %d, estimated=%v, err=%v", millis, estimated, err)
	}
	if err := svc.applyStoredReferenceMediaMetadata("other", input); err == nil || !strings.Contains(err.Error(), "不存在或不属于") {
		t.Fatalf("unimported historical asset should be unavailable, got %v", err)
	}
}
