package app

import (
	"context"
	"testing"

	"yingce/backend/internal/model"
)

func TestValidateVideoProcessingConfig(t *testing.T) {
	valid := []*VideoProcessingConfig{
		nil,
		{FPSPolicy: VideoProcessingFPSKeepSource},
		{FPSPolicy: VideoProcessingFPSUserSelect, FPSOptions: []int{30, 60, 120}, MaxSourceSeconds: 120},
	}
	for _, value := range valid {
		if err := validateVideoProcessingConfig(value, VideoProcessingOperationEnhance); err != nil {
			t.Fatalf("validateVideoProcessingConfig(%#v) = %v", value, err)
		}
	}
	invalid := []*VideoProcessingConfig{
		{FPSPolicy: "auto"},
		{FPSPolicy: VideoProcessingFPSKeepSource, FPSOptions: []int{30}},
		{FPSPolicy: VideoProcessingFPSUserSelect},
		{FPSPolicy: VideoProcessingFPSUserSelect, FPSOptions: []int{10}},
		{FPSPolicy: VideoProcessingFPSUserSelect, FPSOptions: []int{30, 30}},
		{FPSPolicy: VideoProcessingFPSKeepSource, MaxSourceSeconds: DefaultVideoProcessingMaxSourceSeconds + 1},
	}
	for _, value := range invalid {
		if err := validateVideoProcessingConfig(value, VideoProcessingOperationEnhance); err == nil {
			t.Fatalf("validateVideoProcessingConfig(%#v) accepted invalid config", value)
		}
	}
}

func TestNormalizeVideoProcessingOptionsKeepSourceDropsFPS(t *testing.T) {
	options := map[string]any{"fps": 60, "bitrate_level": "HIGH", "bitrate": "", "unknown": "x"}
	band, err := normalizeVideoProcessingOptions(&VideoProcessingConfig{FPSPolicy: VideoProcessingFPSKeepSource}, options)
	if err != nil {
		t.Fatal(err)
	}
	if band != "le30" {
		t.Fatalf("band = %q, want le30", band)
	}
	if _, ok := options["fps"]; ok {
		t.Fatalf("keep_source must not send fps: %#v", options)
	}
	if options["bitrate_level"] != "high" || options["bitrate"] != nil || options["unknown"] != nil {
		t.Fatalf("options = %#v", options)
	}
}

func TestNormalizeVideoProcessingOptionsUserSelect(t *testing.T) {
	processing := &VideoProcessingConfig{FPSPolicy: VideoProcessingFPSUserSelect, FPSOptions: []int{30, 60, 120}}
	options := map[string]any{"fps": float64(60), "bitrate": float64(8000)}
	band, err := normalizeVideoProcessingOptions(processing, options)
	if err != nil {
		t.Fatal(err)
	}
	if band != "le60" || options["fps"] != 60 || options["bitrate"] != 8000 {
		t.Fatalf("band = %q, options = %#v", band, options)
	}
	for _, bad := range []map[string]any{{}, {"fps": 45}, {"fps": 60, "bitrate": 5}, {"fps": 60, "bitrate_level": "ultra"}} {
		if _, err := normalizeVideoProcessingOptions(processing, bad); err == nil {
			t.Fatalf("accepted invalid options %#v", bad)
		}
	}
}

func TestVideoFPSBand(t *testing.T) {
	cases := map[float64]string{0: "", 24: "le30", 30: "le30", 30.5: "le60", 60: "le60", 61: "le120", 120: "le120"}
	for fps, want := range cases {
		if got := videoFPSBand(fps); got != want {
			t.Fatalf("videoFPSBand(%v) = %q, want %q", fps, got, want)
		}
	}
}

func TestValidateVideoProcessingSourceSize(t *testing.T) {
	for _, size := range [][2]int{{854, 480}, {1920, 1080}, {1080, 1920}, {0, 0}} {
		if err := validateVideoProcessingSourceSize(size[0], size[1]); err != nil {
			t.Fatalf("size %v rejected: %v", size, err)
		}
	}
	for _, size := range [][2]int{{640, 320}, {2560, 1440}, {2000, 1000}} {
		if err := validateVideoProcessingSourceSize(size[0], size[1]); err == nil {
			t.Fatalf("size %v accepted", size)
		}
	}
}

