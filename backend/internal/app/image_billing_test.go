package app

import (
	"context"
	"encoding/json"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	_ "modernc.org/sqlite"
	"yingce/backend/internal/model"
	"yingce/backend/internal/protocol"
	"yingce/backend/internal/repository"
)

func imageBillingService(t *testing.T) (*Service, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.New(sqlite.Config{DriverName: "sqlite", DSN: "file:" + newID() + "?mode=memory&cache=shared"}), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.ModelChannel{}, &model.ChannelModel{}, &model.ChannelModelPriceTier{}, &model.User{}, &model.UserGroup{}, &model.UserGroupChannel{}, &model.SystemSetting{}, &model.BillingOrder{}, &model.CreditAccount{}, &model.CreditLedgerEntry{}); err != nil {
		t.Fatal(err)
	}
	ensureTestUsers(t, db, "image-user")
	s := &Service{repo: repository.New(db), dataDir: t.TempDir()}
	if err := db.Create(&model.ModelChannel{ID: "image-channel", Name: "Official Ark", Scope: model.ChannelScopeSystem, Enabled: true, ModelsJSON: `[]`}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.ChannelModel{ID: "image-model", ChannelID: "image-channel", ModelKey: seedream55Model, ProviderModelKey: seedream55Model, Capability: "image", Protocol: model.ChannelInterfaceVolcengineArkImage, Enabled: true, PriceConfigured: true, PriceCurrency: "credits"}).Error; err != nil {
		t.Fatal(err)
	}
	pricing := &model.ImagePricing{InputPriceMicrocredits: 50_000, OutputTiers: []model.ImagePriceTier{{MaxPixels: 2_610_000, UnitPriceMicrocredits: 130_000}, {MaxPixels: 4_630_000, UnitPriceMicrocredits: 230_000}}}
	tier := model.ChannelModelPriceTier{ID: "image-tier", ChannelModelID: "image-model", SelectorKey: "{}", SelectorJSON: "{}", Resolution: "*", ProviderModelKey: seedream55Model, BillingMode: "image_usage", ImagePricing: pricing, PriceConfigured: true, Enabled: true, PriceVersion: 1}
	if err := db.Create(&tier).Error; err != nil {
		t.Fatal(err)
	}
	return s, db
}

func TestImageBillingQuoteAndOrderShareSnapshot(t *testing.T) {
	s, _ := imageBillingService(t)
	intent := ModelRequestIntent{Capability: "image", Inputs: map[string]int{"image": 3}, Options: map[string]any{"count": 1}}
	order, err := s.newBillingOrderWithPriceTier("image-user", "", "test-image", "image-channel", seedream55Model, "image", "test", 1, tokenBillingEstimate{}, "image-tier", intent)
	if err != nil {
		t.Fatal(err)
	}
	if order.AmountMicrocredits != 380_000 || order.ImageInputImages != 3 || order.ImageMaxOutputImages != 1 || order.ImagePricing == nil {
		t.Fatalf("order=%#v", order)
	}
	quote := quoteFromOrder("", order, tokenBillingEstimate{})
	if quote.AmountMicrocredits != order.AmountMicrocredits || !quote.Estimated || quote.ImageUsage.InputImages != 3 {
		t.Fatalf("quote=%#v", quote)
	}
	if _, err := s.newBillingOrder("image-user", "", "test-image-missing", "image-channel", seedream55Model, "image", "test", 1, tokenBillingEstimate{}); err == nil {
		t.Fatal("missing request intent accepted")
	}
}

