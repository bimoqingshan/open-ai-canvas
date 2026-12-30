package app

import (
	"errors"
	"strings"
	"testing"

	"yingce/backend/internal/model"
	"yingce/backend/internal/protocol"
)

func TestLayeredGenerationOmittedAndBlankDescriptionsUseAutoPlanning(t *testing.T) {
	profile := DefaultImageCapabilityConfig(string(model.ChannelInterfaceOpenAIImage), "gpt-image-1")
	profile.LayeredGeneration = ImageLayeringCapabilityConfig{Supported: true, MinLayers: 3, MaxLayers: 4, DefaultLayers: 3}
	for _, descriptions := range [][]string{nil, {"", " ", "", ""}} {
		input := canvasGenerationInput{
			Mode: "image", Prompt: "海报", ImageCapability: profile,
			Config:   providerConfig{InterfaceType: string(model.ChannelInterfaceOpenAIImage), Model: "gpt-image-1", Size: "1024x1024", Count: "1"},
			Layering: &canvasImageLayering{LayerCount: 4, LayerDescriptions: descriptions},
		}
		if err := validateImageTask(profile, input); err != nil {
			t.Fatal(err)
		}
		plan, layered, err := layeredGenerationRequest(input)
		if err != nil || !layered || plan.LayerCount != 4 || plan.LayerDescriptions != nil {
			t.Fatalf("automatic plan = %#v, layered=%v err=%v", plan, layered, err)
		}
		if prompt := layeredGenerationPrompt(input.Prompt, plan.LayerCount, plan.LayerDescriptions); strings.Count(prompt, "由你根据完整画面自动规划") != 4 {
			t.Fatalf("unexpected planning prompt: %s", prompt)
		}
	}
}

func TestLayeredGenerationAdmissionPrecedesReservationAndBillsRequestedLayers(t *testing.T) {
	svc, db, _, _ := creationTestService(t)
	profile := DefaultModelCapabilityConfigForModel(string(model.ChannelInterfaceGeminiImage), "img-layered")
	profile.Image.LayeredGeneration = ImageLayeringCapabilityConfig{Supported: true, MinLayers: 3, MaxLayers: 4, DefaultLayers: 3}
	cm := model.ChannelModel{
		ID: "layered", ChannelID: "channel", ModelKey: "img-layered", Capability: "image", Protocol: model.ChannelInterfaceGeminiImage,
		CapabilityConfigJSON: mustEncodeModelCapabilityConfig(t, profile), BillingMode: "fixed_request", UnitPriceMicrocredits: 100, PriceConfigured: true, Enabled: true,
	}
	tier := newSelectionPriceTier("layered-tier", "{}", cm.ModelKey, "fixed_request")
	tier.ChannelModelID = cm.ID
	tier.UnitPriceMicrocredits = cm.UnitPriceMicrocredits
	if err := db.Create(&cm).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&tier).Error; err != nil {
		t.Fatal(err)
	}
	req := CreateTaskRequest{Type: "canvas_image", Prompt: "海报", Input: map[string]any{
		"mode": "image", "prompt": "海报", "config": map[string]any{"channelId": cm.ChannelID, "model": cm.ModelKey},
		"capabilityOptions": map[string]any{"layerCount": 4},
	}}
	for _, invalid := range []canvasImageLayering{
		{LayerCount: 3},
		{LayerCount: 4, LayerDescriptions: []string{"背景", "标题"}},
		{LayerCount: 4, LayerDescriptions: []string{strings.Repeat("字", 81), "", "", ""}},
	} {
		req.Input["layering"] = invalid
		_, err := svc.CreateTask("user", req)
		var argErr *modelCapabilityArgumentError
		if !errors.As(err, &argErr) || argErr.Field != ImageOptionLayerCount {
			t.Fatalf("layering=%+v err=%v", invalid, err)
		}
	}
	for _, row := range []any{&model.Task{}, &model.BillingOrder{}, &model.CreditLedgerEntry{}} {
		var count int64
		if err := db.Model(row).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("invalid input left %d %T, err=%v", count, row, err)
		}
	}
	req.Input["layering"] = canvasImageLayering{LayerCount: 4}
	task, err := svc.CreateTask("user", req)
	if err != nil {
		t.Fatal(err)
	}
	order, err := svc.repo.BillingOrder(task.BillingOrderID)
	if err != nil || task.Operation != ImageOperationLayeredGeneration || order.Quantity != 4 || order.AmountMicrocredits != 400 {
		t.Fatalf("operation=%s order=%+v err=%v", task.Operation, order, err)
	}
}

