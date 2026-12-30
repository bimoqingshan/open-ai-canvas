package app

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
)

func TestDramaSettingsParseFailureUsesManualDefaults(t *testing.T) {
	for _, raw := range []string{"", "{corrupt", "null", `{"mediaMode":"auto","concurrency":"bad"}`, `{"mediaMode":"bad"}`} {
		if _, err := parseDramaSettingsStrict(raw); err == nil {
			t.Fatalf("accepted broken settings: %q", raw)
		}
		if settings := parseDramaSettings(raw); settings.MediaMode != DramaMediaManual || settings.ReviewMode != DramaReviewEvery {
			t.Fatalf("unsafe defaults for %q: %+v", raw, settings)
		}
	}
	for _, raw := range []string{"{}", encodeDramaSettings(DramaSettings{MediaMode: DramaMediaManual, ReviewMode: DramaReviewAuto})} {
		got, err := parseDramaSettingsStrict(raw)
		if err != nil || !reflect.DeepEqual(got, parseDramaSettings(raw)) {
			t.Fatalf("inconsistent settings for %q: %+v %v", raw, got, err)
		}
	}
	if parseDramaSettings("{}").MediaMode != DramaMediaAuto {
		t.Fatal("legacy projects without a media mode must keep their existing behavior")
	}
}

func TestDramaCorruptSettingsBlockDispatchUntilRepaired(t *testing.T) {
	svc, fake := newDramaTestService(t)
	project := createTestDramaWithMedia(t, svc, DramaReviewEvery, DramaMediaManual).Project.ID
	runDramaTicks(t, svc, project, 20)
	summary, err := svc.DramaSummary("usr-drama", project)
	if err != nil || len(summary.Episodes) == 0 {
		t.Fatalf("load episodes: %v", err)
	}
	episode := summary.Episodes[0].ID
	if _, err := svc.ApproveDramaEpisode("usr-drama", project, episode, ApproveDramaEpisodeRequest{}); err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.UpdateDramaProduction(project, map[string]any{"settings_json": "{corrupt"}); err != nil {
		t.Fatal(err)
	}
	runDramaTicks(t, svc, project, 2)
	blocked, err := svc.DramaSummary("usr-drama", project)
	if err != nil || blocked.Production.Status != model.DramaStatusPaused || blocked.Production.PauseReason != dramaSettingsPauseReason ||
		blocked.Production.NextAction.Action != DramaNextActionBlocked || blocked.Production.Settings.MediaMode != DramaMediaManual ||
		len(blocked.Inbox) == 0 || blocked.Inbox[0].Detail != dramaSettingsPauseReason {
		t.Fatalf("missing settings warning: %+v %+v %v", blocked.Production, blocked.Inbox, err)
	}
	if _, err := svc.SetDramaRunning("usr-drama", project, true); err == nil || !strings.Contains(err.Error(), "设置已损坏") {
		t.Fatalf("resume should explain the broken settings: %v", err)
	}
	release := ReleaseDramaMediaRequest{Target: "episodes", EpisodeIDs: []string{episode}}
	if _, err := svc.ReleaseDramaMedia("usr-drama", project, release); err == nil {
		t.Fatal("broken settings allowed manual release")
	}
	if _, err := svc.RescriptDramaEpisode("usr-drama", project, episode); err == nil {
		t.Fatal("broken settings allowed a destructive rescript")
	}
	held, err := svc.repo.DramaEpisode(project, episode)
	if err != nil || held.MediaReleased || !held.Approved || held.ShotCount == 0 {
		t.Fatalf("episode approval or release changed: %+v %v", held, err)
	}
	var mediaJobs int64
	if err := fake.db.Model(&model.DramaJob{}).Where("project_id = ? AND kind IN ?", project, []string{model.DramaJobCastImage, model.DramaJobSegmentVideo}).Count(&mediaJobs).Error; err != nil {
		t.Fatal(err)
	}
	if mediaJobs != 0 || fake.byKind["image"]+fake.byKind["video"] != 0 {
		t.Fatalf("unexpected media after prompt approval: %d jobs, %v", mediaJobs, fake.byKind)
	}
	repaired, err := svc.UpdateDramaSettings("usr-drama", project, UpdateDramaSettingsRequest{Settings: &summary.Production.Settings, ExpectedRevision: &blocked.Production.Revision})
	if err != nil || repaired.Production.Status != model.DramaStatusPaused || repaired.Production.PauseReason != "" {
		t.Fatalf("repair must clear warning without resuming: %+v %v", repaired.Production, err)
	}
	if _, err := svc.ReleaseDramaMedia("usr-drama", project, release); err != nil {
		t.Fatal(err)
	}
	runDramaTicks(t, svc, project, 16)
	if fake.byKind["video"] != 2 {
		t.Fatalf("only the released episode should run: %v", fake.byKind)
	}
}

