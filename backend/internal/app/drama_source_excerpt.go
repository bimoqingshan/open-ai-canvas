package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"

	"yingce/backend/internal/model"
	"yingce/backend/internal/production"
	"yingce/backend/internal/repository"
)

func applyEpisodeSourceWindows(episode *model.DramaEpisode, chapters []model.ProjectUnit) (map[string]production.SourceWindow, error) {
	if strings.TrimSpace(episode.SourceWindowsJSON) == "" {
		return nil, nil
	}
	var windows map[string]production.SourceWindow
	if err := json.Unmarshal([]byte(episode.SourceWindowsJSON), &windows); err != nil {
		return nil, fmt.Errorf("分集取材记录无法读取：%w", err)
	}
	matched := 0
	for index, chapter := range chapters {
		window, ok := windows[chapter.ID]
		if !ok {
			continue
		}
		start, end, err := window.Bounds(chapter.SourceText)
		if err != nil {
			return nil, fmt.Errorf("《%s》的分集取材无效：%w", chapter.Title, err)
		}
		chapters[index].SourceText = chapter.SourceText[start:end]
		matched++
	}
	if matched != len(windows) {
		return nil, fmt.Errorf("分集取材引用的原文章节已不存在或不属于本集")
	}
	return windows, nil
}

func (r *dramaRun) loadEpisodeSources(episode *model.DramaEpisode) ([]production.Chapter, error) {
	units, err := r.s.repo.DramaChaptersByIDs(r.project.ID, decodeStringList(episode.ChapterIDsJSON))
	if err != nil {
		return nil, err
	}
	windows, err := applyEpisodeSourceWindows(episode, units)
	if err != nil {
		return nil, err
	}
	chapters := dramaSourceChapters(units)
	for index := range chapters {
		chapters[index].RevisitReason = strings.TrimSpace(windows[chapters[index].ID].RevisitReason)
	}
	return chapters, nil
}

func retryInvalidDramaPlan(repo *repository.Repository, row *model.DramaProduction) error {
	if row.PlanDone {
		return nil
	}
	job, err := repo.LatestDramaJob(row.ProjectID, model.DramaJobPlan, "")
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil || job.Status != model.DramaJobFailed {
		return err
	}
	var payload dramaPlanPayload
	if err := json.Unmarshal([]byte(job.PayloadJSON), &payload); err != nil {
		return err
	}
	if payload.InvalidOutput == "" || payload.Start != row.PlanCursor {
		return nil
	}
	return requeueDramaPlan(repo, job, payload, false)
}

func (r *dramaRun) rejectDramaPlanOutput(job *model.DramaJob, payload dramaPlanPayload, task *model.Task, text string, cause error) error {
	payload.InvalidOutput = truncateRunes(cause.Error(), 400)
	if production.JSONObjectTruncated(text) {
		payload.InvalidOutput = "上游模型的分集 JSON 被截断"
		if !isDramaRecoveryTask(task) && r.production.Status == model.DramaStatusRunning && payload.End-payload.Start > 1 {
			payload.End = payload.Start + (payload.End-payload.Start)/2
			if err := requeueDramaPlan(r.s.repo, job, payload, true); err != nil {
				return &dramaSyncDeferred{err: err}
			}
			return nil
		}
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	job.PayloadJSON = string(encoded)
	return &dramaResultIssue{message: "分集规划未通过，请核对原文后重试分集：" + payload.InvalidOutput}
}

func requeueDramaPlan(repo *repository.Repository, job *model.DramaJob, payload dramaPlanPayload, automatic bool) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	next := *job
	next.PayloadJSON = string(encoded)
	next.Status, next.TaskID, next.Error = model.DramaJobQueued, "", ""
	next.StartedAt, next.FinishedAt = nil, nil
	next.Attempt++
	if automatic {
		recordDramaAttempt(&next, "", dramaAttemptAutoRewrite, payload.InvalidOutput, 0)
	}
	if err := repo.BindDramaJobTask(&next, job.Status, job.TaskID); err != nil {
		return err
	}
	*job = next
	return nil
}
