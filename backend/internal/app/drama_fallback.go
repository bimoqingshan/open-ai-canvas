package app

import (
	"encoding/json"
	"slices"
	"time"
	"unicode/utf8"

	"yingce/backend/internal/model"
)

func dramaModelTransient(call model.ApiCallLog) bool {
	reason, eligible := dramaCallRetryReason(call)
	return eligible && (reason == agentModelFailureTransient || reason == agentModelFailureTimeout || call.ErrorCode == string(ReasonUpstreamDNSFailed))
}

type dramaFallbackHealth struct {
	total, failures int
}

func (h dramaFallbackHealth) unhealthy() bool {
	return h.failures >= 3 && h.failures*100 >= h.total*60
}

// 目录成功率包含其他用户和内容拒绝。自动切换只参考本人的成功与临时故障。
func (r *dramaRun) recentFallbackHealth(capability string) (map[string]dramaFallbackHealth, error) {
	// SQLite 按秒记录时间，查询右端不含边界，需覆盖当前秒内刚完成的请求。
	end := time.Now().Truncate(time.Second).Add(time.Second)
	calls, err := r.s.repo.RecentDramaModelCalls(r.project.UserID, capability, end.Add(-5*time.Minute), end, 50)
	if err != nil {
		return nil, err
	}
	health := make(map[string]dramaFallbackHealth)
	for _, call := range calls {
		key := dramaChoiceCacheKey(DramaModelChoice{LogicalModelID: call.LogicalModelID, ChannelID: call.ChannelID, ModelKey: call.Model})
		sample := health[key]
		if dramaModelTransient(call.ApiCallLog) {
			sample.failures++
		} else if call.Status != model.ApiCallStatusSucceeded {
			continue
		}
		sample.total++
		health[key] = sample
	}
	return health, nil
}

// 首选项只调整本次目录的顺序，不绕过校验，也不改变其余选项的相对顺序。
func (r *dramaRun) fallbackOptions(capability string) ([]DramaModelOption, error) {
	options, _, err := r.s.dramaModelOptions(r.project.UserID, capability)
	if err != nil {
		return nil, err
	}
	preferred := r.settings.FallbackModels.choice(capability)
	if !preferred.Empty() {
		index := slices.IndexFunc(options, func(option DramaModelOption) bool {
			return dramaSameChoice(option.Choice, preferred)
		})
		if index > 0 {
			first := options[index]
			copy(options[1:index+1], options[:index])
			options[0] = first
		}
	}
	return options, nil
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
	options, err := r.fallbackOptions(intent.Capability)
	if err != nil {
		return primary, &dramaSyncDeferred{err: err}
	}
	health, err := r.recentFallbackHealth(intent.Capability)
	if err != nil {
		return primary, &dramaSyncDeferred{err: err}
	}
	for _, option := range options {
		choice := option.Choice
		if dramaSameChoice(choice, primary) || health[dramaChoiceCacheKey(choice)].unhealthy() {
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
