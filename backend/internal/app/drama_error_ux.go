package app

import "strings"

// 只转换待处理列表和下一步操作的提示。作业和尝试记录保留原始诊断，重试与计费不依赖展示文案。
func formatDramaUserError(raw, kind string) string {
	reason := strings.TrimPrefix(strings.TrimSpace(raw), "作品改编失败：")
	lower := strings.ToLower(reason)
	switch {
	case strings.HasPrefix(reason, dramaBillingReviewReason):
		return dramaBillingReviewReason
	case strings.HasPrefix(reason, "结果处理失败（保留原任务，重试不重复生成）"):
		return "结果处理失败，重试将继续处理原任务，不会重复生成。"
	case taskErrorIsModeration(reason), strings.Contains(lower, "content_policy"), strings.Contains(lower, "content_filter"):
		if kind == "cast_failed" {
			return "参考图未通过内容审核，请调整角色或场景描述后重试。"
		}
		return "内容未通过审核，请检查镜头描述和参考素材后重试。"
	case strings.Contains(lower, "http 429"), strings.Contains(lower, "rate_limit"), strings.Contains(lower, "too many requests"):
		return "生成服务当前繁忙，请稍后重试。"
	case strings.Contains(lower, "http 504"), strings.Contains(lower, "http 524"), strings.Contains(lower, "deadline exceeded"), strings.Contains(lower, "timeout"):
		return "生成服务响应超时，请先查看任务进度，确认失败后再重试。"
	case strings.Contains(lower, "json"), strings.Contains(lower, "unmarshal"), strings.Contains(reason, "分镜脚本解析失败"), strings.Contains(reason, "模型没有返回文本"):
		switch kind {
		case "paused":
			if strings.HasPrefix(reason, "分集失败") {
				return "模型返回的分集大纲不完整，请重试或改用按章分集。"
			}
			return "作品设定整理失败，请重试或更换文本模型。"
		case "episode_error":
			return "模型返回的剧本分镜格式有误，请重新改编本集或更换文本模型。"
		case "prompt":
			return "模型未能写出完整的视频提示词，请重新撰写本段。"
		default:
			return "无法读取生成结果，请查看作业详情。"
		}
	case strings.Contains(lower, "http "), taskErrorNetworkPattern.MatchString(reason), taskErrorInfrastructurePattern.MatchString(reason):
		return userFacingTaskError(reason)
	}
	return sanitizeUserVisibleError(reason)
}
