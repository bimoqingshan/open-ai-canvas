package production

import "strings"

// KeyframeImagePrompt 为“关键帧先行（首帧图 → 图生视频）”模式编译单段起幅关键帧图片提示词。
func KeyframeImagePrompt(stylePrompt, visualRules, worldDirection, scene, shotSize, action, imagePrompt string, refLines []string) string {
	parts := []string{}
	if style := firstNonEmpty(StripFrameDirectives(RenderStylePrompt(stylePrompt)), "写实电影感"); style != "" {
		parts = append(parts, "画面风格："+style)
	}
	if rules := StripFrameDirectives(RenderStylePrompt(visualRules)); rules != "" {
		parts = append(parts, "统一光影与色调："+rules)
	}
	if world := strings.TrimSpace(worldDirection); world != "" {
		parts = append(parts, "世界观设定："+world)
	}
	if len(refLines) > 0 {
		parts = append(parts, "角色与场景外观严格参考所附参考图：\n"+strings.Join(refLines, "\n"))
	}
	frameDesc := firstNonEmpty(strings.TrimSpace(imagePrompt), strings.TrimSpace(action))
	if scene != "" {
		parts = append(parts, "场景："+scene)
	}
	if shotSize != "" {
		parts = append(parts, "景别构图："+shotSize)
	}
	if frameDesc != "" {
		parts = append(parts, "起幅静态画面："+frameDesc)
	}
	parts = append(parts, "电影级单帧定格画面，构图稳定清晰，无文字、无水印、无分格边框。")
	return strings.Join(parts, "\n")
}
