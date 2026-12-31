package app

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
	"yingce/backend/internal/production"
	"yingce/backend/internal/repository"
)

// 候选文本只挂在原失败作业上。保留媒体任务绑定，调度器不会把文本当作图片或视频自动回写。
func bindDramaSafeRewritePreview(tx *repository.Repository, job *model.DramaJob, taskID string) error {
	var payload dramaRevisionPayload
	if err := json.Unmarshal([]byte(job.PayloadJSON), &payload); err != nil {
		return err
	}
	payload.SafeRewriteTaskID = taskID
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	job.PayloadJSON = string(encoded)
	return tx.BindDramaJobTask(job, model.DramaJobFailed, job.TaskID)
}

func dramaSafeRewriteTarget(repo *repository.Repository, job *model.DramaJob, source *model.Task) (bool, error) {
	if source.MediaRecoveryJSON != "" || strings.TrimSpace(source.Prompt) == "" {
		return false, nil
	}
	if id, err := dramaTaskResource(source); err != nil || id != "" {
		return false, nil
	}
	if !isDramaModerationError(source.Error) {
		call, err := repo.LatestAPICallForTask(source.ID)
		if err != nil || !(isDramaModerationError(call.ErrorCode) || isDramaModerationError(call.Error) || strings.EqualFold(call.ErrorCode, "safety")) {
			return false, err
		}
	}
	var payload dramaRevisionPayload
	if err := json.Unmarshal([]byte(job.PayloadJSON), &payload); err != nil {
		return false, err
	}
	targets := repository.DramaRetryTargets{}
	switch job.Kind {
	case model.DramaJobCastImage:
		cast, err := repo.DramaCast(job.ProjectID, job.CastID)
		if err != nil || cast.Revision != payload.Revision || cast.Locked || cast.ImageStatus != model.DramaMediaFailed {
			return false, err
		}
		targets.Casts = []string{cast.ID}
	case model.DramaJobSegmentVideo:
		segment, err := repo.DramaSegment(job.ProjectID, job.ShotID)
		if err != nil || segment.Revision != payload.Revision || segment.EpisodeID != job.EpisodeID || !dramaPromptReady(*segment) {
			return false, err
		}
		episode, err := repo.DramaEpisode(job.ProjectID, job.EpisodeID)
		if err != nil || episode.RewriteReviewRequired {
			return false, err
		}
		targets.Segments = []string{segment.ID}
	default:
		return false, nil
	}
	latest, err := repo.LatestFailedDramaMediaJobs(job.ProjectID, targets)
	if err != nil || len(latest) != 1 || latest[0].ID != job.ID || latest[0].TaskID != source.ID {
		return false, err
	}
	return dramaSafeRewriteReferences(repo, source)
}

func dramaSafeRewriteReferences(repo *repository.Repository, source *model.Task) (bool, error) {
	var original struct {
		Images []providerMedia `json:"referenceImages"`
		Audios []providerMedia `json:"referenceAudios"`
	}
	if err := json.Unmarshal([]byte(source.InputJSON), &original); err != nil {
		return false, err
	}
	kinds := make(map[string]string)
	ids := make([]string, 0, len(original.Images)+len(original.Audios))
	for kind, refs := range map[string][]providerMedia{"image": original.Images, "audio": original.Audios} {
		for _, ref := range refs {
			id, ok := strings.CutPrefix(ref.StorageKey, "resource:")
			if !ok || id == "" || kinds[id] != "" && kinds[id] != kind {
				return false, nil
			}
			if kinds[id] == "" {
				kinds[id] = kind
				ids = append(ids, id)
			}
		}
	}
	resources, err := repo.ResourcesForUserIDs(source.UserID, ids)
	if err != nil || len(resources) != len(ids) {
		return false, err
	}
	for _, resource := range resources {
		if resource.Kind != kinds[resource.ID] || resource.Status != model.ResourceStatusReady {
			return false, nil
		}
	}
	return true, nil
}

func isDramaModerationError(value string) bool {
	lower := strings.ToLower(value)
	return taskErrorIsModeration(value) || strings.Contains(lower, "content_policy") || strings.Contains(lower, "content_filter")
}

