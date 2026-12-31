package app

import (
	"math"
	"strings"
	"testing"

	"yingce/backend/internal/model"
)

func TestValidateReferenceImageBoundsConfigRejectsInvalidBounds(t *testing.T) {
	for _, bounds := range []ReferenceImageBounds{
		{MinImageWidth: -1},
		{MinImageWidth: 1024, MaxImageWidth: 512},
		{MinImageHeight: 1024, MaxImageHeight: 512},
		{MinImageAspectRatio: 3, MaxImageAspectRatio: 2},
		{MinImageAspectRatio: math.NaN()},
	} {
		if err := bounds.validate(); err == nil {
			t.Errorf("expected invalid bounds to fail: %+v", bounds)
		}
	}
}

func TestReferenceImageBoundsRejectBeforeBillingAndHealthLogging(t *testing.T) {
	svc, db, _, _ := creationTestService(t)
	admin := &model.User{ID: "admin", Role: model.UserRoleAdmin}
	const name = "img-bounds"
	const protocol = string(model.ChannelInterfaceGeminiImage)
	profile := DefaultModelCapabilityConfigForModel(protocol, name)
	profile.Image.References.MaxImageAspectRatio = 2.5
	enabled := true
	saved, err := svc.SaveAdminChannelModel(admin, "channel", "", ChannelModelRequest{
		ModelKey: name, DisplayName: name, Capability: "image", Protocol: protocol, CapabilityConfig: profile,
		PriceTiers: []ChannelModelPriceTierRequest{{BillingMode: "fixed_request", PriceConfigured: true, UnitPriceMicrocredits: 100, Enabled: &enabled}}, Enabled: &enabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Resource{ID: "panorama", UserID: "user", Status: model.ResourceStatusReady, Kind: "image", MimeType: "image/png", Size: 8192, Width: 3000, Height: 600}).Error; err != nil {
		t.Fatal(err)
	}
	for _, reference := range []map[string]any{
		{"storageKey": "resource:panorama"},
		{"storageKey": "resource:panorama", "width": 512, "height": 512},
	} {
		req := CreateTaskRequest{Type: "canvas_image", Prompt: "全景", Input: map[string]any{
			"mode": "image", "prompt": "全景", "config": map[string]any{"channelId": saved.ChannelID, "model": saved.ModelKey}, "referenceImages": []any{reference},
		}}
		if _, err := svc.CreateTask("user", req); err == nil || !strings.Contains(err.Error(), "3000×600") {
			t.Fatalf("expected stored reference size rejection: %v", err)
		}
	}
	for _, row := range []any{&model.Task{}, &model.BillingOrder{}, &model.CreditLedgerEntry{}, &model.ApiCallLog{}} {
		var count int64
		if err := db.Model(row).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("invalid input left %d %T, err=%v", count, row, err)
		}
	}
	health, err := svc.AdminChannelModelHealth(t.Context(), admin, saved.ChannelID)
	if err != nil || len(health.Items) != 0 {
		t.Fatalf("unexpected channel health data after rejection: %+v, %v", health, err)
	}
}

