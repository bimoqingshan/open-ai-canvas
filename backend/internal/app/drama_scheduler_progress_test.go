package app

import (
	"encoding/json"
	"strings"
	"testing"

	"yingce/backend/internal/model"
)

func TestDramaChapterPauseStopsOrdinaryDispatchInCurrentTick(t *testing.T) {
	svc, upstream := newDramaTestService(t)
	project := createTestDrama(t, svc, DramaReviewAuto).Project
	row, err := svc.repo.DramaProduction(project.ID)
	if err != nil {
		t.Fatal(err)
	}
	settings := parseDramaSettings(row.SettingsJSON)
	settings.EpisodeMode, settings.ChaptersPerEpisode = DramaEpisodeModeChapter, 2
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.UpdateDramaProduction(project.ID, map[string]any{"stage": model.DramaStageProduce, "settings_json": string(raw)}); err != nil {
		t.Fatal(err)
	}
	if err := upstream.db.Model(&model.ProjectUnit{}).Where("project_id = ?", project.ID).Update("word_count", dramaEpisodeSourceRunes).Error; err != nil {
		t.Fatal(err)
	}
	cast := createDramaMaterial(t, svc, project.ID, "character", "林晚")
	if err := upstream.db.Model(&model.DramaCast{}).Where("id = ?", cast.ID).Update("image_status", model.DramaMediaQueued).Error; err != nil {
		t.Fatal(err)
	}
	job := &model.DramaJob{ID: newID(), ProjectID: project.ID, Kind: model.DramaJobCastImage, CastID: cast.ID, Status: model.DramaJobQueued}
	if err := upstream.db.Create(job).Error; err != nil {
		t.Fatal(err)
	}
	runDramaTicks(t, svc, project.ID, 1)
	row, err = svc.repo.DramaProduction(project.ID)
	if err != nil || row.Status != model.DramaStatusPaused || !strings.Contains(row.PauseReason, "分集失败") || len(upstream.requests) != 0 {
		t.Fatalf("chapter failure did not stop dispatch: %+v, %v, requests %v", row, err, upstream.byKind)
	}
	queued, err := svc.repo.DramaJob(project.ID, job.ID)
	if err != nil || queued.Status != model.DramaJobQueued {
		t.Fatalf("ordinary queued job lost: %+v, %v", queued, err)
	}
}

func TestDramaPlanWarningSurvivesScriptApplication(t *testing.T) {
	svc, upstream := newDramaTestService(t)
	project := createTestDramaWithMedia(t, svc, DramaReviewAuto, DramaMediaManual).Project
	for ticks := 0; upstream.byKind["plan"] == 0 && ticks < 5; ticks++ {
		runDramaTicks(t, svc, project.ID, 1)
	}
	job, err := svc.repo.LatestDramaJob(project.ID, model.DramaJobPlan, "")
	if err != nil {
		t.Fatal(err)
	}
	output := `{"text":"{\"episodes\":[{\"chapters\":[1,3],\"title\":\"同行\",\"hook\":{}}]}"}`
	if err := upstream.db.Model(&model.Task{}).Where("id = ?", job.TaskID).Update("result_json", output).Error; err != nil {
		t.Fatal(err)
	}
	runDramaTicks(t, svc, project.ID, 6)
	summary, err := svc.DramaSummary(project.UserID, project.ID)
	if err != nil || len(summary.Episodes) != 1 || summary.Episodes[0].ShotCount == 0 ||
		!strings.Contains(summary.Episodes[0].Warning, "开场钩子") || !strings.Contains(summary.Episodes[0].Warning, "第 2 章") {
		t.Fatalf("plan warnings missing after script: %+v, %v", summary.Episodes, err)
	}
}

