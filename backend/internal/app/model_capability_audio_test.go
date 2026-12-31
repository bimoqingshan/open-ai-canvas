package app

import (
	"strings"
	"testing"

	"yingce/backend/internal/model"
)

func TestAudioCapabilityValidationAndUTF16Limit(t *testing.T) {
	audioProfile := &AudioCapabilityConfig{
		PromptMaxChars:       10,
		PromptLengthUnit:     "utf16",
		RequiredOptions:      []string{"audioInstructions"},
		InstructionsMaxChars: 3,
		LyricsMaxChars:       4,
		Options: map[string]OptionConstraint{
			"audioVoice":        {Values: []any{"voice1", "voice2"}},
			"audioSpeed":        numericRange(0.5, 2.0, 0.1),
			"audioInstructions": {Values: []any{"*"}},
			"audioLyrics":       {Values: []any{"*"}},
		},
	}

	valid := canvasGenerationInput{
		Mode:     "audio",
		Prompt:   strings.Repeat("中", 8) + "🎧", // 8 + 2 = 10 UTF-16 code units
		Metadata: map[string]any{"audioLyrics": "春眠不觉"},
		Config:   providerConfig{AudioVoice: "voice1", AudioSpeed: "1.0", AudioInstructions: "轻声读"},
	}
	if err := validateAudioTaskCapability(audioProfile, valid); err != nil {
		t.Fatalf("expected valid audio task to pass, got %v", err)
	}

	// Over UTF-16 limit (11 units)
	overPrompt := valid
	overPrompt.Prompt += "字"
	if err := validateAudioTaskCapability(audioProfile, overPrompt); err == nil || !strings.Contains(err.Error(), "UTF-16") {
		t.Fatalf("expected UTF-16 prompt length error, got %v", err)
	}

	// Missing required instructions
	missingInstructions := valid
	missingInstructions.Config.AudioInstructions = ""
	if err := validateAudioTaskCapability(audioProfile, missingInstructions); err == nil {
		t.Fatal("expected missing required audioInstructions to fail")
	}

	// Over instructions length
	longInstructions := valid
	longInstructions.Config.AudioInstructions = "轻声朗读"
	if err := validateAudioTaskCapability(audioProfile, longInstructions); err == nil || !strings.Contains(err.Error(), "演绎指令") {
		t.Fatalf("expected instructions length error, got %v", err)
	}

	// Over lyrics length
	longLyrics := valid
	longLyrics.Metadata = map[string]any{"audioLyrics": "春眠不觉晓"}
	if err := validateAudioTaskCapability(audioProfile, longLyrics); err == nil || !strings.Contains(err.Error(), "歌词") {
		t.Fatalf("expected lyrics length error, got %v", err)
	}

	// Unsupported voice
	badVoice := valid
	badVoice.Config.AudioVoice = "unknown-voice"
	if err := validateAudioTaskCapability(audioProfile, badVoice); err == nil {
		t.Fatal("expected undeclared voice to fail")
	}

	// Unsupported speed
	badSpeed := valid
	badSpeed.Config.AudioSpeed = "3.0"
	if err := validateAudioTaskCapability(audioProfile, badSpeed); err == nil {
		t.Fatal("expected out-of-range speed to fail")
	}
}