func TestImageBillingProviderUsageRecordedBeforeDownload(t *testing.T) {
	s, db := imageBillingService(t)
	order := &model.BillingOrder{ID: "image-order", UserID: "image-user", IdempotencyKey: "usage-before-download", Capability: "image", BillingMode: "image_usage", Status: model.BillingStatusRunning}
	if err := db.Create(order).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), providerAnalyticsKey{}, providerAnalyticsContext{Service: s, BillingOrderID: order.ID})
	result := &protocol.Result{Images: []protocol.MediaReference{{URL: "https://unreachable.invalid/image.png", Metadata: map[string]any{"size": "1536x1536"}}}, Usage: map[string]any{"input_images": float64(1), "generated_images": float64(1)}}
	request := protocol.GenerationRequest{Images: []protocol.MediaReference{{URL: "https://example.com/input.png"}}}
	if err := recordProtocolImageUsage(ctx, canvasGenerationInput{Mode: "image"}, request, result); err != nil {
		t.Fatal(err)
	}
	result.Images[0].URL = ""
	result.Images[0].DataURL = "data:image/png;base64,!invalid!"
	if _, err := finishProtocolAdapterResult(ctx, canvasGenerationInput{Mode: "image"}, protocol.UnavailableAdapter{}, request, "", result, videoPollPolicy{}); err == nil {
		t.Fatal("invalid image download unexpectedly succeeded")
	}
	saved, err := s.repo.BillingOrder(order.ID)
	if err != nil || saved.ImageUsage == nil || saved.ImageUsage.Outputs[0].Width != 1536 {
		t.Fatalf("saved=%#v err=%v", saved, err)
	}
	result.Usage["generated_images"] = float64(2)
	if err := recordProtocolImageUsage(ctx, canvasGenerationInput{Mode: "image"}, request, result); err == nil {
		t.Fatal("mismatched provider count accepted")
	}
}

func TestImageBillingSeedream55InputAndLayerReservation(t *testing.T) {
	input := canvasGenerationInput{Mode: "image", Config: providerConfig{Model: seedream55Model, InterfaceType: string(model.ChannelInterfaceVolcengineArkImage), Size: "1024x1024", Count: "1"}}
	if err := validateSeedream55Input(input); err != nil {
		t.Fatal(err)
	}
	body, err := volcengineArkImageBody(input)
	if err != nil || body["size"] != "1024x1024" {
		t.Fatalf("low tier resized: %#v err=%v", body, err)
	}
	input.Config.Count = "2"
	if validateSeedream55Input(input) == nil {
		t.Fatal("unsupported batch accepted")
	}
	inputs, outputs, err := imageBillingReservation(ModelRequestIntent{Capability: "image", Inputs: map[string]int{"image": 1}, Options: map[string]any{"layerDecomposition": true, "maxImages": 10}})
	if err != nil || inputs != 1 || outputs != 10 {
		t.Fatalf("reservation=%d/%d err=%v", inputs, outputs, err)
	}
	if _, _, err := imageBillingReservation(ModelRequestIntent{Capability: "image", Inputs: map[string]int{"image": 2}, Options: map[string]any{"layerDecomposition": true}}); err == nil {
		t.Fatal("multiple layer inputs accepted")
	}
	encoded, err := json.Marshal(quoteFromOrder("", &model.BillingOrder{BillingMode: "image_usage", ImageInputImages: 1, ImageMaxOutputImages: 10}, tokenBillingEstimate{}))
	if err != nil || len(encoded) == 0 {
		t.Fatal(err)
	}
}

func TestImageBillingOfficialCapabilityKeepsLowResolutionPresets(t *testing.T) {
	s, _ := imageBillingService(t)
	defaults := DefaultModelCapabilityConfigForModel(string(model.ChannelInterfaceVolcengineArkImage), seedream55Model)
	config, err := NormalizeModelCapabilityConfigForModel("image", string(model.ChannelInterfaceVolcengineArkImage), seedream55Model, defaults, s.protocolRegistry())
	if err != nil {
		t.Fatal(err)
	}
	if config.Image.MaxOutputs != 1 || config.Image.References.MaxImages != 10 || len(config.Image.Size.Presets) != 24 {
		t.Fatalf("image capability=%#v", config.Image)
	}
	names := map[string]bool{}
	for _, parameter := range config.Image.Parameters {
		names[parameter.Name] = true
	}
	if !names["imageResolution"] || !names["layerDecomposition"] || !names["maxImages"] {
		t.Fatalf("parameters=%#v", config.Image.Parameters)
	}
}