func TestDramaEpisodeWindowDoesNotBlockOnManualIntervention(t *testing.T) {
	svc, upstream := newDramaTestService(t)
	summary := startDramaWindow(t, svc, false)
	for i, e := range summary.Episodes[:dramaEpisodeWindow] {
		var err error
		switch i % 4 {
		case 0:
			err = upstream.db.Model(&model.DramaEpisode{}).Where("id = ?", e.ID).
				Updates(map[string]any{"stage": model.DramaEpisodeScript, "error": "分镜待修正"}).Error
		default:
			status := []string{"", model.DramaMediaFailed, model.DramaPromptReview, model.DramaPromptConflict}[i%4]
			err = upstream.db.Model(&model.DramaSegment{}).Where("episode_id = ?", e.ID).Update("prompt_status", status).Error
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	runDramaTicks(t, svc, summary.Project.ID, 8)
	episode, err := svc.repo.DramaEpisode(summary.Project.ID, summary.Episodes[dramaEpisodeWindow].ID)
	if err != nil || episode.Stage != model.DramaEpisodeRender || upstream.byKind["video"] != 1 {
		t.Fatalf("last episode should finish independently: %+v, %v, tasks %v", episode, err, upstream.byKind)
	}
}

func TestDramaPausedSelectionExplainsUnstartedReference(t *testing.T) {
	svc, upstream := newDramaTestService(t)
	summary := createBatchStoryboard(t, svc, "镜号,时长,动作\n01,4,在窗边抬手", DramaMediaManual)
	projectID, episodeID := summary.Project.ID, summary.Episodes[0].ID
	runDramaTicks(t, svc, projectID, 3)
	actor := createDramaMaterial(t, svc, projectID, "character", "林晚")
	if err := upstream.db.Model(&model.DramaShot{}).Where("episode_id = ?", episodeID).
		Update("cast_ids_json", encodeStringList([]string{actor.ID})).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RegenerateDramaCast("usr-drama", projectID, actor.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetDramaRunning("usr-drama", projectID, false); err != nil {
		t.Fatal(err)
	}
	req := GenerateDramaSegmentsRequest{Segments: []int{0}, OnlySelected: true}
	if _, err := svc.GenerateDramaSegments("usr-drama", projectID, episodeID, req); err != nil {
		t.Fatal(err)
	}
	runDramaTicks(t, svc, projectID, 3)
	detail, err := svc.DramaEpisodeDetail("usr-drama", projectID, episodeID)
	if err != nil {
		t.Fatal(err)
	}
	wait := detail.Segments[0].VideoWait
	if !strings.Contains(wait, actor.Name) || !strings.Contains(wait, "继续制作") || len(upstream.requests) != 0 {
		t.Fatalf("expected paused reference dependency without new charges: wait %q, tasks %v", wait, upstream.byKind)
	}
}

func TestDramaManualDraftDoesNotBecomeAnUnresolvableWait(t *testing.T) {
	svc, upstream := newDramaTestService(t)
	summary := createBatchStoryboard(t, svc, "镜号,时长,动作\n01,4,在窗边抬手", DramaMediaManual)
	projectID, episodeID := summary.Project.ID, summary.Episodes[0].ID
	runDramaTicks(t, svc, projectID, 3)
	if _, err := svc.ReleaseDramaMedia("usr-drama", projectID, ReleaseDramaMediaRequest{Target: "all"}); err != nil {
		t.Fatal(err)
	}
	manual := createDramaMaterial(t, svc, projectID, "character", "手动角色")
	if err := upstream.db.Model(&model.DramaShot{}).Where("episode_id = ?", episodeID).Update("cast_ids_json", encodeStringList([]string{manual.ID})).Error; err != nil {
		t.Fatal(err)
	}
	runDramaTicks(t, svc, projectID, 8)
	current, err := svc.repo.DramaCast(projectID, manual.ID)
	if err != nil || current.ImageStatus != model.DramaMediaDraft || upstream.byKind["image"] != 0 || upstream.byKind["video"] != 1 {
		t.Fatalf("unrequested draft must stay untouched without blocking video: %+v, %v, tasks %v", current, err, upstream.byKind)
	}
}

func TestDramaManualOnlySelectedCanFinishWithoutReleasingEpisode(t *testing.T) {
	svc, upstream := newDramaTestService(t)
	summary := createBatchStoryboard(t, svc, "镜号,时长,动作\n01,4,在窗边抬手\n02,4,推开窗户", DramaMediaManual)
	projectID, episodeID := summary.Project.ID, summary.Episodes[0].ID
	runDramaTicks(t, svc, projectID, 3)
	for index, stage := range []string{model.DramaEpisodeReview, model.DramaEpisodeRender} {
		req := GenerateDramaSegmentsRequest{Segments: []int{index}, OnlySelected: true}
		if _, err := svc.GenerateDramaSegments("usr-drama", projectID, episodeID, req); err != nil {
			t.Fatal(err)
		}
		runDramaTicks(t, svc, projectID, 6)
		current, err := svc.DramaSummary("usr-drama", projectID)
		if err != nil {
			t.Fatal(err)
		}
		episode := current.Episodes[0]
		if episode.Stage != stage || episode.MediaReleased || episode.AwaitingMedia != (index == 0) || upstream.byKind["video"] != index+1 {
			t.Fatalf("selected segment %d: episode %+v, tasks %v", index, episode, upstream.byKind)
		}
	}
}
