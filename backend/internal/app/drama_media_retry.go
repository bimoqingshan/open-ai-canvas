package app

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

var dramaMediaBackoff = [...]time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second}

// 优先重放已生成的媒体或恢复原单保存。只有没产生结果的失败才交给后续的重新生成。
func (s *Service) retryDramaMediaResults(tx *repository.Repository, project *model.Project, targets repository.DramaRetryTargets, includePrompts bool) (map[string]bool, int, error) {
	jobs, err := tx.LatestFailedDramaMediaJobs(project.ID, targets)
	if err != nil {
		return nil, 0, err
	}
	taskIDs := make([]string, len(jobs))
	for i := range jobs {
		taskIDs[i] = jobs[i].TaskID
	}
	tasks, err := tx.TasksByIDs(taskIDs)
	if err != nil {
		return nil, 0, err
	}
	segments := make(map[string]bool)
	var casts int
	for i := range jobs {
		job := &jobs[i]
		task := tasks[job.TaskID]
		if task == nil || task.UserID != project.UserID || !dramaMediaTaskMatchesJob(task, job) {
			return nil, 0, BadAuthRequest("原媒体任务与当前作业不匹配，请核对任务记录")
		}
		if task.Status == model.TaskStatusCancelled {
			continue
		}
		var save bool
		if task.Status == model.TaskStatusFailed {
			resourceID, resourceErr := dramaTaskResource(task)
			if resourceErr != nil {
				return nil, 0, resourceErr
			}
			save = resourceID == "" && task.MediaRecoveryJSON != ""
			if resourceID == "" && !save {
				continue
			}
		}
		if err := resumeDramaMediaJob(tx, job, includePrompts); err != nil {
			return nil, 0, err
		}
		if save {
			if s.IsDraining() || project.Status == model.ProjectStatusArchived {
				return nil, 0, BadAuthRequest("当前无法恢复作品保存，请检查项目和服务状态")
			}
			if err := s.requeueManualTaskMedia(tx, task); err != nil {
				return nil, 0, err
			}
		}
		if job.Kind == model.DramaJobCastImage {
			casts++
		} else {
			segments[job.ShotID] = true
		}
	}
	return segments, casts, nil
}

func dramaMediaTaskMatchesJob(task *model.Task, job *model.DramaJob) bool {
	matches := job.Kind == model.DramaJobCastImage && task.Type == "canvas_image" ||
		job.Kind == model.DramaJobSegmentVideo && task.Type == "canvas_video"
	if dramaKeyframePending(job) {
		matches = task.Type == "canvas_image"
	}
	return matches && dramaTaskMatchesJob(task, job)
}

func resumeDramaMediaJob(tx *repository.Repository, job *model.DramaJob, includePrompts bool) error {
	var payload dramaRevisionPayload
	if err := json.Unmarshal([]byte(job.PayloadJSON), &payload); err != nil {
		return err
	}
	payload.ReplayOnly = true
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var updated bool
	if job.Kind == model.DramaJobCastImage {
		updated, err = tx.UpdateDramaCastImage(job.ProjectID, job.CastID, payload.Revision, []string{model.DramaMediaFailed}, map[string]any{"image_status": model.DramaMediaRunning})
	} else {
		updated, err = tx.ResumeFailedDramaVideo(job.ProjectID, job.ShotID, payload.Revision, includePrompts)
	}
	if err != nil {
		return err
	}
	if !updated {
		return repository.ErrDramaJobChanged
	}
	job.PayloadJSON = string(encoded)
	job.Status, job.Error, job.FinishedAt = model.DramaJobRunning, "", nil
	return tx.BindDramaJobTask(job, model.DramaJobFailed, job.TaskID)
}

