package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
	"yingce/backend/internal/production"
	"yingce/backend/internal/repository"
)

const (
	dramaBibleBatchRunes = 12000
	dramaBibleMinRunes   = 1500
)

type dramaBibleRange struct {
	ChapterID string `json:"chapterId"`
	Start     int    `json:"start"`
	End       int    `json:"end"`
}

type dramaBibleBatch struct {
	Ranges     []dramaBibleRange `json:"ranges,omitempty"`
	Correction string            `json:"correction,omitempty"`
}

func readDramaBibleBatch(job *model.DramaJob) (dramaBibleBatch, error) {
	var batch dramaBibleBatch
	if job.PayloadJSON != "" {
		if err := json.Unmarshal([]byte(job.PayloadJSON), &batch); err != nil {
			return batch, fmt.Errorf("读取作品圣经批次：%w", err)
		}
	}
	return batch, nil
}

func (r *dramaRun) planBible() error {
	if r.active[dramaJobKey(model.DramaJobBible, "", "", "")] {
		return nil
	}
	var cursor dramaBibleRange
	last, err := r.s.repo.LatestDramaJob(r.project.ID, model.DramaJobBible, "")
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
	case err != nil:
		return err
	case last.Status == model.DramaJobFailed:
		r.production.Status = model.DramaStatusPaused
		r.production.PauseReason = "作品改编失败：" + truncateRunes(last.Error, 200)
		return nil
	case last.Status == model.DramaJobSucceeded:
		batch, err := readDramaBibleBatch(last)
		if err != nil {
			return err
		}
		if len(batch.Ranges) != 0 {
			cursor = batch.Ranges[len(batch.Ranges)-1]
		}
	case last.Status == model.DramaJobCanceled:
		batch, err := readDramaBibleBatch(last)
		if err != nil {
			return err
		}
		r.enqueue(model.DramaJobBible, "", "", "", dramaPriorityBible, last.Label, batch)
		return nil
	}
	batch, err := nextBibleBatch(r.s.repo, r.project.ID, cursor)
	if err != nil {
		return err
	}
	if len(batch.Ranges) == 0 {
		r.production.Stage = model.DramaStageProduce
		return nil
	}
	r.enqueue(model.DramaJobBible, "", "", "", dramaPriorityBible, "建立作品圣经：提取角色、场景与道具", batch)
	return nil
}

func nextBibleBatch(repo *repository.Repository, projectID string, cursor dramaBibleRange) (dramaBibleBatch, error) {
	chapters, err := repo.DramaChapterOutline(projectID)
	if err != nil {
		return dramaBibleBatch{}, err
	}
	startIndex, start := 0, 0
	if cursor.ChapterID != "" {
		startIndex = slices.IndexFunc(chapters, func(chapter model.ProjectUnit) bool { return chapter.ID == cursor.ChapterID })
		if startIndex < 0 {
			return dramaBibleBatch{}, errors.New("作品圣经进度指向的原文章节不再参与制作")
		}
		start = cursor.End
	}
	var batch dramaBibleBatch
	remaining := dramaBibleBatchRunes
	for i := startIndex; i < len(chapters); i++ {
		chapter := chapters[i]
		if chapter.Status == model.ProjectUnitStatusReserved || chapter.WordCount <= start {
			start = 0
			continue
		}
		if remaining == 0 || (len(batch.Ranges) > 0 && chapter.WordCount-start > remaining) {
			break
		}
		end := min(chapter.WordCount, start+remaining)
		batch.Ranges = append(batch.Ranges, dramaBibleRange{ChapterID: chapter.ID, Start: start, End: end})
		remaining -= end - start
		start = 0
		if end < chapter.WordCount {
			break
		}
	}
	return batch, nil
}