func TestReferenceImageBoundsFilterVideoRoutesAfterAdminSave(t *testing.T) {
	svc, db, _, _ := creationTestService(t)
	admin := &model.User{ID: "admin", Role: model.UserRoleAdmin}
	const protocol, name = "newapi-channel-2", "custom-video"
	config := DefaultModelCapabilityConfigForModel(protocol, name)
	video := config.Video
	video.References.MaxImages = 2
	video.References.MinImageWidth = 600
	video.Combinations = []VideoCombination{{MaxImages: 1, AllowsMute: true}}
	enabled := true
	saved, err := svc.SaveAdminChannelModel(admin, "channel", "", ChannelModelRequest{
		ModelKey: name, DisplayName: name, Capability: "video", Protocol: protocol, CapabilityConfig: config,
		PriceTiers: []ChannelModelPriceTierRequest{{BillingMode: "fixed_request", PriceConfigured: true, UnitPriceMicrocredits: 100, Enabled: &enabled}}, Enabled: &enabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	var stored model.ChannelModel
	if err := db.First(&stored, "id = ?", saved.ID).Error; err != nil {
		t.Fatal(err)
	}
	spec, err := channelModelCapabilitySpec(stored, svc.protocolRegistry())
	if err != nil {
		t.Fatal(err)
	}
	if spec.ReferenceImageBounds == nil || spec.ReferenceImageBounds.MinImageWidth != 600 || len(spec.Combinations) != 1 {
		t.Fatalf("missing limits after save: %+v", spec)
	}
	routes := []cachedLogicalRoute{{Route: model.LogicalModelRoute{ID: "bounded", Enabled: true, Weight: 1}, ChannelModel: stored, CapabilitySpec: spec}}
	for _, check := range []struct{ width, count, eligible int }{{500, 1, 0}, {650, 1, 1}, {650, 2, 0}} {
		entries := make([]any, check.count)
		for i := range entries {
			entries[i] = map[string]any{"width": check.width, "height": 600}
		}
		intent := ModelRequestIntentFromTaskInput(map[string]any{"mode": "video", "referenceImages": entries}, "canvas_video", "")
		if got := svc.eligibleLogicalRoutes(nil, routes, intent, nil, false); len(got) != check.eligible {
			t.Errorf("route %+v: match=%+v", check, MatchCapability(spec, intent))
		}
	}
}

func TestValidateImageAndVideoTaskEnforceReferenceBoundsAndAspectRatio(t *testing.T) {
	imageProfile := &ImageCapabilityConfig{
		References: ImageReferenceConfig{
			PromptMaxChars: 2000,
			MaxImages:      4,
			ReferenceImageBounds: ReferenceImageBounds{
				MinImageWidth:       300,
				MinImageHeight:      300,
				MaxImageWidth:       4096,
				MaxImageHeight:      4096,
				MinImageAspectRatio: 0.4,
				MaxImageAspectRatio: 2.5,
			},
		},
		Size:       ImageSizeConfig{Parameter: "none", Default: "auto"},
		MaxOutputs: 4,
	}

	// Unknown dimensions are allowed so legacy unprobed images are not rejected.
	if err := validateImageTask(imageProfile, canvasGenerationInput{
		Prompt:          "portrait",
		ReferenceImages: []providerMedia{{Width: 0, Height: 0}},
	}); err != nil {
		t.Fatalf("unknown image dimensions should pass: %v", err)
	}

	// Valid 16:9 image passes both pixel and aspect-ratio checks.
	if err := validateImageTask(imageProfile, canvasGenerationInput{
		Prompt:          "portrait",
		ReferenceImages: []providerMedia{{Width: 1600, Height: 900}},
	}); err != nil {
		t.Fatalf("valid reference image should pass: %v", err)
	}

	// Too small pixel dimensions rejected with actionable message.
	if err := validateImageTask(imageProfile, canvasGenerationInput{
		Prompt:          "portrait",
		ReferenceImages: []providerMedia{{Width: 200, Height: 200}},
	}); err == nil || !strings.Contains(err.Error(), "200×200") {
		t.Fatalf("expected pixel size error, got %v", err)
	}

	// Extreme panoramic aspect ratio rejected with aspect-ratio message.
	if err := validateImageTask(imageProfile, canvasGenerationInput{
		Prompt:          "panorama",
		ReferenceImages: []providerMedia{{Width: 3000, Height: 600}},
	}); err == nil || !strings.Contains(err.Error(), "宽高比") {
		t.Fatalf("expected aspect ratio error, got %v", err)
	}

	videoProfile := &VideoCapabilityConfig{
		References: VideoReferenceConfig{
			PromptMaxChars: 2000,
			MaxImages:      2,
			ReferenceImageBounds: ReferenceImageBounds{
				MinImageAspectRatio: 0.4,
				MaxImageAspectRatio: 2.5,
			},
		},
		Duration:          VideoDurationConfig{Selection: "enum", Values: []int{5}, Default: 5},
		Ratios:            []string{"16:9"},
		DefaultRatio:      "16:9",
		Resolutions:       []string{"720p"},
		DefaultResolution: "720p",
		Operations:        []string{"image_to_video"},
		DefaultOperation:  "image_to_video",
	}
	if err := validateRegularVideoTask(videoProfile, canvasGenerationInput{
		Prompt:          "motion",
		Config:          providerConfig{VideoSeconds: "5", Size: "16:9", VQuality: "720p"},
		ReferenceImages: []providerMedia{{Width: 400, Height: 1600}},
	}); err == nil || !strings.Contains(err.Error(), "宽高比") {
		t.Fatalf("expected video reference aspect ratio error, got %v", err)
	}
}
