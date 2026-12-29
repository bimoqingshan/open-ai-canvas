package app

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"yingce/backend/internal/model"
)

func dramaModelTransient(call model.ApiCallLog) bool {
	if call.Status != model.ApiCallStatusFailed || call.ProviderStatus == "cancelled" {
		return false
	}
	switch strings.ToLower(call.ErrorCode) {
	case "content_policy", "content_policy_violation", "sensitive_words_detected", "safety", "content_filter", "task_cancelled":
		return false
	}
	reason := agentModelUpstreamReason(call.StatusCode, call.ErrorCode)
	return reason == agentModelFailureTransient || reason == agentModelFailureTimeout || call.ErrorCode == string(ReasonUpstreamDNSFailed)
}

// 仅检查本作业最近两次已结算的请求，避免把其他用户的失败或内容拦截当成模型故障。
// 沿用原请求的操作、参考素材、时长与画幅。报价阶段不创建订单，最终仍走统一任务准入与预留。
func (r *dramaRun) dramaFallbackChoice(job *model.DramaJob, primary DramaModelChoice, intent ModelRequestIntent, prompt string, config map[string]any) (DramaModelChoice, error) {
	var attempts []DramaJobAttempt
	if err := json.Unmarshal([]byte(job.AttemptsJSON), &attempts); err != nil {
		return primary, err
	}
	if len(attempts) < 2 {
		return primary, nil
	}
	for _, attempt := range attempts[len(attempts)-2:] {
		if attempt.Status != string(model.TaskStatusFailed) || attempt.CostMicrocredits != 0 || attempt.TaskID == "" {
			return primary, nil
		}
		call, err := r.s.repo.LatestAPICallForTask(attempt.TaskID)
		if err != nil {
			return primary, &dramaSyncDeferred{err: err}
		}
		if !dramaModelTransient(call) {
			return primary, nil
		}
	}
	userID := r.project.UserID
	price, ok := r.s.quoteDramaChoice(userID, primary, intent)
	if !ok {
		return primary, nil
	}
	options, _, err := r.s.dramaModelOptions(userID, intent.Capability)
	if err != nil {
		return primary, &dramaSyncDeferred{err: err}
	}
	for _, option := range options {
		choice := option.Choice
		if dramaChoiceCacheKey(choice) == dramaChoiceCacheKey(primary) {
			continue
		}
		switch intent.Capability {
		case "video":
			if !dramaVideoOptionFits(option, r.settings) || option.MaxAudios < intent.Inputs["audio"] {
				continue
			}
			profile, err := r.s.dramaVideoProfile(choice)
			if err != nil || !profile.supports(intent.Operation) || (profile.PromptMaxChars > 0 && utf8.RuneCountInString(prompt) > profile.PromptMaxChars) || profile.effectiveResolution(r.settings.VideoResolution) != r.settings.VideoResolution {
				continue
			}
			if stringValue(config["videoGenerateAudio"]) == "true" && !profile.GenerateAudio {
				continue
			}
		case "text":
			budget := r.s.cloudAgentContextBudgetForRequest(CloudAgentRequest{LogicalModelID: choice.LogicalModelID, ChannelID: choice.ChannelID, ChannelModelKey: choice.ModelKey})
			if cloudAgentEstimatedTokens([]byte(prompt))+cloudAgentEstimatedTokens([]byte(stringValue(config["systemPrompt"]))) > budget.InputBudgetTokens {
				continue
			}
		}
		if cost, ok := r.s.quoteDramaChoice(userID, choice, intent); ok && cost <= price {
			return choice, nil
		}
	}
	return primary, nil
}