func (r *dramaRun) submitBible(job *model.DramaJob, reading *dramaSkillReading) (*model.Task, bool, error) {
	batch, err := readDramaBibleBatch(job)
	if err != nil {
		return nil, false, err
	}
	if len(batch.Ranges) == 0 {
		batch, err = nextBibleBatch(r.s.repo, r.project.ID, dramaBibleRange{})
		if err != nil {
			return nil, false, &dramaSyncDeferred{err: err}
		}
	}
	ids := make([]string, 0, len(batch.Ranges))
	for _, span := range batch.Ranges {
		ids = append(ids, span.ChapterID)
	}
	chapters, err := r.loadChapters(ids)
	if err != nil {
		return nil, false, &dramaSyncDeferred{err: err}
	}
	if len(chapters) != len(batch.Ranges) {
		return nil, false, errors.New("作品圣经批次中的原文章节不存在")
	}
	for i, span := range batch.Ranges {
		chapter := &chapters[i]
		source := []rune(chapter.Text)
		if chapter.ID != span.ChapterID || span.Start < 0 || span.End <= span.Start || span.End > len(source) {
			return nil, false, errors.New("作品圣经批次的原文范围已变化，请检查章节")
		}
		chapter.Text = string(source[span.Start:span.End])
	}
	method, err := r.writingMethod(r.settings.Models.textFor(DramaStepBible), r.settings.BibleSkill, DramaStepBible, "资产提取", nil, reading)
	if err != nil {
		return nil, false, err
	}
	encoded, err := json.Marshal(batch)
	if err != nil {
		return nil, false, err
	}
	job.PayloadJSON = string(encoded)
	if len(chapters) > 0 {
		method.focus = fmt.Sprintf("从《%s》到《%s》共 %d 章提取角色、造型、道具与场景。作品画风《%s》。", chapters[0].Title, chapters[len(chapters)-1].Title, len(chapters), r.settings.StyleName)
		job.Label = fmt.Sprintf("建立作品圣经：第 %d 至 %d 章", chapters[0].Index, chapters[len(chapters)-1].Index)
	}
	prompt := production.BibleBatchPrompt(r.project.Name, r.settings.Settings, chapters, method.promptSkill())
	if notes := strings.TrimSpace(r.settings.WorldNotes); notes != "" {
		prompt = "【作者指定的作品世界锚卡】\n" + notes + "\n本卡优先于画风和推测。\n\n" + prompt
	}
	if batch.Correction != "" {
		prompt += "【本次修正】" + batch.Correction + "。仅输出完整 JSON，压缩各项描述，保留原文支持的关键信息。"
	}
	task, err := r.createWritingTask(job, method, prompt, production.BibleSystemPrompt())
	return task, false, err
}

func parseDramaBibleResult(task *model.Task, batch dramaBibleBatch) (production.Bible, string, error) {
	text, err := dramaTaskText(task)
	if err != nil {
		return production.Bible{}, "", err
	}
	if len(batch.Ranges) == 0 {
		bible, err := production.ParseBible(text)
		return bible, text, err
	}
	bible, err := production.ParseBibleBatch(text)
	return bible, text, err
}

func (r *dramaRun) applyBibleJob(job *model.DramaJob, task *model.Task) error {
	batch, err := readDramaBibleBatch(job)
	if err != nil {
		return r.failJob(job, err.Error())
	}
	bible, text, err := parseDramaBibleResult(task, batch)
	if err != nil {
		reason := "上游模型未返回有效的作品圣经：" + err.Error()
		truncated := production.JSONObjectTruncated(text)
		if !isDramaRecoveryTask(task) && r.production.Status == model.DramaStatusRunning && (job.Attempt == 0 || truncated && batch.sourceRunes() > dramaBibleMinRunes) {
			if err := requeueDramaBible(r.s.repo, job, batch, text, reason, true); err != nil {
				return &dramaSyncDeferred{err: err}
			}
			return nil
		}
		if truncated {
			reason = "上游模型的作品圣经正文被截断，请重试本批"
		}
		if err := r.failJob(job, reason); err != nil {
			return &dramaSyncDeferred{err: err}
		}
		return nil
	}
	nextJob := *job
	now := time.Now()
	nextJob.Status, nextJob.FinishedAt, nextJob.Error = model.DramaJobSucceeded, &now, ""
	nextProduction := *r.production
	nextMeta := mergeDramaBibleMeta(r.meta, bible)
	encoded, err := json.Marshal(nextMeta)
	if err != nil {
		return err
	}
	nextProduction.BibleJSON = string(encoded)
	err = r.s.repo.Transaction(func(repo *repository.Repository) error {
		if _, err := repo.DramaProductionStatusForUpdate(job.ProjectID); err != nil {
			return err
		}
		if err := repo.BindDramaJobTask(&nextJob, job.Status, job.TaskID); err != nil {
			return err
		}
		if err := r.mergeBibleCasts(repo, bible); err != nil {
			return err
		}
		if len(batch.Ranges) == 0 {
			nextProduction.Stage = model.DramaStageProduce
		} else {
			upcoming, err := nextBibleBatch(repo, job.ProjectID, batch.Ranges[len(batch.Ranges)-1])
			if err != nil {
				return err
			}
			if len(upcoming.Ranges) == 0 {
				nextProduction.Stage = model.DramaStageProduce
			}
		}
		return repo.SaveDramaProductionProgress(&nextProduction, r.production.Status, false)
	})
	if err != nil {
		return &dramaSyncDeferred{err: err}
	}
	*job, *r.production, r.meta = nextJob, nextProduction, nextMeta
	return nil
}