func TestDramaCorruptSettingsAllowSubmittedVideoSyncOnly(t *testing.T) {
	svc, fake := newDramaTestService(t)
	project := createTestDrama(t, svc, DramaReviewAuto).Project.ID
	for i := 0; i < 20 && fake.byKind["video"] == 0; i++ {
		runDramaTicks(t, svc, project, 1)
	}
	var submitted model.DramaJob
	if err := fake.db.Where("project_id = ? AND kind = ? AND status = ?", project, model.DramaJobSegmentVideo, model.DramaJobRunning).First(&submitted).Error; err != nil {
		t.Fatal(err)
	}
	queued := model.DramaJob{ID: newID(), ProjectID: project, Kind: model.DramaJobBible, Status: model.DramaJobQueued, RunWhilePaused: true}
	if err := fake.db.Create(&queued).Error; err != nil {
		t.Fatal(err)
	}
	count := len(fake.requests)
	if err := svc.repo.UpdateDramaProduction(project, map[string]any{"settings_json": "null"}); err != nil {
		t.Fatal(err)
	}
	runDramaTicks(t, svc, project, 2)
	video, err := svc.repo.DramaSegment(project, submitted.ShotID)
	if err != nil || video.VideoStatus != model.DramaMediaReady || video.VideoResourceID == "" {
		t.Fatalf("paid result not synchronized: %+v %v", video, err)
	}
	done, err := svc.repo.DramaJob(project, submitted.ID)
	if err != nil || done.TaskID != submitted.TaskID || done.Status != model.DramaJobSucceeded || !dramaAttemptRecorded(done, submitted.TaskID) {
		t.Fatalf("original task not settled: %+v %v", done, err)
	}
	jobs, err := svc.DramaJobs("usr-drama", project, 40)
	if err != nil || len(fake.requests) != count || !slices.ContainsFunc(jobs, func(job DramaJobView) bool {
		return job.ID == queued.ID && job.Status == model.DramaJobQueued && job.Wait == dramaSettingsPauseReason
	}) {
		t.Fatalf("scoped job not held with a warning: %v, %v", fake.byKind, err)
	}
	// 模拟已付费结果在后处理时失败。恢复只重放该任务，不需要解锁整个制作。
	if err := fake.db.Model(&model.DramaJob{}).Where("id = ?", done.ID).Update("status", model.DramaJobFailed).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.UpdateDramaSegmentFields(video.ID, map[string]any{"video_status": model.DramaMediaFailed, "tail_frame_resource_id": ""}); err != nil {
		t.Fatal(err)
	}
	if result, err := svc.RetryFailedDrama("usr-drama", project, "videos"); err != nil || result["segments"] != 1 {
		t.Fatalf("original paid video could not be reopened: %+v %v", result, err)
	}
	runDramaTicks(t, svc, project, 1)
	restored, err := svc.repo.DramaSegment(project, submitted.ShotID)
	if err != nil || restored.VideoResourceID != video.VideoResourceID || restored.VideoStatus != model.DramaMediaReady ||
		len(fake.requests) != count || mustDramaProduction(t, svc, project).Status != model.DramaStatusPaused {
		t.Fatalf("paid video was replaced or production resumed: %+v %v", restored, err)
	}
}