func TestLayeredGenerationUsesCanonicalLayeringInput(t *testing.T) {
	profile := &ImageCapabilityConfig{
		LayeredGeneration: ImageLayeringCapabilityConfig{
			Supported:     true,
			MinLayers:     3,
			MaxLayers:     6,
			DefaultLayers: 4,
		},
	}
	input := canvasGenerationInput{
		Mode:            "image",
		Prompt:          "午后的客厅里，一只猫趴在蓝色毛线球旁",
		ImageCapability: profile,
		Layering: &canvasImageLayering{
			LayerCount:        4,
			LayerDescriptions: []string{"客厅背景", "猫", "蓝色毛线球", "午后标题"},
		},
	}
	plan, layered, err := layeredGenerationRequest(input)
	if err != nil || !layered {
		t.Fatalf("layeredGenerationRequest() = %#v, %v, %v", plan, layered, err)
	}
	if plan.LayerCount != 4 || len(plan.LayerDescriptions) != 4 {
		t.Fatalf("plan = %#v", plan)
	}
	prompt := layeredGenerationPrompt(input.Prompt, plan.LayerCount, plan.LayerDescriptions)
	for _, want := range []string{"恰好 4 张", "1. 背景：客厅背景", "2. 前景 1：猫", "3. 前景 2：蓝色毛线球", "4. 前景 3：午后标题", "alpha=0"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("layered prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestLayeredGenerationAcceptsLegacyMetadataAndRejectsTwoLayers(t *testing.T) {
	profile := &ImageCapabilityConfig{
		LayeredGeneration: ImageLayeringCapabilityConfig{
			Supported:     true,
			MinLayers:     3,
			MaxLayers:     6,
			DefaultLayers: 4,
		},
	}
	legacy := canvasGenerationInput{
		Mode:            "image",
		ImageCapability: profile,
		Metadata: map[string]any{"layeredGeneration": map[string]any{
			"enabled":    true,
			"layerCount": float64(3),
		}},
	}
	plan, layered, err := layeredGenerationRequest(legacy)
	if err != nil || !layered || plan.LayerCount != 3 || plan.LayerDescriptions != nil {
		t.Fatalf("legacy request = %#v, %v, %v", plan, layered, err)
	}

	invalid := legacy
	invalid.Metadata = map[string]any{"layeredGeneration": map[string]any{
		"enabled":    true,
		"layerCount": float64(2),
	}}
	if _, layered, err = layeredGenerationRequest(invalid); err == nil || layered {
		t.Fatalf("two-layer request accepted: layered=%v err=%v", layered, err)
	}
}

func TestTaskInputDerivesLayeredGenerationOperation(t *testing.T) {
	input := map[string]any{
		"mode": "image",
		"layering": map[string]any{
			"layerCount": float64(4),
		},
	}
	layered, err := taskInputRequestsLayeredGeneration(input)
	if err != nil || !layered {
		t.Fatalf("taskInputRequestsLayeredGeneration() = %v, %v", layered, err)
	}
	input["mode"] = "video"
	if _, err = taskInputRequestsLayeredGeneration(input); err == nil {
		t.Fatal("layering must be rejected outside image tasks")
	}
}

func TestLayeredGenerationRouteKeepsLayerCountOutOfProtocolImageParameters(t *testing.T) {
	spec := CapabilitySpec{
		Version:    1,
		Capability: "image",
		Operations: []string{"image", ImageOperationLayeredGeneration},
		ImageParameters: []protocol.ImageParameter{{
			Name:   "size",
			Type:   "string",
			Values: []any{"16:9"},
		}},
		Options: map[string]OptionConstraint{
			"size":                {Values: []any{"16:9"}},
			ImageOptionLayerCount: numericRange(3, 6, 1),
		},
	}
	intent := ModelRequestIntent{
		Capability: "image",
		Operation:  ImageOperationLayeredGeneration,
		Options: map[string]any{
			"size":                "16:9",
			ImageOptionLayerCount: float64(4),
		},
	}
	if match := MatchCapability(spec, intent); !match.Matched {
		t.Fatalf("layered image request rejected: %#v", match)
	}
}