func TestImageBillingCostUsesIndependentSnapshotAndIsPrivate(t *testing.T) {
	s, db := imageBillingService(t)
	var tier model.ChannelModelPriceTier
	if err := db.First(&tier, "id = ?", "image-tier").Error; err != nil {
		t.Fatal(err)
	}
	tier.CostPricing = model.CreditCostPricing{Configured: true, ImagePricing: &model.ImagePricing{InputPriceMicrocredits: 10_000, OutputTiers: []model.ImagePriceTier{{UnitPriceMicrocredits: 20_000}}}}
	if err := db.Save(&tier).Error; err != nil {
		t.Fatal(err)
	}
	intent := ModelRequestIntent{Capability: "image", Inputs: map[string]int{"image": 1}, Options: map[string]any{"count": 1}}
	order, err := s.newBillingOrderWithPriceTier("image-user", "", "cost-snapshot", "image-channel", seedream55Model, "image", "test", 1, tokenBillingEstimate{}, tier.ID, intent)
	if err != nil {
		t.Fatal(err)
	}
	order.Status = model.BillingStatusSettled
	order.ImageUsage = &model.ImageBillingUsage{InputImages: 1, Outputs: []model.ImageOutputUsage{{Width: 1536, Height: 1536}}}
	order.MultiplierBasisPoints = 20_000
	cost, err := billingCreditCost(*order)
	if err != nil || cost == nil || *cost != 30_000 {
		t.Fatalf("cost=%v err=%v", cost, err)
	}
	raw, err := json.Marshal(order)
	if err != nil {
		t.Fatal(err)
	}
	var public map[string]any
	if err := json.Unmarshal(raw, &public); err != nil {
		t.Fatal(err)
	}
	if public["costPricing"] != nil || public["costImagePricing"] != nil {
		t.Fatal("internal cost exposed")
	}
}