func TestDramaCorruptSettingsHoldPaidScriptUntilRepair(t *testing.T) {
	svc, fake := newDramaTestService(t)
	summary := createTestDramaWithMedia(t, svc, DramaReviewAuto, DramaMediaManual)
	project := summary.Project.ID
	for i := 0; i < 20 && fake.byKind["script"] == 0; i++ {
		runDramaTicks(t, svc, project, 1)
	}
	var submitted model.DramaJob
	if err := fake.db.Where("project_id = ? AND kind = ? AND status = ?", project, model.DramaJobScript, model.DramaJobRunning).First(&submitted).Error; err != nil {
		t.Fatal(err)
	}
	count := len(fake.requests)
	if err := svc.repo.UpdateDramaProduction(project, map[string]any{"settings_json": "{corrupt"}); err != nil {
		t.Fatal(err)
	}
	runDramaTicks(t, svc, project, 2)
	waiting, err := svc.repo.DramaJob(project, submitted.ID)
	if err != nil || waiting.Status != model.DramaJobRunning || !dramaAttemptRecorded(waiting, submitted.TaskID) {
		t.Fatalf("paid script was not settled and preserved: %+v %v", waiting, err)
	}
	if _, err := svc.UpdateDramaSettings("usr-drama", project, UpdateDramaSettingsRequest{Settings: &summary.Production.Settings}); err != nil {
		t.Fatal(err)
	}
	runDramaTicks(t, svc, project, 1)
	saved, err := svc.repo.DramaJob(project, submitted.ID)
	if err != nil || saved.Status != model.DramaJobSucceeded || saved.TaskID != submitted.TaskID || saved.AttemptsJSON != waiting.AttemptsJSON || len(fake.requests) != count {
		t.Fatalf("script not applied once from the original task: %+v %v", saved, err)
	}
}

func TestDramaCorruptSettingsHoldScopedPromptCondensation(t *testing.T) {
	svc, fake := newDramaTestService(t)
	project := createTestDramaWithMedia(t, svc, DramaReviewAuto, DramaMediaManual).Project.ID
	runDramaTicks(t, svc, project, 20)
	episodes, err := svc.repo.DramaEpisodes(project)
	if err != nil || len(episodes) == 0 {
		t.Fatalf("load episodes: %v", err)
	}
	if _, err := svc.SetDramaRunning("usr-drama", project, false); err != nil {
		t.Fatal(err)
	}
	req := GenerateDramaSegmentsRequest{Segments: []int{0}}
	if _, err := svc.RequestDramaSegmentPrompts("usr-drama", project, episodes[0].ID, req); err != nil {
		t.Fatal(err)
	}
	runDramaTicks(t, svc, project, 1)
	var submitted model.DramaJob
	if err := fake.db.Where("project_id = ? AND kind = ? AND status = ? AND run_while_paused = ?", project, model.DramaJobSegmentPrompt, model.DramaJobRunning, true).First(&submitted).Error; err != nil {
		t.Fatal(err)
	}
	result := `{"text":"` + strings.Repeat("字", dramaMaxSegmentPromptRunes+1) + `"}`
	if err := fake.db.Model(&model.Task{}).Where("id = ?", submitted.TaskID).Update("result_json", result).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.UpdateDramaProduction(project, map[string]any{"settings_json": "{corrupt"}); err != nil {
		t.Fatal(err)
	}
	count := len(fake.requests)
	runDramaTicks(t, svc, project, 2)
	waiting, err := svc.repo.DramaJob(project, submitted.ID)
	if err != nil || waiting.Status != model.DramaJobRunning || waiting.TaskID != submitted.TaskID ||
		!dramaAttemptRecorded(waiting, submitted.TaskID) || len(fake.requests) != count {
		t.Fatalf("scoped condensation lost the original or submitted a new task: %+v %v", waiting, err)
	}
}