func TestFPSBandSelectsVideoPriceTier(t *testing.T) {
	channelModel := model.ChannelModel{PriceTiers: []model.ChannelModelPriceTier{
		{ID: "1080-le30", SelectorJSON: `{"vquality":"1080p","fpsBand":"le30"}`, BillingMode: "per_second", Enabled: true, PriceConfigured: true},
		{ID: "1080-le60", SelectorJSON: `{"vquality":"1080p","fpsBand":"le60"}`, BillingMode: "per_second", Enabled: true, PriceConfigured: true},
	}}
	intent := ModelRequestIntent{Capability: "video", Inputs: map[string]int{"video": 1}, Options: map[string]any{"vquality": "1080p", "fpsBand": "le60", "videoSeconds": 5}}
	tier := channelModelPriceTierForIntent(channelModel, intent)
	if tier == nil || tier.ID != "1080-le60" {
		t.Fatalf("tier = %#v, want 1080-le60", tier)
	}
}

func TestEnhanceOperationKeepsOwnPriceSelector(t *testing.T) {
	selector := skuSelectorForIntent(ModelRequestIntent{Capability: "video", Operation: VideoProcessingOperationEnhance, Inputs: map[string]int{"video": 1}, Options: map[string]any{"vquality": "1080p", "fpsBand": "le60"}})
	if selector["operation"] != VideoProcessingOperationEnhance || selector["fpsBand"] != "le60" || selector["vquality"] != "1080p" {
		t.Fatalf("selector = %#v", selector)
	}
	ordinary := skuSelectorForIntent(ModelRequestIntent{Capability: "video", Operation: "reference_to_video", Inputs: map[string]int{"video": 1}})
	if ordinary["operation"] != "video_to_video" {
		t.Fatalf("ordinary video reference selector = %#v", ordinary)
	}
}

func TestVideoProcessingIgnoresSpoofedClientDurationAndDimensions(t *testing.T) {
	profile := DefaultModelCapabilityConfigForModel(VolcengineMediaKitEnhanceVideoProtocol, "enhance-alias")
	s, db, channel, cm := createSystemChannelSelectionFixture(t, "video", model.ChannelInterfaceType(VolcengineMediaKitEnhanceVideoProtocol), profile, []model.ChannelModelPriceTier{
		newSelectionPriceTier("enhance", `{"operation":"enhance","vquality":"1080p","fpsBand":"le30"}`, "1080p", "per_second"),
	})
	if err := db.AutoMigrate(&model.Resource{}); err != nil {
		t.Fatal(err)
	}
	center, err := newPluginRuntime(s.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	s.pluginRuntime = center
	if _, err := center.setEnabled("volcengine-mediakit", true); err != nil {
		t.Fatal(err)
	}
	owner := testGroupUserID(s)
	// 客户端上传时伪报为 1 秒、720p；后端实测为 45 秒、1080p。
	if err := db.Create(&model.Resource{
		ID: "spoofed-dur", UserID: owner, Status: "ready", MimeType: "video/mp4",
		Width: 720, Height: 1280, DurationMs: 1000,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Resource{
		ID: "spoofed-4k", UserID: owner, Status: "ready", MimeType: "video/mp4",
		Width: 720, Height: 1280, DurationMs: 5000,
	}).Error; err != nil {
		t.Fatal(err)
	}
	prevProbe := probeStoredResourceMediaFn
	probeStoredResourceMediaFn = func(_ *Service, _ context.Context, resource *model.Resource) (mediaProbeInfo, error) {
		switch resource.ID {
		case "spoofed-dur":
			return mediaProbeInfo{Width: 1080, Height: 1920, DurationMs: 45_200}, nil
		case "spoofed-4k":
			return mediaProbeInfo{Width: 3840, Height: 2160, DurationMs: 5_000}, nil
		default:
			return mediaProbeInfo{}, nil
		}
	}
	t.Cleanup(func() { probeStoredResourceMediaFn = prevProbe })

	makeInput := func(resID string) map[string]any {
		return map[string]any{
			"mode":            "video",
			"config":          map[string]any{"channelId": channel.ID, "model": cm.ModelKey, "videoSeconds": "1", "vquality": "1080p"},
			"referenceVideos": []any{map[string]any{"storageKey": "resource:" + resID, "durationMs": 1000}},
		}
	}
	input := makeInput("spoofed-dur")
	if _, err := s.prepareVideoProcessingTask(owner, input); err != nil {
		t.Fatalf("prepareVideoProcessingTask() error = %v", err)
	}
	config := input["config"].(map[string]any)
	if config["videoSeconds"] != "46" {
		t.Fatalf("videoSeconds = %v, want 46 from probed duration", config["videoSeconds"])
	}
	src := input["referenceVideos"].([]any)[0].(map[string]any)
	if src["durationMs"] != int64(45_200) || src["width"] != 1080 || src["height"] != 1920 {
		t.Fatalf("source metadata not overwritten by probe: %#v", src)
	}
	if _, err := s.prepareVideoProcessingTask(owner, makeInput("spoofed-4k")); err == nil {
		t.Fatal("expected spoofed 4K source video to be rejected by probed dimensions")
	}
}
