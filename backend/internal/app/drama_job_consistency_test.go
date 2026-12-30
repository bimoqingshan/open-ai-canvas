package app

import (
	"strings"
	"testing"

	"yingce/backend/internal/model"
	"yingce/backend/internal/production"
)

func TestDramaJobFailureAndSuccessRespectCurrentBinding(t *testing.T) {
	svc, fake := newDramaTestService(t)
	project := createTestDrama(t, svc, DramaReviewAuto).Project
	run := dramaRun{s: svc, project: &project, production: mustDramaProduction(t, svc, project.ID)}
	episode := model.DramaEpisode{ID: newID(), ProjectID: project.ID, Number: 1, Stage: model.DramaEpisodeDone, Revision: 1}
	task := model.Task{ID: newID(), UserID: project.UserID, ProjectID: project.ID, Type: "canvas_text", Status: model.TaskStatusSucceeded}
	job := model.DramaJob{ID: newID(), ProjectID: project.ID, EpisodeID: episode.ID, Kind: model.DramaJobScript, Status: model.DramaJobRunning, TaskID: task.ID, PayloadJSON: encodeDramaRevision(episode.Revision)}
	recordDramaAttempt(&job, task.ID, string(task.Status), "", 0)
	for _, row := range []any{&episode, &task, &job} {
		if err := fake.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := fake.db.Exec("CREATE TRIGGER reject_episode_error BEFORE UPDATE OF error ON drama_episodes BEGIN SELECT RAISE(ABORT, 'episode write interrupted'); END").Error; err != nil {
		t.Fatal(err)
	}
	if err := run.failJob(&job, "应用失败"); err == nil || !strings.Contains(err.Error(), "episode write interrupted") {
		t.Fatalf("episode write error lost: %v", err)
	}
	stored, err := svc.repo.DramaJob(project.ID, job.ID)
	if err != nil || job.Status != model.DramaJobRunning || stored.Status != model.DramaJobRunning || stored.Error != "" {
		t.Fatalf("job failure committed without episode error: %+v, %v", stored, err)
	}
	if err := fake.db.Exec("DROP TRIGGER reject_episode_error").Error; err != nil {
		t.Fatal(err)
	}

	// 同一份已结算的旧快照，既不能回写换绑后的作业，也不能覆盖用户刚取消的作业。
	for _, state := range []struct{ status, taskID string }{{model.DramaJobRunning, newID()}, {model.DramaJobCanceled, task.ID}} {
		if err := fake.db.Model(&model.DramaJob{}).Where("id = ?", job.ID).Updates(map[string]any{"status": state.status, "task_id": state.taskID}).Error; err != nil {
			t.Fatal(err)
		}
		if err := run.failJob(&job, "旧错"); err != nil {
			t.Fatal(err)
		}
		if err := run.applyCompletedJob(&job, &task); err != nil {
			t.Fatal(err)
		}
		stored, err := svc.repo.DramaJob(project.ID, job.ID)
		if err != nil || stored.Status != state.status || stored.TaskID != state.taskID || stored.Error != "" || job.Status != model.DramaJobRunning {
			t.Fatalf("stale result changed current binding: %+v, %v", stored, err)
		}
		current, err := svc.repo.DramaEpisode(project.ID, episode.ID)
		if err != nil || current.Error != "" {
			t.Fatalf("stale failure changed episode: %+v, %v", current, err)
		}
	}
}

func TestDramaStaleAndDamagedTextResultsReleaseSlots(t *testing.T) {
	svc, fake := newDramaTestService(t)
	project := createTestDrama(t, svc, DramaReviewAuto).Project
	run := dramaRun{s: svc, project: &project, production: mustDramaProduction(t, svc, project.ID)}
	episode := model.DramaEpisode{ID: newID(), ProjectID: project.ID, Number: 1, Stage: model.DramaEpisodeScript}
	if err := fake.db.Create(&episode).Error; err != nil {
		t.Fatal(err)
	}
	cases := []struct{ kind, episodeID, payload, status, reason string }{
		{model.DramaJobScript, episode.ID, `{"skillReading":`, model.DramaJobFailed, "读取作业写作技能失败"},
		{model.DramaJobBible, "", `{"ranges":17}`, model.DramaJobFailed, "读取作品圣经批次"},
		{model.DramaJobSegmentPrompt, episode.ID, `{"revision":1,"maxChars":50}`, model.DramaJobCanceled, ""},
		{model.DramaJobScript, newID(), encodeDramaRevision(1), model.DramaJobCanceled, ""},
	}
	var jobs []model.DramaJob
	for _, tc := range cases {
		task := model.Task{ID: newID(), UserID: project.UserID, ProjectID: project.ID, Type: "canvas_text", Status: model.TaskStatusSucceeded, ResultJSON: `{"text":"` + strings.Repeat("已删除目标的旧稿", 12) + `"}`}
		if err := fake.db.Create(&task).Error; err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, model.DramaJob{ID: newID(), ProjectID: project.ID, EpisodeID: tc.episodeID, ShotID: newID(), Kind: tc.kind, Status: model.DramaJobRunning, TaskID: task.ID, PayloadJSON: tc.payload})
	}
	if err := svc.repo.CreateDramaJobs(jobs); err != nil {
		t.Fatal(err)
	}
	if err := run.syncJobs(); err != nil {
		t.Fatal(err)
	}
	for i, job := range jobs {
		saved, err := svc.repo.DramaJob(project.ID, job.ID)
		if err != nil || saved.Status != cases[i].status || !strings.Contains(saved.Error, cases[i].reason) || saved.TaskID != job.TaskID || !dramaAttemptRecorded(saved, job.TaskID) {
			t.Errorf("%s slot not released with history: %+v, %v", job.Kind, saved, err)
		}
	}
	current, err := svc.repo.DramaEpisode(project.ID, episode.ID)
	if err != nil || current.Error != "" || len(run.active) != 0 || len(fake.requests) != 0 {
		t.Fatalf("unexpected episode change, active jobs or dispatch: %+v, %v, %v, %d", current, err, run.active, len(fake.requests))
	}
}

