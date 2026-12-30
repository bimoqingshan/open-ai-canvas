package app

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

func TestDramaPromptRecoversOnlyInvalidOutput(t *testing.T) {
	const short = "纳兰嫣然抬手：“我今日来，是要退婚。”"
	for _, scenario := range []string{"empty then valid", "empty after cleaning twice", "short requires review", "edited while running", "upstream failed"} {
		t.Run(scenario, func(t *testing.T) {
			svc, fake := newDramaTestService(t)
			project := createTestDrama(t, svc, DramaReviewAuto).Project.ID
			var target, segmentID string
			var calls int
			svc.dramaTaskHook = func(user string, req CreateTaskRequest, timeline *renderProject) (*model.Task, error) {
				task, err := fake.submit(user, req, timeline)
				if err != nil || req.Type != "canvas_text" {
					return task, err
				}
				config := req.Input["config"].(map[string]any)
				if !strings.Contains(stringValue(config["systemPrompt"]), "整段视频提示词") {
					return task, nil
				}
				meta := req.Input["metadata"].(map[string]any)
				if target == "" {
					target, segmentID = stringValue(meta["dramaJobId"]), stringValue(meta["shotId"])
				}
				if stringValue(meta["dramaJobId"]) != target {
					return task, nil
				}
				calls++
				switch scenario {
				case "upstream failed":
					task.Status, task.Error = model.TaskStatusFailed, "上游拒绝"
				case "empty then valid":
					if calls == 1 {
						task.ResultJSON = `{"text":""}`
					}
				case "empty after cleaning twice":
					task.ResultJSON = `{"text":"第一行："}`
				default:
					task.ResultJSON = `{"text":"` + short + `"}`
				}
				return task, fake.db.Save(task).Error
			}
			for tick := 0; tick < 20 && calls == 0; tick++ {
				runDramaTicks(t, svc, project, 1)
			}
			if calls != 1 {
				t.Fatalf("first submission count = %d", calls)
			}
			segment, err := svc.repo.DramaSegment(project, segmentID)
			if err != nil {
				t.Fatal(err)
			}
			var original model.DramaJob
			if err := fake.db.First(&original, "id = ?", target).Error; err != nil {
				t.Fatal(err)
			}
			queued := original
			queued.Status = model.DramaJobQueued
			if err := svc.repo.ResolveInvalidDramaPrompt(&queued, "replaced-task", segment.Revision); !errors.Is(err, repository.ErrDramaJobChanged) {
				t.Fatalf("stale task was accepted: %v", err)
			}
			manual := "创作者核对后保存的手写分镜。"
			if scenario == "edited while running" {
				if err := svc.UpdateDramaSegment("usr-drama", project, segment.EpisodeID, segment.SegmentIndex, UpdateDramaSegmentRequest{VideoPromptOverride: &manual}); err != nil {
					t.Fatal(err)
				}
			}
			runDramaTicks(t, svc, project, 30)
			var job model.DramaJob
			if err := fake.db.First(&job, "id = ?", target).Error; err != nil {
				t.Fatal(err)
			}
			updated, err := svc.repo.DramaSegment(project, segmentID)
			if err != nil {
				t.Fatal(err)
			}
			summary, err := svc.DramaSummary("usr-drama", project)
			if err != nil {
				t.Fatal(err)
			}
			var history []DramaJobAttempt
			if err := json.Unmarshal([]byte(job.AttemptsJSON), &history); err != nil {
				t.Fatal(err)
			}
			var rewrites, originalTaskRecords int
			for _, item := range history {
				if item.Status == dramaAttemptAutoRewrite {
					rewrites++
				}
				if item.TaskID == original.TaskID {
					originalTaskRecords++
				}
			}
			if originalTaskRecords != 1 {
				t.Fatalf("original task history: %+v", history)
			}
			switch scenario {
			case "empty then valid":
				if calls != 2 || rewrites != 1 || job.Status != model.DramaJobSucceeded || summary.Workflow.PrimaryAction.Action != DramaNextActionEditFinal {
					t.Fatalf("recovery: calls=%d history=%+v status=%s", calls, history, summary.Production.Status)
				}
			case "empty after cleaning twice":
				if calls != 2 || rewrites != 1 || updated.PromptStatus != model.DramaMediaFailed || !strings.Contains(updated.PromptError, "自动重写后仍未通过") || summary.Workflow.Steps[1].State != "blocked" {
					t.Fatalf("retry limit: calls=%d history=%+v error=%s", calls, history, updated.PromptError)
				}
				if _, err := svc.RetryFailedDrama("usr-drama", project, "all"); err != nil {
					t.Fatal(err)
				}
				runDramaTicks(t, svc, project, 25)
				final, err := svc.DramaSummary("usr-drama", project)
				if err != nil || calls != 2 || final.Workflow.PrimaryAction.Action != DramaNextActionEditFinal {
					t.Fatalf("manual retry replayed invalid output: %s, %v", final.Production.Status, err)
				}
			case "short requires review":
				if calls != 1 || rewrites != 0 || job.Status != model.DramaJobSucceeded || updated.VideoPrompt != short || updated.PromptStatus != model.DramaPromptReview || !strings.Contains(updated.PromptError, "较短") || dramaPromptReady(*updated) {
					t.Fatalf("short prompt not retained for review: calls=%d history=%+v segment=%+v", calls, history, updated)
				}
				action := summary.Workflow.PrimaryAction
				if action.Action != DramaNextActionReview || action.NextEpisodeID != segment.EpisodeID || action.NextSegmentIndex == nil || *action.NextSegmentIndex != segment.SegmentIndex {
					t.Fatalf("missing prompt review action: %+v", action)
				}
				if _, err := svc.RetryFailedDrama("usr-drama", project, "all"); err != nil {
					t.Fatal(err)
				}
				runDramaTicks(t, svc, project, 10)
				if calls != 1 {
					t.Fatalf("retrying failed jobs rewrote the short prompt %d times", calls-1)
				}
				for _, request := range dramaVideoRequests(fake) {
					if request.Input["metadata"].(map[string]any)["shotId"] == segmentID {
						t.Fatal("submitted a video before prompt review")
					}
				}
				if err := svc.UpdateDramaSegment("usr-drama", project, segment.EpisodeID, segment.SegmentIndex, UpdateDramaSegmentRequest{VideoPromptOverride: &updated.VideoPrompt}); err != nil {
					t.Fatal(err)
				}
				confirmed, err := svc.repo.DramaSegment(project, segmentID)
				if err != nil || !dramaPromptReady(*confirmed) || confirmed.PromptError != "" {
					t.Fatalf("confirming the current prompt failed: %+v, %v", confirmed, err)
				}
			case "edited while running":
				if calls != 1 || rewrites != 0 || updated.VideoPromptOverride != manual || !dramaPromptReady(*updated) {
					t.Fatalf("manual edit lost: calls=%d history=%+v status=%s", calls, history, updated.PromptStatus)
				}
			case "upstream failed":
				if calls != 1 || rewrites != 0 || updated.PromptError != "上游拒绝" {
					t.Fatalf("upstream rejection: calls=%d history=%+v error=%s", calls, history, updated.PromptError)
				}
			}
		})
	}
}