// 回执不明或产物已生成时沿用原单核对和保存，只有已知失败的生成才开下一次尝试。
func (r *dramaRun) scheduleDramaRetry(job *model.DramaJob, task *model.Task) (bool, error) {
	textJob := dramaDispatchPool(job.Kind) == dramaPoolText && r.settings.AutoFallbackModel && task.Type == "canvas_text" && dramaTaskMatchesJob(task, job)
	if (!textJob && job.Kind != model.DramaJobCastImage && job.Kind != model.DramaJobSegmentVideo) || task.Status != model.TaskStatusFailed || task.MediaRecoveryJSON != "" {
		return false, nil
	}
	var payload dramaRevisionPayload
	if err := json.Unmarshal([]byte(job.PayloadJSON), &payload); err != nil {
		return true, r.failJob(job, "读取作业版本失败："+err.Error())
	}
	if payload.ReplayOnly {
		return false, nil
	}
	limit := job.RetryLimit
	if limit == 0 {
		limit = r.settings.MediaRetries
	}
	if job.AutoRetry >= limit {
		return false, nil
	}
	call, err := r.s.repo.LatestAPICallForTask(task.ID)
	if err != nil {
		return false, &dramaSyncDeferred{err: err}
	}
	if !retryableDramaMediaFailure(task, call) || (textJob && !dramaModelTransient(call)) {
		return false, nil
	}
	if task.BillingOrderID != "" {
		order, err := r.s.repo.BillingOrder(task.BillingOrderID)
		if err != nil {
			return false, &dramaSyncDeferred{err: err}
		}
		if order.Status == model.BillingStatusReserved || order.Status == model.BillingStatusRunning {
			return false, &dramaSyncDeferred{err: errors.New("等待本次生成费用结算")}
		}
		if order.Status != model.BillingStatusRefunded {
			return false, nil
		}
	}
	next := *job
	due := time.Now().Add(dramaMediaBackoff[min(job.AutoRetry, len(dramaMediaBackoff)-1)])
	next.AutoRetry, next.RetryLimit, next.NextRetryAt = job.AutoRetry+1, limit, &due
	next.Status, next.TaskID, next.Error = model.DramaJobQueued, "", task.Error
	if !textJob {
		next.Attempt++
	}
	return true, r.requeueDramaJob(job, next, payload)
}

func (r *dramaRun) requeueDramaJob(job *model.DramaJob, next model.DramaJob, payload dramaRevisionPayload) error {
	err := r.s.repo.Transaction(func(tx *repository.Repository) error {
		updated := true
		var err error
		if job.Kind == model.DramaJobSegmentVideo {
			updated, err = tx.UpdateDramaSegmentRevision(job.ShotID, payload.Revision, map[string]any{"video_status": model.DramaMediaQueued})
		} else if job.Kind == model.DramaJobCastImage {
			updated, err = tx.UpdateDramaCastRevision(job.CastID, payload.Revision, map[string]any{"image_status": model.DramaMediaQueued})
		} else if job.Kind == model.DramaJobSegmentPrompt {
			status := ""
			if payload.Rewrite != nil {
				status = model.DramaMediaQueued
			}
			updated, err = tx.UpdateDramaSegmentRevision(job.ShotID, payload.Revision, map[string]any{"prompt_status": status})
		}
		if err != nil {
			return err
		}
		if !updated {
			next.Status, next.NextRetryAt = model.DramaJobCanceled, nil
		}
		return tx.BindDramaJobTask(&next, model.DramaJobRunning, job.TaskID)
	})
	if errors.Is(err, repository.ErrDramaJobChanged) {
		return nil
	}
	if err != nil {
		return &dramaSyncDeferred{err: err}
	}
	*job = next
	return nil
}

func retryableDramaMediaFailure(task *model.Task, call model.ApiCallLog) bool {
	diagnostic := taskExecutionDiagnostic(task)
	if diagnostic != nil && (diagnostic.Phase != "execution" || diagnostic.Code == string(agentModelFailureSubmission) || diagnostic.RetryClass == "recover_result") {
		return false
	}
	if call.Status != model.ApiCallStatusFailed {
		return false
	}
	if call.ProviderStatus == "cancelled" || call.ErrorCode == "task_cancelled" {
		return false
	}
	if call.ProviderStatus == "failed" || call.ErrorCode == "task_failed" {
		return true
	}
	if task.ProviderRequestID != "" {
		return false
	}
	// 连接断开不等于提交失败。有明确 HTTP 回执，或执行器确认从未提交，才允许重新生成。
	if call.StatusCode == 0 && (diagnostic == nil || diagnostic.SubmissionOutcome != "not_submitted") {
		return false
	}
	// HTTP 拒绝和供应商明确的内容拦截都有终态回执。其他 4xx 需要修正配置或输入。
	switch strings.ToLower(call.ErrorCode) {
	case "content_policy", "content_policy_violation", "sensitive_words_detected", "safety", "content_filter":
		return true
	}
	reason := agentModelUpstreamReason(call.StatusCode, call.ErrorCode)
	return reason == agentModelFailureTransient || reason == agentModelFailureTimeout || call.StatusCode == 0 && call.ErrorCode == string(ReasonUpstreamDNSFailed)
}