func (r *dramaRun) safeRewritePlan(job *model.DramaJob, source *model.Task) (*dramaRecoveryPlan, error) {
	var payload dramaRevisionPayload
	if err := json.Unmarshal([]byte(job.PayloadJSON), &payload); err != nil {
		return nil, err
	}
	var original map[string]any
	if err := json.Unmarshal([]byte(source.InputJSON), &original); err != nil {
		return nil, err
	}
	metadata, ok := original["metadata"].(map[string]any)
	if !ok {
		return nil, errors.New("原媒体任务缺少短剧作业信息")
	}
	if payload.SafeRewriteTaskID == "" {
		// 仅发送正文，附件说明必须与视频协议绑定的固定前缀完全一致。
		body := source.Prompt
		if header, _ := metadata[dramaAttachmentHeaderKey].(string); header != "" {
			body = strings.TrimPrefix(body, header+"\n\n")
		}
		input := r.textInput(job, production.SafeRewriteSystemPrompt(), DramaStepPrompt)
		textMetadata := input["metadata"].(map[string]any)
		textMetadata["dramaRecovery"], textMetadata["safeRewriteSourceTaskId"] = dramaSafeRewrite, source.ID
		return r.safeRewriteRequest(dramaSafeRewrite, r.settings.Models.textFor(DramaStepPrompt), "text", "text", body, input)
	}
	preview, err := dramaSafeRewritePreview(r.s.repo, job, source, payload.SafeRewriteTaskID)
	if err != nil {
		return nil, err
	}
	plan := &dramaRecoveryPlan{preview: &preview}
	if preview.Status != "ready" {
		return plan, nil
	}
	// 只复用原作业的创作参数和绑定。模型路由、价格与资源权限由正式准入重新确认。
	originalConfig, _ := original["config"].(map[string]any)
	choice := DramaModelChoice{LogicalModelID: source.LogicalModelID}
	if choice.LogicalModelID == "" {
		choice.ChannelID, _ = originalConfig["channelId"].(string)
		choice.ModelKey, _ = originalConfig["channelModelKey"].(string)
		choice.ModelKey = firstNonEmpty(choice.ModelKey, source.Model)
	}
	config := map[string]any{}
	for _, key := range []string{"count", "size", "quality", "imageResolution", "imageParameters", "videoSeconds", "vquality", "videoGenerateAudio"} {
		if value, ok := originalConfig[key]; ok {
			config[key] = value
		}
	}
	metadata["dramaRecovery"], metadata["safeRewriteSourceTaskId"] = dramaApplySafeRewrite, source.ID
	input := map[string]any{"metadata": metadata, "config": config}
	for _, key := range []string{"referenceImages", "referenceAudios"} {
		if value, ok := original[key]; ok {
			input[key] = value
		}
	}
	media, err := r.safeRewriteRequest(dramaApplySafeRewrite, choice, strings.TrimPrefix(source.Type, "canvas_"), source.Operation, preview.CandidatePrompt, input)
	if err != nil {
		return nil, err
	}
	if media == nil {
		preview.Error = "当前模型或素材无法按原参数重新提交，请检查设置后重试。"
		return plan, nil
	}
	media.preview = &preview
	return media, nil
}

func (r *dramaRun) safeRewriteRequest(action string, choice DramaModelChoice, capability, operation, prompt string, input map[string]any) (*dramaRecoveryPlan, error) {
	options, _, err := r.s.dramaModelOptions(r.project.UserID, capability)
	if err != nil {
		return nil, err
	}
	for _, option := range options {
		if dramaChoiceCacheKey(option.Choice) == dramaChoiceCacheKey(choice) {
			req := dramaTaskRequest(r.project.ID, option.Choice, capability, operation, prompt, input)
			return r.prepareRecoveryPlan(action, option.Choice, req)
		}
	}
	return nil, nil
}

func dramaSafeRewritePreview(repo *repository.Repository, job *model.DramaJob, source *model.Task, taskID string) (DramaSafeRewritePreview, error) {
	preview := DramaSafeRewritePreview{TaskID: taskID, Status: "failed", OriginalPrompt: source.Prompt}
	task, err := repo.TaskForUser(source.UserID, taskID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		preview.Error = "润色记录已失效，请手动修改原稿。"
		return preview, nil
	}
	if err != nil {
		return preview, err
	}
	var input struct {
		Metadata struct {
			SourceID string `json:"safeRewriteSourceTaskId"`
			Action   string `json:"dramaRecovery"`
		} `json:"metadata"`
	}
	prefix, matches := strings.CutSuffix(source.Prompt, task.Prompt)
	if !matches || !dramaTaskMatchesJob(task, job) || task.Type != "canvas_text" || json.Unmarshal([]byte(task.InputJSON), &input) != nil || input.Metadata.Action != dramaSafeRewrite || input.Metadata.SourceID != source.ID {
		preview.Error = "润色记录与当前作业不匹配，请检查原任务。"
		return preview, nil
	}
	if !task.Status.IsTerminal() {
		preview.Status = "pending"
		return preview, nil
	}
	if task.Status != model.TaskStatusSucceeded {
		preview.Error = firstNonEmpty(userFacingTaskError(task.Error), "润色未完成，请手动修改原稿。")
		return preview, nil
	}
	text, err := dramaTaskText(task)
	candidate := production.CleanWrittenPrompt(text)
	if err != nil || candidate == "" || candidate == production.CleanWrittenPrompt(task.Prompt) {
		preview.Error = "模型未返回有效修改，已保留原稿。"
		return preview, nil
	}
	before, after := dramaPromptReferenceLabels(task.Prompt), dramaPromptReferenceLabels(candidate)
	slices.Sort(before)
	slices.Sort(after)
	if !slices.Equal(before, after) {
		preview.Error = "润色稿中的参考图编号有变化，已保留原稿。"
		return preview, nil
	}
	preview.Status, preview.CandidatePrompt = "ready", prefix+candidate
	return preview, nil
}