func TestDramaShortPromptReviewPriority(t *testing.T) {
	svc, fake := newDramaTestService(t)
	run := &dramaRun{s: svc, project: &model.Project{ID: "project"}}
	for _, tc := range []struct {
		name, prompt, dialogue, manual, status, notice string
	}{
		{"49 characters", strings.Repeat("风", 49), "", "", model.DramaPromptReview, "较短"},
		{"50 characters", strings.Repeat("风", 50), "", "", model.DramaMediaReady, ""},
		{"missing dialogue", "风起。", "等一下。", "", model.DramaPromptConflict, "台词"},
		{"manual preserved", "风起。", "等一下。", "手写稿", model.DramaPromptReview, "手写"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			segment := model.DramaSegment{ID: tc.name, ProjectID: run.project.ID, EpisodeID: tc.name, VideoPromptOverride: tc.manual}
			if err := fake.db.Create(&segment).Error; err != nil {
				t.Fatal(err)
			}
			if err := fake.db.Create(&model.DramaShot{ID: tc.name, ProjectID: run.project.ID, EpisodeID: tc.name, Dialogue: tc.dialogue}).Error; err != nil {
				t.Fatal(err)
			}
			job := &model.DramaJob{ShotID: segment.ID, PayloadJSON: encodeDramaRevision(segment.Revision)}
			if err := run.applySegmentPrompt(job, &model.Task{ResultJSON: `{"text":"第一行：` + tc.prompt + `"}`}); err != nil {
				t.Fatal(err)
			}
			saved, err := svc.repo.DramaSegment(segment.ProjectID, segment.ID)
			if err != nil || saved.VideoPrompt != tc.prompt || saved.VideoPromptOverride != tc.manual || saved.PromptStatus != tc.status || !strings.Contains(saved.PromptError, tc.notice) {
				t.Fatalf("saved prompt: %+v, %v", saved, err)
			}
		})
	}
}
