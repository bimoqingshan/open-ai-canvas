package app

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestVideoCombinationsRequireOneCompleteRoute(t *testing.T) {
	mixed := 5
	config := &ModelCapabilityConfig{Version: 1, Video: &VideoCapabilityConfig{
		References:        VideoReferenceConfig{PromptMaxChars: 8000, MaxImages: 9, MaxVideos: 10, MaxAudios: 10},
		Duration:          VideoDurationConfig{Selection: "range", Min: 2, Max: 30, Step: 1, Default: 4},
		Ratios:            []string{"16:9", "21:9"},
		DefaultRatio:      "16:9",
		Resolutions:       []string{"480p", "720p", "2160p"},
		DefaultResolution: "720p",
		GenerateAudio:     VideoBooleanConfig{Supported: true, Default: true},
		Operations:        []string{"text_to_video", "image_to_video", "reference_to_video"},
		DefaultOperation:  "text_to_video",
		Combinations: []VideoCombination{
			{Resolutions: []string{"720p"}, Seconds: []int{2, 3, 4}, Ratios: []string{"16:9"}, MaxImages: 2, AllowsMute: true},
			{Resolutions: []string{"720p", "2160p"}, Seconds: []int{4, 16}, Ratios: []string{"16:9"}, MaxImages: 3, MaxVideos: 5, MaxAudios: 5, MaxVideoAudioReferences: &mixed},
			{Resolutions: []string{"480p"}, Seconds: []int{4}, MaxImages: 1, MaxVideos: 1, MaxAudios: 1, AudioRequiresImage: true, VideoRequiresImage: true, AllowsMute: true},
			{Resolutions: []string{"480p"}, Seconds: []int{16}, MaxImages: 1, RequiresImage: true},
		},
	}}
	if err := validateVideoCapabilityConfig(config.Video); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(config)
	if err != nil || !strings.Contains(string(encoded), `"maxVideos":0`) || !strings.Contains(string(encoded), `"allowsMute":false`) {
		t.Fatalf("lossy serialization %s %v", encoded, err)
	}
	var stored ModelCapabilityConfig
	if err = json.Unmarshal(encoded, &stored); err != nil {
		t.Fatal(err)
	}
	spec, err := CapabilitySpecFromModelCapabilityConfig(&stored, "video")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		res, ratio, seconds, sound string
		images, videos, audios     int
		ok                         bool
	}{
		{"720p", "16:9", "2", "false", 0, 0, 0, true},
		{"720p", "16:9", "2", "true", 0, 1, 0, false},
		{"720p", "16:9", "4", "true", 0, 1, 0, true},
		{"720p", "16:9", "4", "false", 0, 1, 0, false},
		{"720p", "21:9", "4", "true", 0, 0, 0, false},
		{"2160p", "16:9", "16", "true", 0, 2, 3, true},
		{"2160p", "16:9", "16", "true", 0, 3, 3, false},
		{"2160p", "16:9", "4", "false", 0, 0, 0, false},
		{"480p", "21:9", "4", "false", 0, 1, 0, false},
		{"480p", "21:9", "4", "false", 0, 0, 1, false},
		{"480p", "21:9", "4", "false", 1, 1, 1, true},
		{"480p", "21:9", "16", "true", 0, 0, 0, false},
		{"480p", "21:9", "16", "true", 1, 0, 0, true},
	} {
		intent := ModelRequestIntent{
			Capability: "video",
			Inputs:     map[string]int{"image": tc.images, "video": tc.videos, "audio": tc.audios},
			Options:    map[string]any{"vquality": tc.res, "size": tc.ratio, "videoSeconds": tc.seconds, "videoGenerateAudio": tc.sound},
		}
		if match := MatchCapability(spec, intent); match.Matched != tc.ok {
			t.Errorf("route %+v: %+v", tc, match)
		}
		input := canvasGenerationInput{
			Mode:            "video",
			Prompt:          "镜头",
			Config:          providerConfig{VQuality: tc.res, Size: tc.ratio, VideoSeconds: tc.seconds, VideoGenerateAudio: tc.sound},
			ReferenceImages: make([]providerMedia, tc.images),
			ReferenceVideos: make([]providerMedia, tc.videos),
			ReferenceAudios: make([]providerMedia, tc.audios),
		}
		if err := validateVideoTask(stored.Video, input); (err == nil) != tc.ok {
			t.Errorf("submission %+v: %v", tc, err)
		}
	}
	if err := validateVideoCombinations([]VideoCombination{}); err != nil {
		t.Fatal(err)
	}
	if !matchesVideoCombination(nil, nil, "4k", "16:9", 16, true) {
		t.Fatal("legacy capability changed")
	}
}
