package app

import (
	"encoding/json"
	"errors"
	"testing"

	"yingce/backend/internal/model"

	"gorm.io/gorm"
)

func seedCLIVideoModel(t *testing.T, db *gorm.DB, id, modelKey string, operations []string, defaultOp string) {
	t.Helper()
	profile := DefaultModelCapabilityConfigForModel(string(model.ChannelInterfaceVolcengineArkVideo), modelKey)
	profile.Video.Operations = operations
	profile.Video.DefaultOperation = defaultOp
	if len(operations) == 1 && operations[0] == VideoProcessingOperationEnhance {
		profile.Video.Processing = &VideoProcessingConfig{
			FPSPolicy:        VideoProcessingFPSKeepSource,
			MaxSourceSeconds: 120,
		}
		profile.Video.References = VideoReferenceConfig{
			PromptMaxChars: DefaultVideoPromptMaxChars,
			MaxVideos:      1,
		}
	}
	cm := model.ChannelModel{
		ID:                    id,
		ChannelID:             "channel",
		ModelKey:              modelKey,
		DisplayName:           modelKey,
		Capability:            "video",
		Protocol:              model.ChannelInterfaceVolcengineArkVideo,
		CapabilityConfigJSON:  mustEncodeModelCapabilityConfig(t, profile),
		PriceCurrency:         model.PriceCurrencyCredits,
		BillingMode:           "fixed_request",
		UnitPriceMicrocredits: 100,
		PriceConfigured:       true,
		Enabled:               true,
	}
	tier := model.ChannelModelPriceTier{
		ID:                    "tier-" + id,
		ChannelModelID:        id,
		SelectorKey:           "{}",
		SelectorJSON:          "{}",
		Resolution:            "*",
		BillingMode:           "fixed_request",
		UnitPriceMicrocredits: 100,
		PriceConfigured:       true,
		Enabled:               true,
	}
	if err := db.Create(&cm).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&tier).Error; err != nil {
		t.Fatal(err)
	}
}

func loadPersistedTaskInput(t *testing.T, db *gorm.DB, taskID string) (*model.Task, map[string]any) {
	t.Helper()
	var task model.Task
	if err := db.First(&task, "id = ?", taskID).Error; err != nil {
		t.Fatalf("load task %s: %v", taskID, err)
	}
	var input map[string]any
	if err := json.Unmarshal([]byte(task.InputJSON), &input); err != nil {
		t.Fatalf("unmarshal task input: %v", err)
	}
	return &task, input
}

