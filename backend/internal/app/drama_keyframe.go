package app

import (
	"encoding/json"
	"errors"
	"fmt"

	"yingce/backend/internal/model"
	"yingce/backend/internal/production"
)

// submitSegmentKeyframe 为“关键帧先行（首帧图 → I2V）”模式提交单段起幅关键帧图片任务。
func (r *dramaRun) submitSegmentKeyframe(job *model.DramaJob, payload *dramaRevisionPayload, draft dramaSegmentDraft, casts map[string]model.DramaCast) (*model.Task, error) {
	if len(draft.shots) == 0 {
		return nil, errors.New("段内缺少镜头")
	}
	firstShot := draft.shots[0]
	var refs []any
	var refLines []string
	for _, ref := range draft.view.Request.References {
		if len(refs) >= 4 || ref.CastID == "" {
			continue
		}
		cast, ok := casts[ref.CastID]
		if !ok || cast.ImageStatus != model.DramaMediaReady || cast.ImageResourceID == "" {
			continue
		}
		resource, err := r.s.repo.ResourceForUser(r.project.UserID, cast.ImageResourceID)
		if err != nil {
			return nil, err
		}
		item, err := dramaImageReference(resource, fmt.Sprintf("参考图%d", len(refs)+1), "reference_image")
		if err != nil {
			return nil, err
		}
		refs = append(refs, item)
		refLines = append(refLines, fmt.Sprintf("参考图%d：%s", len(refs), cast.Name))
	}
	prompt := production.KeyframeImagePrompt(r.settings.StylePrompt, r.meta.VisualRules, r.settings.worldDirection(r.meta), firstShot.Scene, firstShot.ShotSize, firstShot.Action, firstShot.ImagePrompt, refLines)
	choice := r.settings.Models.imageFor("scene")
	request := r.s.dramaImageRequestFor(choice, r.settings.AspectRatio, r.settings.Assets.ResolutionFor("scene"))
	if request.Issue != "" {
		return nil, errors.New(request.Issue)
	}
	operation := "text_to_image"
	if len(refs) > 0 {
		operation = "image_to_image"
	}
	config := map[string]any{"count": "1"}
	request.apply(config)
	metadata := r.metadata(job)
	metadata["dramaKeyframe"] = true
	input := map[string]any{"config": config, "metadata": metadata}
	if len(refs) > 0 {
		input["referenceImages"] = refs
	}
	previousPayload := job.PayloadJSON
	payload.KeyframePending = true
	encoded, _ := json.Marshal(payload)
	job.PayloadJSON = string(encoded)
	task, err := r.createTaskWith(job, choice, "image", operation, prompt, input)
	if err != nil {
		payload.KeyframePending = false
		job.PayloadJSON = previousPayload
		return nil, err
	}
	return task, nil
}

func dramaKeyframePending(job *model.DramaJob) bool {
	if job.Kind != model.DramaJobSegmentVideo {
		return false
	}
	var payload dramaRevisionPayload
	return json.Unmarshal([]byte(job.PayloadJSON), &payload) == nil && payload.KeyframePending
}

func dramaRunningPool(job *model.DramaJob) string {
	if dramaKeyframePending(job) {
		return dramaPoolImage
	}
	return dramaDispatchPool(job.Kind)
}

// 图片和视频独立结算，沿用同一段的作业和版本。视频自动重试时复用已结算的图片。
func (r *dramaRun) finishSegmentKeyframe(job *model.DramaJob, task *model.Task, reason string) error {
	var payload dramaRevisionPayload
	if err := json.Unmarshal([]byte(job.PayloadJSON), &payload); err != nil {
		return r.failJob(job, err.Error())
	}
	if reason == "" {
		id, err := dramaTaskResource(task)
		if err == nil {
			_, err = r.outputResource(id, "image")
		}
		if err != nil {
			var issue *dramaResultIssue
			if !errors.As(err, &issue) {
				return &dramaSyncDeferred{err: err}
			}
			reason = issue.message
		} else {
			payload.KeyframeResourceID = id
		}
	}
	next := *job
	payload.KeyframePending = false
	if reason != "" {
		payload.KeyframeSkipped = true
		recordDramaAttempt(&next, "", "keyframe_fallback", "关键帧不可用，继续按原模式生成视频："+reason, 0)
	}
	encoded, _ := json.Marshal(payload)
	next.PayloadJSON = string(encoded)
	next.Status, next.TaskID, next.Error, next.NextRetryAt = model.DramaJobQueued, "", "", nil
	return r.requeueDramaJob(job, next, payload)
}