func TestDramaLookDispatchUsesCurrentProjectOwner(t *testing.T) {
	for _, owner := range []string{"usr-drama", model.TeamContentKey("studio")} {
		t.Run(owner, func(t *testing.T) {
			svc, fake := newDramaTestService(t)
			project := model.Project{ID: newID(), UserID: owner}
			base := model.DramaCast{ID: newID(), ProjectID: project.ID, Kind: "character", Name: "小雨", ImageStatus: model.DramaMediaReady, ImageResourceID: "missing"}
			look := model.DramaCast{ID: newID(), ProjectID: project.ID, ParentID: base.ID, Kind: "character", Name: base.Name, LookName: "冬装", Appearance: "棉衣"}
			for _, row := range []any{&project, &base, &look} {
				if err := fake.db.Create(row).Error; err != nil {
					t.Fatal(err)
				}
			}
			run := dramaRun{s: svc, project: &project, settings: parseDramaSettings(encodeDramaSettings(DramaSettings{Models: fakeDramaModels}))}
			job := &model.DramaJob{ID: newID(), ProjectID: project.ID, CastID: look.ID, Kind: model.DramaJobCastImage}
			for _, id := range []string{"missing", fake.resource("other", "image", "image/png"), fake.resource(model.TeamContentKey("other"), "image", "image/png")} {
				if err := fake.db.Model(&base).Update("image_resource_id", id).Error; err != nil {
					t.Fatal(err)
				}
				if _, _, err := run.submitCastImage(job); !errors.Is(err, errDramaReferenceImageUnavailable) || len(fake.requests) != 0 {
					t.Fatalf("missing or foreign image submitted: requests=%d, err=%v", len(fake.requests), err)
				}
			}
			id := fake.resource(owner, "image", "image/png")
			if err := fake.db.Model(&base).Update("image_resource_id", id).Error; err != nil {
				t.Fatal(err)
			}
			fault := errors.New("resource query failed")
			if err := fake.db.Callback().Query().Before("gorm:query").Register("look_reference_read", func(tx *gorm.DB) {
				if tx.Statement.Table == "resources" {
					tx.AddError(fault)
				}
			}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := run.submitCastImage(job); !errors.Is(err, fault) || len(fake.requests) != 0 {
				t.Fatalf("storage error mistaken for a missing image: %v", err)
			}
			if err := fake.db.Callback().Query().Remove("look_reference_read"); err != nil {
				t.Fatal(err)
			}
			task, skipped, err := run.submitCastImage(job)
			if err != nil || skipped || task == nil || task.UserID != owner || !strings.Contains(task.InputJSON, "resource:"+id) || len(fake.requests) != 1 {
				t.Fatalf("valid base image was not submitted for %q: %+v, %v", owner, task, err)
			}
		})
	}
}

func TestDramaVideoAndPromptPreviewExplainUnavailableImages(t *testing.T) {
	svc, fake := newDramaTestService(t)
	project := createTestDramaWithMedia(t, svc, DramaReviewAuto, DramaMediaManual).Project
	runDramaTicks(t, svc, project.ID, 20)
	row := mustDramaProduction(t, svc, project.ID)
	casts, err := svc.repo.DramaCasts(project.ID)
	if err != nil {
		t.Fatal(err)
	}
	run := dramaRun{s: svc, project: &project, production: row, settings: parseDramaSettings(row.SettingsJSON), casts: casts}
	var segment model.DramaSegment
	if err := fake.db.Where("project_id = ? AND segment_index = 0", project.ID).First(&segment).Error; err != nil {
		t.Fatal(err)
	}
	before := len(fake.requests)
	for _, id := range []string{"missing", fake.resource("other", "image", "image/png")} {
		images, err := json.Marshal([]model.DramaReferenceImage{{ResourceID: id, Name: "旧图"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.repo.UpdateDramaSegmentFields(segment.ID, map[string]any{"video_status": model.DramaMediaQueued, "reference_images_json": string(images)}); err != nil {
			t.Fatal(err)
		}
		detail, err := svc.DramaEpisodeDetail(project.UserID, project.ID, segment.EpisodeID)
		if err != nil || !strings.Contains(detail.Segments[0].Request.Warning, "请重新选择") {
			t.Fatalf("preview did not explain the missing image: %+v, %v", detail, err)
		}
		job := model.DramaJob{ProjectID: project.ID, EpisodeID: segment.EpisodeID, ShotID: segment.ID, Kind: model.DramaJobSegmentVideo}
		if _, _, err := run.submitSegmentVideo(&job); err == nil || !strings.Contains(err.Error(), "请重新选择") || len(fake.requests) != before {
			t.Fatalf("video submitted with unavailable image %q or missing actionable error: %v", id, err)
		}
	}
}

func TestDramaSegmentPromptPreviewLookupFailureKeepsLabelsOnRetry(t *testing.T) {
	svc, fake := newDramaTestService(t)
	project := createTestDramaWithMedia(t, svc, DramaReviewEvery, DramaMediaManual).Project.ID
	runDramaTicks(t, svc, project, 20)
	var segment model.DramaSegment
	if err := fake.db.Where("project_id = ? AND segment_index = 0", project).First(&segment).Error; err != nil {
		t.Fatal(err)
	}
	id := fake.resource("usr-drama", "image", "image/png")
	if err := fake.db.Model(&model.DramaCast{}).Where("project_id = ?", project).Updates(map[string]any{"image_status": model.DramaMediaReady, "image_resource_id": id}).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.UpdateDramaSegmentFields(segment.ID, map[string]any{"prompt_status": "", "video_prompt": ""}); err != nil {
		t.Fatal(err)
	}
	job := model.DramaJob{ID: newID(), ProjectID: project, EpisodeID: segment.EpisodeID, ShotID: segment.ID, Kind: model.DramaJobSegmentPrompt, Status: model.DramaJobQueued}
	if err := fake.db.Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	fault := errors.New("resource lookup unavailable")
	inject := true
	const callback = "drama_preview_resource_lookup"
	if err := fake.db.Callback().Query().After("gorm:query").Register(callback, func(tx *gorm.DB) {
		if inject && tx.Statement.Table == "resources" {
			tx.AddError(fault)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fake.db.Callback().Query().Remove(callback) })
	count := len(fake.requests)
	if err := svc.tickDrama(&model.DramaProduction{ProjectID: project}); !errors.Is(err, fault) {
		t.Fatalf("expected resource lookup failure, got %v", err)
	}
	inject = false
	stored, err := svc.repo.DramaJob(project, job.ID)
	if err != nil || stored.Status != model.DramaJobQueued || stored.TaskID != "" || len(fake.requests) != count {
		t.Fatalf("preview failure submitted or lost the original job: %+v %v", stored, err)
	}
	after, err := svc.repo.DramaSegment(project, segment.ID)
	if err != nil || after.PromptStatus != "" || after.VideoPrompt != "" {
		t.Fatalf("unexpected prompt after failed preview: %+v %v", after, err)
	}
	runDramaTicks(t, svc, project, 1)
	if len(fake.requests) != count+1 || !strings.Contains(fake.requests[count].Prompt, "参考图1") {
		t.Fatalf("retry must write with the actual reference labels: %v", fake.byKind)
	}
}

func TestDramaEpisodeDetailReportsScriptReadFailure(t *testing.T) {
	svc, fake := newDramaTestService(t)
	project := createTestDrama(t, svc, DramaReviewEvery).Project.ID
	episode := model.DramaEpisode{ID: newID(), ProjectID: project, Number: 1, Stage: model.DramaEpisodeQueued}
	if err := fake.db.Create(&episode).Error; err != nil {
		t.Fatal(err)
	}
	detail, err := svc.DramaEpisodeDetail("usr-drama", project, episode.ID)
	if err != nil || detail.ScriptJob != nil {
		t.Fatalf("missing optional script job: %+v %v", detail.ScriptJob, err)
	}
	job := model.DramaJob{ID: newID(), ProjectID: project, EpisodeID: episode.ID, Kind: model.DramaJobScript, Status: model.DramaJobSucceeded}
	if err := fake.db.Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	fault := errors.New("script read failed")
	const callback = "drama_detail_script_lookup"
	if err := fake.db.Callback().Query().After("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "drama_jobs" && slices.Contains(tx.Statement.Vars, any(model.DramaJobScript)) {
			tx.AddError(fault)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fake.db.Callback().Query().Remove(callback) })
	if _, err := svc.DramaEpisodeDetail("usr-drama", project, episode.ID); !errors.Is(err, fault) {
		t.Fatalf("expected script lookup failure, got %v", err)
	}
}

func TestDramaPaidVideoRevisionRace(t *testing.T) {
	for _, tc := range []struct {
		name, status, newerVideo string
		revision                 int64
	}{
		{"empty", model.DramaMediaStale, "", 2},
		{"queued", model.DramaMediaQueued, "", 2},
		{"new result", model.DramaMediaReady, "newer", 2},
		{"same revision new result", model.DramaMediaReady, "newer", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, fake := newDramaTestService(t)
			project := createTestDrama(t, svc, DramaReviewAuto).Project
			segment := model.DramaSegment{ID: newID(), ProjectID: project.ID, EpisodeID: newID(), Revision: 1, VideoStatus: model.DramaMediaRunning}
			if err := fake.db.Create(&segment).Error; err != nil {
				t.Fatal(err)
			}
			id := fake.resource(project.UserID, "video", "video/mp4")
			payload, err := json.Marshal(dramaRevisionPayload{Revision: segment.Revision, Seconds: 5, ContentDurationMs: 4500})
			if err != nil {
				t.Fatal(err)
			}
			job := &model.DramaJob{ShotID: segment.ID, PayloadJSON: string(payload)}
			task := &model.Task{ID: newID(), ResultJSON: `{"mode":"video","video":{"resourceId":"` + id + `"}}`}
			raced := false
			const callback = "drama_video_revision_change"
			if err := fake.db.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
				if !raced && tx.Statement.Table == "drama_segments" {
					raced = true
					tx.AddError(tx.Session(&gorm.Session{NewDB: true}).Exec("UPDATE drama_segments SET revision = ?, video_status = ?, video_resource_id = ? WHERE id = ?", tc.revision, tc.status, tc.newerVideo, segment.ID).Error)
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = fake.db.Callback().Update().Remove(callback) })
			svc.dramaTailFrameHook = func(string, string, int64) (string, error) {
				t.Fatal("obsolete result triggered tail extraction")
				return "", nil
			}
			run := dramaRun{s: svc, project: &project}
			if err := run.applySegmentVideo(job, task); err != nil {
				t.Fatal(err)
			}
			got, err := svc.repo.DramaSegment(project.ID, segment.ID)
			if err != nil || !raced || got.Revision != tc.revision || got.VideoStatus != tc.status || got.TailFrameResourceID != "" {
				t.Fatalf("unexpected state after edit: %+v %v", got, err)
			}
			if tc.status == model.DramaMediaStale {
				if got.VideoResourceID != id || got.VideoSeconds != 5 || got.VideoContentDurationMs != 4500 {
					t.Fatalf("lost late paid result: %+v", got)
				}
			} else if got.VideoResourceID != tc.newerVideo {
				t.Fatalf("overwrote later work: %+v", got)
			}
			takes, err := svc.repo.DramaTakes(project.ID, segment.ID, "video", 10)
			if err != nil || len(takes) != 1 || takes[0].ResourceID != id {
				t.Fatalf("lost paid version: %+v %v", takes, err)
			}
		})
	}
}