func TestImageProxyIntentAndFixedRequestBatchBilling(t *testing.T) {
	// 1. JSON with size, quality, resolution, aspectRatio, n
	intent, err := imageProxyIntent([]byte(`{"model":"gpt-image-1","size":"2048x2048","quality":"high","n":4,"aspect_ratio":"16:9"}`))
	if err != nil {
		t.Fatal(err)
	}
	if intent.Operation != "text_to_image" || intent.Options["size"] != "2048x2048" || intent.Options["quality"] != "high" || intent.Options["aspectRatio"] != "16:9" {
		t.Fatalf("json intent = %#v", intent)
	}
	count, err := parsePositiveImageCount(intent.Options["count"])
	if err != nil || count != 4 {
		t.Fatalf("count = %d, err = %v", count, err)
	}

	// 2. Gemini generationConfig.imageConfig
	geminiIntent, err := imageProxyIntent([]byte(`{"contents":[{"parts":[{"text":"cat"},{"inlineData":{"mimeType":"image/png","data":"AA=="}}]}],"generationConfig":{"candidateCount":2,"imageConfig":{"imageSize":"4K","aspectRatio":"3:4"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if geminiIntent.Operation != "image_to_image" || geminiIntent.Inputs["image"] != 1 || geminiIntent.Options["resolution"] != "4K" || geminiIntent.Options["aspectRatio"] != "3:4" {
		t.Fatalf("gemini intent = %#v", geminiIntent)
	}

	// 3. Multipart /images/edits
	mpBody := "--testbound\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\ngpt-image-1\r\n" +
		"--testbound\r\nContent-Disposition: form-data; name=\"image\"; filename=\"a.png\"\r\nContent-Type: image/png\r\n\r\nPNG\r\n" +
		"--testbound\r\nContent-Disposition: form-data; name=\"n\"\r\n\r\n3\r\n" +
		"--testbound\r\nContent-Disposition: form-data; name=\"size\"\r\n\r\n1536x1024\r\n" +
		"--testbound\r\nContent-Disposition: form-data; name=\"quality\"\r\n\r\nhigh\r\n" +
		"--testbound--\r\n"
	mpIntent, err := imageProxyIntentWithContentType("multipart/form-data; boundary=testbound", []byte(mpBody))
	if err != nil {
		t.Fatal(err)
	}
	if mpIntent.Operation != "image_to_image" || mpIntent.Inputs["image"] != 1 || mpIntent.Options["size"] != "1536x1024" || mpIntent.Options["quality"] != "high" || mpIntent.Options["count"] != "3" {
		t.Fatalf("multipart intent = %#v", mpIntent)
	}

	// 4. Fixed-request image billing multiplies quantity by validated n and selects matching SKU tier.
	s, db := imageBillingService(t)
	if err := db.Create(&model.ChannelModel{ID: "fixed-img-model", ChannelID: "image-channel", ModelKey: "gpt-image-fixed", ProviderModelKey: "gpt-image-fixed", Capability: "image", Protocol: model.ChannelInterfaceOpenAIImage, Enabled: true, PriceConfigured: true, PriceCurrency: "credits"}).Error; err != nil {
		t.Fatal(err)
	}
	t2iTier := model.ChannelModelPriceTier{ID: "tier-t2i", ChannelModelID: "fixed-img-model", SelectorKey: `{"operation":"text_to_image","quality":"low"}`, SelectorJSON: `{"operation":"text_to_image","quality":"low"}`, Resolution: "*", ProviderModelKey: "gpt-image-fixed", BillingMode: "fixed_request", UnitPriceMicrocredits: 100_000, PriceConfigured: true, Enabled: true, PriceVersion: 1}
	i2iHighTier := model.ChannelModelPriceTier{ID: "tier-i2i-high", ChannelModelID: "fixed-img-model", SelectorKey: `{"operation":"image_to_image","quality":"high"}`, SelectorJSON: `{"operation":"image_to_image","quality":"high"}`, Resolution: "*", ProviderModelKey: "gpt-image-fixed", BillingMode: "fixed_request", UnitPriceMicrocredits: 500_000, PriceConfigured: true, Enabled: true, PriceVersion: 1}
	if err := db.Create([]model.ChannelModelPriceTier{t2iTier, i2iHighTier}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.CreditAccount{UserID: "image-user", AvailableMicrocredits: 5_000_000}).Error; err != nil {
		t.Fatal(err)
	}
	order, err := s.ReserveProxyBillingWithBody("image-user", "image-channel", "gpt-image-fixed", "image", "system_proxy", "mp-edits-1", 0, []byte(mpBody), "multipart/form-data; boundary=testbound")
	if err != nil {
		t.Fatalf("ReserveProxyBillingWithBody(multipart) error = %v", err)
	}
	if order.PriceTierID != "tier-i2i-high" || order.Quantity != 3 || order.AmountMicrocredits != 1_500_000 {
		t.Fatalf("order = tier:%s qty:%d amount:%d, want tier-i2i-high qty:3 amount:1500000", order.PriceTierID, order.Quantity, order.AmountMicrocredits)
	}

	// 5. Video proxy intent extracts resolution, duration, and image_to_video operation.
	vIntent, err := videoProxyIntentWithContentType("application/json", []byte(`{"model":"v1","image":"https://example.com/a.png","resolution":"1080p","seconds":"","duration":"5.0","generate_audio":true}`), 5)
	if err != nil {
		t.Fatal(err)
	}
	if vIntent.Operation != "image_to_video" || vIntent.Inputs["image"] != 1 || vIntent.Options["vquality"] != "1080p" || vIntent.Options["videoSeconds"] != int64(5) || vIntent.Options["videoGenerateAudio"] != "true" {
		t.Fatalf("video intent = %#v", vIntent)
	}

	// 6. Gemini snake_case generation_config / image_config / candidate_count extraction.
	snakeIntent, err := imageProxyIntent([]byte(`{"contents":[{"parts":[{"text":"cat"},{"inline_data":{"mime_type":"image/png","data":"AA=="}}]}],"generation_config":{"candidate_count":3,"image_config":{"image_size":"2K","aspect_ratio":"16:9"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if snakeIntent.Operation != "image_to_image" || snakeIntent.Inputs["image"] != 1 || snakeIntent.Options["count"] != int64(3) || snakeIntent.Options["resolution"] != "2K" || snakeIntent.Options["aspectRatio"] != "16:9" {
		t.Fatalf("gemini snake_case intent = %#v", snakeIntent)
	}
}

func TestReserveProxyAudioPerSecondDefaultsQuantityAndRejectsEmptyBody(t *testing.T) {
	s, db := imageBillingService(t)
	if err := db.Create(&model.ModelChannel{ID: "audio-channel", Name: "Audio", APIFormat: "openai", BaseURL: "https://api.example.com", Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.ChannelModel{
		ID:                    "tts-per-second",
		ChannelID:             "audio-channel",
		ModelKey:              "tts-1",
		ProviderModelKey:      "tts-1",
		Capability:            "audio",
		Protocol:              model.ChannelInterfaceOpenAIAudio,
		BillingMode:           "per_second",
		UnitPriceMicrocredits: 100_000,
		PriceConfigured:       true,
		PriceCurrency:         "credits",
		Enabled:               true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.CreditAccount{UserID: "audio-user", AvailableMicrocredits: 1_000_000}).Error; err != nil {
		t.Fatal(err)
	}
	ensureTestUsers(t, db, "audio-user")
	order, err := s.ReserveProxyBillingWithBody("audio-user", "audio-channel", "tts-1", "audio", "system_proxy", "audio-proxy-1", 0, []byte(`{"model":"tts-1","input":"hello"}`), "application/json")
	if err != nil {
		t.Fatalf("ReserveProxyBillingWithBody(audio, qty=0) error = %v", err)
	}
	if order.Quantity != 1 || order.AmountMicrocredits != 100_000 {
		t.Fatalf("audio order = qty:%d amount:%d, want qty:1 amount:100000", order.Quantity, order.AmountMicrocredits)
	}
	if err := s.MarkBillingRunning(order.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SettleProxyBilling(order.ID, "audio", nil); err == nil {
		t.Fatal("SettleProxyBilling with empty audio body should fail instead of settling minimum preauth")
	}
}

func TestCreateTaskRejectsUnprivilegedAgentRequests(t *testing.T) {
	s, _ := imageBillingService(t)
	for _, key := range []string{"agentRequests", "agentrequests", "AgentRequests"} {
		_, err := s.CreateTask("user-1", CreateTaskRequest{
			Type:      "text",
			Operation: "chat",
			Prompt:    "hi",
			Input: map[string]any{
				key: map[string]any{"chatCompletion": map[string]any{"n": 4}},
			},
		})
		if err == nil {
			t.Fatalf("expected unprivileged CreateTask with input.%s to be rejected", key)
		}
	}
}

func TestImageProxySequentialAndLayerDecompositionCounts(t *testing.T) {
	seqIntent, err := imageProxyIntent([]byte(`{"model":"seedream","prompt":"set","sequential_image_generation":"auto","sequential_image_generation_options":{"max_images":7}}`))
	if err != nil {
		t.Fatalf("sequential intent error = %v", err)
	}
	qty, err := imageRequestedOutputCount(seqIntent)
	if err != nil || qty != 7 {
		t.Fatalf("sequential qty=%d err=%v, want 7", qty, err)
	}
	defaultSeqIntent, err := imageProxyIntent([]byte(`{"model":"seedream","prompt":"set","sequential_image_generation":"auto"}`))
	if err != nil {
		t.Fatalf("default sequential intent error = %v", err)
	}
	qty, err = imageRequestedOutputCount(defaultSeqIntent)
	if err != nil || qty != 15 {
		t.Fatalf("default sequential qty=%d err=%v, want 15", qty, err)
	}
	layerIntent, err := imageProxyIntent([]byte(`{"model":"seedream","image":"https://example.com/in.png","layer_decomposition":true,"layer_decomposition_options":{"max_images":12}}`))
	if err != nil {
		t.Fatalf("layer intent error = %v", err)
	}
	if layerIntent.Operation != ImageOperationDecomposition {
		t.Fatalf("layer operation=%q, want %q", layerIntent.Operation, ImageOperationDecomposition)
	}
	qty, err = imageRequestedOutputCount(layerIntent)
	if err != nil || qty != 12 {
		t.Fatalf("layer qty=%d err=%v, want 12", qty, err)
	}
}