func TestExternalCLIGenerateVideoOperations(t *testing.T) {
	svc, db, _, _ := creationTestService(t)
	var user model.User
	if err := db.First(&user, "id = ?", "user").Error; err != nil {
		t.Fatal(err)
	}
	readyImg := model.Resource{
		ID:        "cli-video-ref-img",
		UserID:    user.ID,
		Kind:      "image",
		Status:    model.ResourceStatusReady,
		Provider:  "local",
		ObjectKey: "u/ref.png",
		MimeType:  "image/png",
	}
	if err := db.Create(&readyImg).Error; err != nil {
		t.Fatal(err)
	}

	// Put the processing-only model first so default selection must skip it.
	seedCLIVideoModel(t, db, "cm-vid-enhance", "01-enhance-only", []string{VideoProcessingOperationEnhance}, VideoProcessingOperationEnhance)
	seedCLIVideoModel(t, db, "cm-vid-all", "02-vid-all", []string{"text_to_video", "image_to_video", "reference_to_video", "audio_to_video"}, "text_to_video")
	seedCLIVideoModel(t, db, "cm-vid-i2v", "03-vid-i2v", []string{"text_to_video", "image_to_video"}, "text_to_video")

	// 1. Default video model skips enhance-only model and creates text_to_video task.
	t.Run("default_model_skips_enhance_and_uses_text_to_video", func(t *testing.T) {
		view, err := svc.ExternalCLIGenerate(&user, ExternalCLIGenerateRequest{
			Type:   "video",
			Prompt: "海边日落慢镜头",
		})
		if err != nil {
			t.Fatalf("ExternalCLIGenerate(default video) error = %v", err)
		}
		task, input := loadPersistedTaskInput(t, db, view.ID)
		if task.Model != "02-vid-all" {
			t.Fatalf("task.Model = %q, want 02-vid-all", task.Model)
		}
		if task.Operation != "text_to_video" {
			t.Fatalf("task.Operation = %q, want text_to_video", task.Operation)
		}
		meta, _ := input["metadata"].(map[string]any)
		if meta["source"] != "external_cli" || meta["videoEditOperation"] != "text_to_video" {
			t.Fatalf("metadata = %#v, want source=external_cli and videoEditOperation=text_to_video", meta)
		}
	})

	// 2. Reference image selects reference_to_video when model supports it.
	t.Run("image_ref_prefers_reference_to_video", func(t *testing.T) {
		view, err := svc.ExternalCLIGenerate(&user, ExternalCLIGenerateRequest{
			Type:             "video",
			Prompt:           "主角转身微笑",
			Model:            "02-vid-all",
			ImageResourceIDs: []string{readyImg.ID},
		})
		if err != nil {
			t.Fatalf("ExternalCLIGenerate(ref video) error = %v", err)
		}
		task, input := loadPersistedTaskInput(t, db, view.ID)
		if task.Operation != "reference_to_video" {
			t.Fatalf("task.Operation = %q, want reference_to_video", task.Operation)
		}
		meta, _ := input["metadata"].(map[string]any)
		if meta["source"] != "external_cli" || meta["videoEditOperation"] != "reference_to_video" {
			t.Fatalf("metadata = %#v, want source=external_cli and videoEditOperation=reference_to_video", meta)
		}
	})

	// 3. Reference image falls back to image_to_video on models without reference_to_video.
	t.Run("image_ref_uses_image_to_video_when_no_r2v", func(t *testing.T) {
		view, err := svc.ExternalCLIGenerate(&user, ExternalCLIGenerateRequest{
			Type:             "video",
			Prompt:           "镜头缓慢推近",
			Model:            "03-vid-i2v",
			ImageResourceIDs: []string{readyImg.ID},
		})
		if err != nil {
			t.Fatalf("ExternalCLIGenerate(i2v) error = %v", err)
		}
		task, input := loadPersistedTaskInput(t, db, view.ID)
		if task.Operation != "image_to_video" {
			t.Fatalf("task.Operation = %q, want image_to_video", task.Operation)
		}
		meta, _ := input["metadata"].(map[string]any)
		if meta["source"] != "external_cli" || meta["videoEditOperation"] != "image_to_video" {
			t.Fatalf("metadata = %#v, want source=external_cli and videoEditOperation=image_to_video", meta)
		}
	})

	// 4. Explicitly selecting an enhance-only video model returns model_capability_not_supported.
	t.Run("enhance_only_model_rejected", func(t *testing.T) {
		_, err := svc.ExternalCLIGenerate(&user, ExternalCLIGenerateRequest{
			Type:   "video",
			Prompt: "放大画面",
			Model:  "01-enhance-only",
		})
		var modelErr *ModelError
		if !errors.As(err, &modelErr) || modelErr.ErrorCode != ErrCodeModelCapabilityNotSupported {
			t.Fatalf("err = %v, want ModelError(%s)", err, ErrCodeModelCapabilityNotSupported)
		}
	})
}

func TestExternalCLIGenerateLayeredImageModel(t *testing.T) {
	svc, db, _, _ := creationTestService(t)
	var user model.User
	if err := db.First(&user, "id = ?", "user").Error; err != nil {
		t.Fatal(err)
	}
	imgProfile := DefaultModelCapabilityConfigForModel(string(model.ChannelInterfaceGeminiImage), "img-layered")
	imgProfile.Image.LayeredGeneration = ImageLayeringCapabilityConfig{
		Supported:     true,
		MinLayers:     2,
		MaxLayers:     6,
		DefaultLayers: 3,
	}
	cm := model.ChannelModel{
		ID:                    "cm-img-layered",
		ChannelID:             "channel",
		ModelKey:              "img-layered",
		DisplayName:           "分层生图",
		Capability:            "image",
		Protocol:              model.ChannelInterfaceGeminiImage,
		CapabilityConfigJSON:  mustEncodeModelCapabilityConfig(t, imgProfile),
		PriceCurrency:         model.PriceCurrencyCredits,
		BillingMode:           "fixed_request",
		UnitPriceMicrocredits: 100,
		PriceConfigured:       true,
		Enabled:               true,
	}
	tier := model.ChannelModelPriceTier{
		ID:                    "tier-img-layered",
		ChannelModelID:        cm.ID,
		SelectorKey:           "{}",
		SelectorJSON:          "{}",
		Resolution:            "*",
		BillingMode:           "fixed_request",
		UnitPriceMicrocredits: 100,
		PriceConfigured:       true,
		Enabled:               true,
	}
	if err := db.Create(&cm).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&tier).Error; err != nil {
		t.Fatal(err)
	}

	view, err := svc.ExternalCLIGenerate(&user, ExternalCLIGenerateRequest{
		Type:   "image",
		Prompt: "赛博朋克街头海报",
		Model:  "img-layered",
	})
	if err != nil {
		t.Fatalf("ExternalCLIGenerate(layered image) error = %v", err)
	}
	task, input := loadPersistedTaskInput(t, db, view.ID)
	if task.Operation != "image" {
		t.Fatalf("task.Operation = %q, want image", task.Operation)
	}
	meta, _ := input["metadata"].(map[string]any)
	if meta["source"] != "external_cli" {
		t.Fatalf("metadata = %#v, want source=external_cli", meta)
	}
}
