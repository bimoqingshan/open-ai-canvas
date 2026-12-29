package app

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
	"yingce/backend/internal/model"
)

func TestDramaJobRetryOnlyForTransientFailures(t *testing.T) {
	for _, tc := range []struct {
		err   error
		retry bool
	}{
		{&pgconn.PgError{Code: "40001"}, true},
		{&pgconn.PgError{Code: "40P01"}, true},
		{&pgconn.PgError{Code: "55P03"}, true},
		{&pgconn.PgError{Code: "23505"}, false},
		{errors.New("database is locked"), true},
		{errors.New("database table is locked: drama_jobs"), true},
		{&AppError{Retryable: true, Message: "限流"}, true},
		{BadAuthRequest("模型未配置"), false},
		{NewModelError(ErrCodeInvalidModelSelection, "不可用"), false},
		{errors.New("成片渲染没有返回视频"), false},
	} {
		if got := retryableDramaJobError(tc.err); got != tc.retry {
			t.Errorf("retry %q = %t, want %t", tc.err, got, tc.retry)
		}
	}
}

func TestDramaDispatchTransientSubmitErrorKeepsJobQueued(t *testing.T) {
	svc, fake := newDramaTestService(t)
	project := createTestDrama(t, svc, DramaReviewEvery).Project.ID
	var episode model.DramaEpisode
	for range 20 {
		runDramaTicks(t, svc, project, 1)
		if err := fake.db.Where("project_id = ? AND stage = ?", project, model.DramaEpisodeReview).First(&episode).Error; err == nil {
			break
		}
	}
	if episode.ID == "" {
		t.Fatal("episode did not reach prompt review")
	}
	var segment model.DramaSegment
	if err := fake.db.Where("episode_id = ?", episode.ID).First(&segment).Error; err != nil {
		t.Fatalf("load segment: %v", err)
	}
	if err := fake.db.Model(&model.DramaSegment{}).Where("id = ?", segment.ID).Update("prompt_status", "").Error; err != nil {
		t.Fatal(err)
	}
	job := model.DramaJob{ID: newID(), ProjectID: project, EpisodeID: episode.ID, ShotID: segment.ID, Kind: model.DramaJobSegmentPrompt, Status: model.DramaJobQueued, Priority: segmentPriority(dramaRankPrompt, episode.Number, segment.SegmentIndex), Label: "transient submit"}
	if err := fake.db.Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	injected := false
	if err := fake.db.Callback().Query().After("gorm:query").Register("retry_drama_segment_read", func(query *gorm.DB) {
		if !injected || query.Error != nil {
			return
		}
		if query.Statement.Table == "drama_segments" && strings.HasSuffix(strings.TrimSpace(query.Statement.SQL.String()), "LIMIT 1") {
			query.AddError(errors.New("database is busy"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fake.db.Callback().Query().Remove("retry_drama_segment_read") })

	production, err := svc.repo.DramaProduction(project)
	if err != nil {
		t.Fatal(err)
	}
	injected = true
	tickErr := svc.tickDrama(production)
	injected = false
	if tickErr == nil {
		t.Fatal("transient submit error must be returned so the next tick retries")
	}
	stored, err := svc.repo.DramaJob(project, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != model.DramaJobQueued || stored.TaskID != "" {
		t.Fatalf("transient submit error must keep the job queued: %+v", stored)
	}
	if strings.Contains(stored.AttemptsJSON, "rejected") {
		t.Fatalf("transient submit error must not record a rejected attempt: %s", stored.AttemptsJSON)
	}
	after, err := svc.repo.DramaSegment(project, segment.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.PromptStatus == model.DramaMediaFailed || after.PromptError != "" {
		t.Fatalf("transient submit error must not fail the segment: %+v", after)
	}
	fresh, err := svc.repo.DramaProduction(project)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Status != model.DramaStatusRunning {
		t.Fatalf("transient submit error must not pause the production: %+v", fresh)
	}
	runDramaTicks(t, svc, project, 1)
	retried, err := svc.repo.DramaJob(project, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if retried.Status != model.DramaJobRunning || retried.TaskID == "" {
		t.Fatalf("next tick must dispatch the original queued job: %+v", retried)
	}
}

// TestDramaApplyResultDBErrorRetriesNextTick 证明结果回写的数据库瞬时错误不会判作业失败，下一轮可重放成功。
func TestDramaApplyResultDBErrorRetriesNextTick(t *testing.T) {
	svc, fake := newDramaTestService(t)
	project := createTestDrama(t, svc, DramaReviewAuto).Project.ID
	var castJob model.DramaJob
	for range 20 {
		runDramaTicks(t, svc, project, 1)
		var jobs []model.DramaJob
		if err := fake.db.Where("project_id = ? AND kind = ? AND status = ?", project, model.DramaJobCastImage, model.DramaJobRunning).Find(&jobs).Error; err != nil {
			t.Fatal(err)
		}
		if len(jobs) > 0 {
			castJob = jobs[0]
			break
		}
	}
	if castJob.ID == "" {
		t.Fatal("no cast image job awaiting result apply")
	}
	inject := true
	if err := fake.db.Callback().Update().Before("gorm:update").Register("retry_drama_cast_image_update", func(tx *gorm.DB) {
		// 只让结果回写（带 image_resource_id 的 SET）失败；每轮 tick 的历史状态归一 UPDATE 不受影响。
		if fields, ok := tx.Statement.Dest.(map[string]any); ok {
			if _, apply := fields["image_resource_id"]; inject && apply && tx.Statement.Table == "drama_casts" {
				tx.AddError(errors.New("database is busy"))
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fake.db.Callback().Update().Remove("retry_drama_cast_image_update") })

	runDramaTicks(t, svc, project, 1)
	held, err := svc.repo.DramaJob(project, castJob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if held.Status != model.DramaJobRunning {
		t.Fatalf("DB error applying result must keep the job running: %+v", held)
	}
	cast, err := svc.repo.DramaCast(project, castJob.CastID)
	if err != nil {
		t.Fatal(err)
	}
	if cast.ImageStatus == model.DramaMediaReady {
		t.Fatalf("failed update must not mark the cast ready: %+v", cast)
	}

	inject = false
	runDramaTicks(t, svc, project, 1)
	done, err := svc.repo.DramaJob(project, castJob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.Status != model.DramaJobSucceeded || done.TaskID != castJob.TaskID || done.AttemptsJSON != held.AttemptsJSON {
		t.Fatalf("retry tick must apply the result: %+v", done)
	}
	cast, err = svc.repo.DramaCast(project, castJob.CastID)
	if err != nil {
		t.Fatal(err)
	}
	if cast.ImageStatus != model.DramaMediaReady || cast.ImageResourceID == "" {
		t.Fatalf("retry tick must mark the cast ready: %+v", cast)
	}
	var takes int64
	if err := fake.db.Model(&model.DramaTake{}).Where("task_id = ?", castJob.TaskID).Count(&takes).Error; err != nil {
		t.Fatal(err)
	}
	if takes != 1 {
		t.Fatalf("retry must retain a single take from the paid task, got %d", takes)
	}
}
