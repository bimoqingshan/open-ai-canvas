package app

import (
	"fmt"
	"math"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// 音频限制按参数独立启用，未设置的参数沿用协议自身的约束。
type AudioCapabilityConfig struct {
	PromptMaxChars       int                         `json:"promptMaxChars,omitempty"`
	PromptLengthUnit     string                      `json:"promptLengthUnit,omitempty"`
	RequiredOptions      []string                    `json:"requiredOptions,omitempty"`
	InstructionsMaxChars int                         `json:"instructionsMaxChars,omitempty"`
	LyricsMaxChars       int                         `json:"lyricsMaxChars,omitempty"`
	Options              map[string]OptionConstraint `json:"options,omitempty"`
}

func (a AudioCapabilityConfig) spec() CapabilitySpec {
	return CapabilitySpec{
		Version: 1, Capability: "audio", Options: a.Options,
		PromptMaxChars: a.PromptMaxChars, PromptLengthUnit: a.PromptLengthUnit,
		RequiredOptions: a.RequiredOptions, InstructionsMaxChars: a.InstructionsMaxChars,
		LyricsMaxChars: a.LyricsMaxChars,
	}
}

func audioOptionName(name string) bool {
	return isCapabilityOptionFor("audio", name) || name == "audioLyrics"
}

func validateAudioOptionRules(spec CapabilitySpec) error {
	if spec.Capability != "audio" {
		if spec.PromptMaxChars != 0 || spec.PromptLengthUnit != "" || len(spec.RequiredOptions) > 0 || spec.InstructionsMaxChars != 0 || spec.LyricsMaxChars != 0 {
			return BadAuthRequest("仅音频模型支持音频参数限制")
		}
		return nil
	}
	if spec.PromptMaxChars < 0 || spec.PromptMaxChars > 1_000_000 || spec.InstructionsMaxChars < 0 || spec.LyricsMaxChars < 0 {
		return BadAuthRequest("音频提示词上限须在 0 到 1000000 之间，演绎指令和歌词上限不能小于 0")
	}
	if spec.PromptLengthUnit != "" && spec.PromptLengthUnit != "utf16" {
		return BadAuthRequest("音频提示词长度单位仅支持默认字符数或 utf16")
	}
	for _, name := range spec.RequiredOptions {
		if !audioOptionName(name) {
			return BadAuthRequest("无效的音频必填参数：" + name)
		}
	}
	for name, constraint := range spec.Options {
		if !audioOptionName(name) {
			continue
		}
		if constraint.Min != nil && (name != "audioSpeed" || *constraint.Min <= 0) {
			return BadAuthRequest("仅语速支持数值范围，且最小值必须大于 0")
		}
		for _, value := range constraint.Values {
			if name == "audioSpeed" {
				if normalizedScalar(value) == "*" {
					continue
				}
				speed, ok := numericScalar(value)
				if !ok || speed <= 0 || math.IsNaN(speed) || math.IsInf(speed, 0) {
					return BadAuthRequest("语速必须大于 0")
				}
			} else if text, ok := value.(string); !ok || strings.TrimSpace(text) == "" {
				return BadAuthRequest("音频参数选项必须为非空文本")
			}
		}
	}
	return nil
}

func audioCapabilityIssue(spec CapabilitySpec, intent ModelRequestIntent) (string, string) {
	if spec.PromptMaxChars > 0 {
		length, unit := 0, "字符"
		if spec.PromptLengthUnit == "utf16" {
			unit = "UTF-16 单元"
			for _, r := range intent.audioPrompt {
				length += utf16.RuneLen(r)
			}
		} else {
			length = utf8.RuneCountInString(intent.audioPrompt)
		}
		if length > spec.PromptMaxChars {
			return "prompt", fmt.Sprintf("音频提示词长度为 %d %s，超过模型上限 %d", length, unit, spec.PromptMaxChars)
		}
	}
	value := func(name string) any {
		if option, ok := intent.Options[name]; ok {
			return option
		}
		return intent.audioOptions[name]
	}
	for _, name := range spec.RequiredOptions {
		if name == "audioVoice" && intent.voiceProfileID != "" {
			continue
		}
		if inactiveCapabilityOptionValue(name, value(name)) {
			return name, "当前音频模型要求填写" + capabilityOptionLabel(name)
		}
	}
	for _, name := range []string{"audioVoice", "audioFormat", "audioSpeed", "audioInstructions", "audioLyrics"} {
		if name == "audioVoice" && intent.voiceProfileID != "" {
			continue
		}
		option := value(name)
		if option == nil {
			continue
		}
		text, isText := option.(string)
		if isText && strings.TrimSpace(text) == "" {
			continue
		}
		if constraint, ok := spec.Options[name]; ok {
			if name == "audioSpeed" {
				speed, numeric := numericScalar(option)
				if !numeric || math.IsNaN(speed) || math.IsInf(speed, 0) {
					return name, "语速必须是有效数字"
				}
				if constraint.Min != nil {
					option = speed
				}
			}
			if !matchOptionConstraint(name, constraint, option) {
				return name, capabilityOptionLabel(name) + "超出当前音频模型支持范围"
			}
		}
		if name == "audioInstructions" && spec.InstructionsMaxChars > 0 && utf8.RuneCountInString(strings.TrimSpace(text)) > spec.InstructionsMaxChars {
			return name, fmt.Sprintf("演绎指令长度不能超过 %d 字符", spec.InstructionsMaxChars)
		}
		if name == "audioLyrics" && spec.LyricsMaxChars > 0 && utf8.RuneCountInString(strings.TrimSpace(text)) > spec.LyricsMaxChars {
			return name, fmt.Sprintf("歌词长度不能超过 %d 字符", spec.LyricsMaxChars)
		}
	}
	return "", ""
}

func validateAudioTaskCapability(profile *AudioCapabilityConfig, input canvasGenerationInput) error {
	if profile == nil {
		return nil
	}
	cfg := input.Config
	lyrics, ok := input.Metadata["audioLyrics"].(string)
	if !ok && input.Metadata["audioLyrics"] != nil {
		return newModelCapabilityArgumentError("audioLyrics", "invalid_type", BadAuthRequest("歌词必须为文本"))
	}
	intent := ModelRequestIntent{
		audioPrompt: input.Prompt, voiceProfileID: cfg.VoiceProfileID,
		Options: map[string]any{
			"audioVoice": cfg.AudioVoice, "audioFormat": cfg.AudioFormat, "audioSpeed": cfg.AudioSpeed,
			"audioInstructions": cfg.AudioInstructions, "audioLyrics": lyrics,
		},
	}
	if field, issue := audioCapabilityIssue(profile.spec(), intent); issue != "" {
		return newModelCapabilityArgumentError(field, "unsupported_value", BadAuthRequest(issue))
	}
	return nil
}