func mergeDramaBibleMeta(meta dramaBibleMeta, bible production.Bible) dramaBibleMeta {
	meta.Logline = firstNonEmpty(meta.Logline, bible.Logline)
	meta.Tone = firstNonEmpty(meta.Tone, bible.Tone)
	meta.VisualRules = firstNonEmpty(meta.VisualRules, bible.VisualRules)
	meta.EraAnchor = firstNonEmpty(meta.EraAnchor, bible.EraAnchor)
	meta.ForbiddenElements = mergeBibleNames(meta.ForbiddenElements, bible.ForbiddenElements)
	meta.AllowedExceptions = mergeBibleNames(meta.AllowedExceptions, bible.AllowedExceptions)
	return meta
}

func mergeBibleNames(existing, added []string) []string {
	values := slices.Clone(existing)
	for _, value := range added {
		if value = strings.TrimSpace(value); value != "" && !slices.Contains(values, value) {
			values = append(values, value)
		}
	}
	return values
}

func (batch dramaBibleBatch) sourceRunes() int {
	var count int
	for _, span := range batch.Ranges {
		count += span.End - span.Start
	}
	return count
}

func requeueDramaBible(repo *repository.Repository, job *model.DramaJob, batch dramaBibleBatch, text, reason string, automatic bool) error {
	next := *job
	if reason != "" {
		batch.Correction = truncateRunes(reason, 240)
	}
	if count := batch.sourceRunes(); count > dramaBibleMinRunes && production.JSONObjectTruncated(text) {
		budget := max(dramaBibleMinRunes, count/2)
		var ranges []dramaBibleRange
		for _, span := range batch.Ranges {
			span.End = min(span.End, span.Start+budget)
			ranges = append(ranges, span)
			budget -= span.End - span.Start
			if budget == 0 {
				break
			}
		}
		batch.Ranges = ranges
	}
	encoded, err := json.Marshal(batch)
	if err != nil {
		return err
	}
	next.PayloadJSON = string(encoded)
	next.Status, next.TaskID, next.Error = model.DramaJobQueued, "", ""
	next.StartedAt, next.FinishedAt = nil, nil
	next.Attempt++
	if job.TaskID != "" && !dramaAttemptRecorded(job, job.TaskID) {
		recordDramaAttempt(&next, job.TaskID, "failed", job.Error, job.CostMicrocredits)
	}
	if automatic {
		recordDramaAttempt(&next, "", dramaAttemptAutoRewrite, reason, 0)
	}
	if err := repo.BindDramaJobTask(&next, job.Status, job.TaskID); err != nil {
		return err
	}
	*job = next
	return nil
}

func retryDramaBible(repo *repository.Repository, row *model.DramaProduction) error {
	if row.Stage != model.DramaStageBible {
		return nil
	}
	job, err := repo.LatestDramaJob(row.ProjectID, model.DramaJobBible, "")
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil || job.Status != model.DramaJobFailed {
		return err
	}
	batch, err := readDramaBibleBatch(job)
	if err != nil {
		return err
	}
	if job.TaskID == "" {
		return requeueDramaBible(repo, job, batch, "", "", false)
	}
	task, err := repo.Task(job.TaskID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return requeueDramaBible(repo, job, batch, "", "", false)
	}
	if err != nil {
		return err
	}
	if task.Status != model.TaskStatusSucceeded {
		return requeueDramaBible(repo, job, batch, "", "", false)
	}
	_, text, parseErr := parseDramaBibleResult(task, batch)
	if parseErr == nil {
		return nil // RetryDramaResultJobs 重新应用已保存且可解析的结果。
	}
	return requeueDramaBible(repo, job, batch, text, "上一份作品圣经未通过解析", false)
}