func TestAudioCapabilityConfigurationAndAdmission(t *testing.T) {
	svc, db, _, _ := creationTestService(t)
	admin := &model.User{ID: "admin", Role: model.UserRoleAdmin}
	enabled := true
	profile := &AudioCapabilityConfig{
		PromptMaxChars: 4, PromptLengthUnit: "utf16",
		RequiredOptions: []string{"audioInstructions"}, InstructionsMaxChars: 3, LyricsMaxChars: 2,
		Options: map[string]OptionConstraint{"audioVoice": {Values: []any{"alloy"}}, "audioSpeed": numericRange(0.5, 2, 0.25)},
	}
	req := ChannelModelRequest{
		ModelKey: "tts-a", DisplayName: "speech", Capability: "audio", Protocol: string(model.ChannelInterfaceOpenAIAudio),
		CapabilityConfig: &ModelCapabilityConfig{Version: 1, Audio: profile}, Enabled: &enabled,
		PriceTiers: []ChannelModelPriceTierRequest{{BillingMode: "fixed_request", PriceConfigured: true, UnitPriceMicrocredits: 100, Enabled: &enabled}},
	}
	saved, err := svc.SaveAdminChannelModel(admin, "channel", "", req)
	if err != nil {
		t.Fatal(err)
	}
	items, err := svc.AdminChannelModels(admin, "channel")
	if err != nil {
		t.Fatal(err)
	}
	var audio map[string]any
	for _, item := range items {
		if item.ID == saved.ID {
			audio, _ = item.CapabilityConfig["audio"].(map[string]any)
		}
	}
	if audio["promptLengthUnit"] != "utf16" || audio["lyricsMaxChars"] != float64(2) {
		t.Fatalf("lost persisted profile: %v", audio)
	}
	catalog, err := svc.sanitizeChannelModel(saved)
	if err != nil || catalog.CapabilityConfig["audio"] == nil {
		t.Fatalf("public profile missing: %v", err)
	}
	submit := func(prompt, voice, speed, instructions, lyrics string) error {
		_, err := svc.CreateTask("user", CreateTaskRequest{
			Type: "canvas_audio", Prompt: prompt,
			Input: map[string]any{
				"mode": "audio", "metadata": map[string]any{"audioLyrics": lyrics},
				"config": map[string]any{
					"channelId": saved.ChannelID, "model": saved.ModelKey, "audioVoice": voice, "audioSpeed": speed, "audioInstructions": instructions,
					"capabilityConfig": map[string]any{"audio": map[string]any{"promptMaxChars": 999}},
				},
			},
		})
		return err
	}
	for _, row := range [][6]string{
		{"你好 🎧", "alloy", "1", "自然", "唱", "UTF-16"},
		{"你好", "echo", "1", "自然", "唱", "音色"},
		{"你好", "alloy", "1.3", "自然", "唱", "语速"},
		{"你好", "alloy", "NaN", "自然", "唱", "语速"},
		{"你好", "alloy", "1", "  ", "唱", "演绎指令"},
		{"你好", "alloy", "1", "轻声细语", "唱", "演绎指令"},
		{"你好", "alloy", "1", "自然", "平常心", "歌词"},
	} {
		if err := submit(row[0], row[1], row[2], row[3], row[4]); err == nil || !strings.Contains(err.Error(), row[5]) {
			t.Errorf("expected %s validation, got %v", row[5], err)
		}
	}
	for _, row := range []any{&model.Task{}, &model.BillingOrder{}, &model.CreditLedgerEntry{}, &model.ApiCallLog{}} {
		var count int64
		if err := db.Model(row).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("invalid input left %d %T, err=%v", count, row, err)
		}
	}
	if err := submit("你好🎧", "alloy", "1.25", "自然", "好听"); err != nil {
		t.Fatal(err)
	}
}

func TestAudioModelRouteAndManagedVoice(t *testing.T) {
	spec := AudioCapabilityConfig{
		RequiredOptions: []string{"audioInstructions", "audioVoice"}, PromptMaxChars: 3,
		Options: map[string]OptionConstraint{"audioVoice": {Values: []any{"alloy"}}, "audioSpeed": numericRange(1, 2, 0.5)},
	}.spec()
	input := map[string]any{"mode": "audio", "prompt": "你好", "config": map[string]any{"audioInstructions": "自然", "voiceProfileId": "profile-id", "audioSpeed": "1.5"}, "capabilityOptions": map[string]any{}}
	intent := ModelRequestIntentFromTaskInput(input, "canvas_audio", "audio")
	if match := MatchCapability(spec, intent); !match.Matched {
		t.Fatal(match)
	}
	spec.PromptMaxChars = 1
	if match := MatchCapability(spec, intent); match.Matched {
		t.Fatal("accepted overlong prompt")
	}
	spec.PromptMaxChars = 6
	input["config"].(map[string]any)["audioSpeed"] = "1.25"
	if MatchCapability(spec, ModelRequestIntentFromTaskInput(input, "canvas_audio", "audio")).Matched {
		t.Fatal("accepted invalid speed")
	}
}

func TestAudioModelRejectsInvalidRules(t *testing.T) {
	for _, profile := range []AudioCapabilityConfig{
		{PromptMaxChars: -1}, {PromptLengthUnit: "bytes"}, {LyricsMaxChars: -1}, {RequiredOptions: []string{"other"}},
		{Options: map[string]OptionConstraint{"audioSpeed": numericRange(2, 1, 0.5)}},
		{Options: map[string]OptionConstraint{"audioSpeed": numericRange(1, 2, 0)}},
		{Options: map[string]OptionConstraint{"audioVoice": {Values: []any{""}}}},
	} {
		if _, err := NormalizeModelCapabilityConfig("audio", "openai-audio", &ModelCapabilityConfig{Audio: &profile}); err == nil {
			t.Fatalf("accepted invalid profile %+v", profile)
		}
	}
}

func TestAudioModelProbeHonorsChannelLimits(t *testing.T) {
	profile := &AudioCapabilityConfig{
		PromptMaxChars: 4, RequiredOptions: []string{"audioInstructions"}, InstructionsMaxChars: 1,
		Options: map[string]OptionConstraint{
			"audioVoice": {Values: []any{"nova"}}, "audioFormat": {Values: []any{"wav"}}, "audioSpeed": numericRange(1.25, 2, 0.25),
		},
	}
	input := canvasGenerationInput{Prompt: "Model test.", Config: providerConfig{AudioVoice: "alloy", AudioSpeed: "1", AudioFormat: "mp3"}}
	if err := applyAudioTestSettings(&input, profile); err != nil {
		t.Fatal(err)
	}
	if input.Config.AudioVoice != "nova" || input.Config.AudioFormat != "wav" || input.Config.AudioSpeed != "1.25" || input.Config.AudioInstructions == "" || len(input.Prompt) > 4 {
		t.Fatalf("unexpected audio test settings: %#v", input)
	}
}