func TestDramaDirectStoryboardDBErrorKeepsEpisodeRetryable(t *testing.T) {
	svc, fake := newDramaTestService(t)
	settings := DramaSettings{Models: fakeDramaModels, MediaMode: DramaMediaManual, ReviewMode: DramaReviewAuto, EpisodeMode: DramaEpisodeModeChapter, ChaptersPerEpisode: 1}
	settings.Storyboard.SegmentMode, settings.Storyboard.SegmentSeconds = production.SegmentFixed, 5
	const board = "场景\t动作\t时长\t转场\n客运总站\t旅客停下\t2\tcut\n老车站\t两人对望\t2\tcut"
	summary, err := svc.CreateDrama("usr-drama", CreateDramaRequest{Name: "清晨班车", SourceFormat: production.SourceStoryboard, Settings: settings, Start: true, Chapters: []DramaChapterInput{{Title: "相遇", Text: board}}})
	if err != nil || len(summary.Episodes) != 1 {
		t.Fatalf("create storyboard drama: %v", err)
	}
	project, episode := summary.Project.ID, summary.Episodes[0].ID
	if err := svc.repo.UpdateDramaProduction(project, map[string]any{"stage": model.DramaStageProduce}); err != nil {
		t.Fatal(err)
	}
	if err := fake.db.Exec("CREATE TRIGGER reject_shots BEFORE INSERT ON drama_shots BEGIN SELECT RAISE(ABORT, 'shot write interrupted'); END").Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.tickDrama(mustDramaProduction(t, svc, project)); err == nil || !strings.Contains(err.Error(), "shot write interrupted") {
		t.Fatalf("import did not surface the failed write: %v", err)
	}
	held, err := svc.repo.DramaEpisode(project, episode)
	if err != nil || held.Error != "" || held.ShotCount != 0 || (held.Stage != model.DramaEpisodeQueued && held.Stage != model.DramaEpisodeScript) || len(fake.requests) != 0 {
		t.Fatalf("transient failure prevented retry or dispatched work: %+v, %v, %v", held, err, fake.byKind)
	}
	if err := fake.db.Exec("DROP TRIGGER reject_shots").Error; err != nil {
		t.Fatal(err)
	}
	runDramaTicks(t, svc, project, 1)
	retried, err := svc.repo.DramaEpisode(project, episode)
	// 两个新场景沿用正常的设定补全，不应额外派发分镜改编。
	if err != nil || retried.Error != "" || retried.Stage != model.DramaEpisodePrompts || retried.ShotCount != 2 || len(fake.requests) != 1 || fake.byKind["cast_extract"] != 1 {
		t.Fatalf("retry should import directly: %+v, %v, %v", retried, err, fake.byKind)
	}
}

func TestDramaDirectStoryboardInvalidTimingNeedsUserEdit(t *testing.T) {
	svc, fake := newDramaTestService(t)
	settings := DramaSettings{Models: fakeDramaModels, MediaMode: DramaMediaManual, ReviewMode: DramaReviewAuto, EpisodeMode: DramaEpisodeModeChapter, ChaptersPerEpisode: 1}
	const board = "场景\t动作\t时长\t转场\n老车站\t两人对望\t12\tcut"
	summary, err := svc.CreateDrama("usr-drama", CreateDramaRequest{Name: "超长单镜", SourceFormat: production.SourceStoryboard, Settings: settings, Start: true, Chapters: []DramaChapterInput{{Title: "相遇", Text: board}}})
	if err != nil || len(summary.Episodes) != 1 {
		t.Fatalf("create storyboard drama: %v", err)
	}
	project := summary.Project.ID
	if err := svc.repo.UpdateDramaProduction(project, map[string]any{"stage": model.DramaStageProduce}); err != nil {
		t.Fatal(err)
	}
	runDramaTicks(t, svc, project, 2)
	episode, err := svc.repo.DramaEpisode(project, summary.Episodes[0].ID)
	if err != nil || !strings.Contains(episode.Error, "分镜导入失败") || !strings.Contains(episode.Error, "第 1 镜") || len(fake.requests) != 0 {
		t.Fatalf("invalid timing should stay visible without dispatch: %+v, %v, %v", episode, err, fake.byKind)
	}
}
