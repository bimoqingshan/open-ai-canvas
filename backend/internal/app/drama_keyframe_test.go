package app

import (
	"fmt"
	"testing"

	"yingce/backend/internal/model"
)

func TestDramaKeyframeOnlyRunsOncePerVideoJob(t *testing.T) {
	for _, outcome := range []string{"rejected", "failed", "empty", "ready"} {
		t.Run(outcome, func(t *testing.T) {
			svc, upstream := newDramaTestService(t)
			summary, err := svc.CreateDrama("usr-drama", CreateDramaRequest{
				Name: "起幅", Start: true, SourceFormat: model.DramaSourceStoryboard,
				Settings: DramaSettings{Models: fakeDramaModels, MediaMode: DramaMediaAuto, ReviewMode: DramaReviewAuto,
					VideoContinuity: DramaContinuityParallel, Passthrough: true, KeyframeFirst: true},
				Chapters: []DramaChapterInput{{Title: "第一集", Text: "镜号,时长,动作\n01,4,在窗边抬手"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			keyframes := 0
			svc.dramaTaskHook = func(user string, req CreateTaskRequest, timeline *renderProject) (*model.Task, error) {
				if outcome == "rejected" && req.Type == "canvas_image" {
					keyframes++
					return nil, BadAuthRequest("图片参数无效")
				}
				task, err := upstream.submit(user, req, timeline)
				if err != nil || req.Type != "canvas_image" || req.Input["metadata"].(map[string]any)["dramaKeyframe"] != true {
					return task, err
				}
				keyframes++
				switch outcome {
				case "failed":
					task.Status, task.Error, task.ResultJSON = model.TaskStatusFailed, "起幅生成失败", ""
				case "empty":
					task.ResultJSON = `{"images":[]}`
				}
				return task, upstream.db.Save(task).Error
			}
			runDramaTicks(t, svc, summary.Project.ID, 12)
			videos := dramaVideoRequests(upstream)
			if outcome == "rejected" {
				segments, err := svc.repo.DramaSegments(summary.Episodes[0].ID)
				if err != nil || len(segments) != 1 || segments[0].VideoStatus != model.DramaMediaFailed || keyframes != 1 || len(videos) != 0 {
					t.Fatalf("rejected keyframe bypassed admission: %d, %d, %+v, %v", keyframes, len(videos), segments, err)
				}
				return
			}
			if keyframes != 1 || len(videos) != 1 {
				t.Fatalf("expected a single keyframe attempt and a single video, got %d and %d", keyframes, len(videos))
			}
			if (videos[0].Operation == "image_to_video") != (outcome == "ready") {
				t.Fatalf("unexpected video operation after %s keyframe: %s", outcome, videos[0].Operation)
			}
			segments, err := svc.repo.DramaSegments(summary.Episodes[0].ID)
			if err != nil || len(segments) != 1 || !dramaSegmentVideoDone(segments[0]) {
				t.Fatalf("video did not finish: %+v, %v", segments, err)
			}
		})
	}
}

func startDramaWindow(t *testing.T, svc *Service, strict bool) DramaSummary {
	t.Helper()
	chapters := make([]DramaChapterInput, dramaEpisodeWindow+1)
	for i := range chapters {
		chapters[i] = DramaChapterInput{Title: fmt.Sprintf("第%d集", i+1), Text: "镜号,时长,动作\n01,4,在窗边抬手"}
	}
	summary, err := svc.CreateDrama("usr-drama", CreateDramaRequest{
		Name: "长篇", Start: true, SourceFormat: model.DramaSourceStoryboard,
		Settings: DramaSettings{Models: fakeDramaModels, MediaMode: DramaMediaAuto, ReviewMode: DramaReviewAuto,
			VideoContinuity: DramaContinuityParallel, Passthrough: true, StrictCastReferences: strict},
		Chapters: chapters,
	})
	if err != nil {
		t.Fatal(err)
	}
	runDramaTicks(t, svc, summary.Project.ID, 1)
	last := summary.Episodes[dramaEpisodeWindow].ID
	episode, err := svc.repo.DramaEpisode(summary.Project.ID, last)
	if err != nil || episode.Stage != model.DramaEpisodeQueued {
		t.Fatalf("initial window exceeded: %+v, %v", episode, err)
	}
	return summary
}

func TestDramaStrictCastFailureReleasesWindowButKeepsVideoHeld(t *testing.T) {
	svc, upstream := newDramaTestService(t)
	summary := startDramaWindow(t, svc, true)
	projectID := summary.Project.ID
	actor := createDramaMaterial(t, svc, projectID, "character", "林晚")
	if err := svc.repo.UpdateDramaCastFields(actor.ID, map[string]any{"image_status": model.DramaMediaFailed}); err != nil {
		t.Fatal(err)
	}
	// 前十二集已有分镜，第十三集尚未开始，不引用这个角色。
	if err := upstream.db.Model(&model.DramaShot{}).Where("project_id = ?", projectID).
		Update("cast_ids_json", encodeStringList([]string{actor.ID})).Error; err != nil {
		t.Fatal(err)
	}
	if err := upstream.db.Model(&model.DramaEpisode{}).Where("project_id = ? AND number <= ?", projectID, dramaEpisodeWindow).
		Update("stage", model.DramaEpisodeVideo).Error; err != nil {
		t.Fatal(err)
	}
	runDramaTicks(t, svc, projectID, 8)
	last, err := svc.repo.DramaEpisode(projectID, summary.Episodes[dramaEpisodeWindow].ID)
	if err != nil || last.Stage != model.DramaEpisodeRender || upstream.byKind["video"] != 1 || upstream.byKind["image"] != 0 {
		t.Fatalf("only the independent episode should run: %+v, %v, tasks %v", last, err, upstream.byKind)
	}
}
