package app

import (
	"slices"
	"strings"
)

// VideoCombination 描述单条视频供货线路同时支持的分辨率、比例、时长、静音和参考素材上限。
// 不同线路的上限不能拼接；数字字段为 0 表示该线路不支持此类参考素材，不代表不限。
type VideoCombination struct {
	Resolutions             []string `json:"resolutions,omitempty"`
	Ratios                  []string `json:"ratios,omitempty"`
	Seconds                 []int    `json:"seconds,omitempty"`
	MaxImages               int      `json:"maxImages"`
	MaxVideos               int      `json:"maxVideos"`
	MaxAudios               int      `json:"maxAudios"`
	MaxTotalReferences      *int     `json:"maxTotalReferences,omitempty"`
	MaxVideoAudioReferences *int     `json:"maxVideoAudioReferences,omitempty"`
	RequiresImage           bool     `json:"requiresImage"`
	AudioRequiresImage      bool     `json:"audioRequiresImage"`
	VideoRequiresImage      bool     `json:"videoRequiresImage"`
	AllowsMute              bool     `json:"allowsMute"`
}

const unavailableVideoCombination = "没有供货线路同时支持当前分辨率、比例、时长、声音和参考素材，请调整视频设置或参考素材"

func validateVideoCombinations(rules []VideoCombination) error {
	for _, rule := range rules {
		if min(rule.MaxImages, rule.MaxVideos, rule.MaxAudios) < 0 ||
			(rule.MaxTotalReferences != nil && *rule.MaxTotalReferences < 0) ||
			(rule.MaxVideoAudioReferences != nil && *rule.MaxVideoAudioReferences < 0) ||
			(rule.RequiresImage && rule.MaxImages == 0) {
			return BadAuthRequest("视频供货组合的素材数量限制无效")
		}
		if slices.ContainsFunc(rule.Seconds, func(n int) bool { return n <= 0 }) ||
			slices.ContainsFunc(rule.Resolutions, func(s string) bool { return strings.TrimSpace(s) == "" }) ||
			slices.ContainsFunc(rule.Ratios, func(s string) bool { return strings.TrimSpace(s) == "" }) {
			return BadAuthRequest("视频供货组合的分辨率、比例或时长无效")
		}
	}
	return nil
}

func matchesVideoCombination(rules []VideoCombination, inputs map[string]int, resolution, ratio string, seconds int, mute bool) bool {
	if len(rules) == 0 {
		return true
	}
	images, videos, audios := inputs["image"], inputs["video"], inputs["audio"]
	for _, r := range rules {
		if (mute && !r.AllowsMute) || images > r.MaxImages || videos > r.MaxVideos || audios > r.MaxAudios ||
			(r.MaxTotalReferences != nil && images+videos+audios > *r.MaxTotalReferences) ||
			(r.MaxVideoAudioReferences != nil && videos+audios > *r.MaxVideoAudioReferences) ||
			(images == 0 && (r.RequiresImage || (videos > 0 && r.VideoRequiresImage) || (audios > 0 && r.AudioRequiresImage))) {
			continue
		}
		if (seconds != 0 && len(r.Seconds) > 0 && !slices.Contains(r.Seconds, seconds)) ||
			(ratio != "" && len(r.Ratios) > 0 && !videoRatioAllowed(r.Ratios, ratio)) ||
			(resolution != "" && len(r.Resolutions) > 0 && !slices.ContainsFunc(r.Resolutions, func(value string) bool {
				return capabilityOptionValuesEqual("vquality", value, resolution)
			})) {
			continue
		}
		return true
	}
	return false
}

func matchesVideoIntent(spec CapabilitySpec, intent ModelRequestIntent) bool {
	resolution := stringValue(intent.Options["vquality"])
	if isAutomaticVideoResolution(resolution) {
		resolution = spec.DefaultVideoResolution
	}
	ratio := firstNonEmpty(stringValue(intent.Options["size"]), spec.DefaultVideoRatio)
	seconds, _ := numericScalar(intent.Options["videoSeconds"])
	mute := spec.DefaultVideoMute
	if audio, ok := intent.Options["videoGenerateAudio"]; ok {
		mute = normalizedScalar(audio) == "false" && matchOptionConstraint("videoGenerateAudio", spec.Options["videoGenerateAudio"], true)
	}
	return matchesVideoCombination(spec.Combinations, intent.Inputs, resolution, ratio, int(seconds), mute)
}
