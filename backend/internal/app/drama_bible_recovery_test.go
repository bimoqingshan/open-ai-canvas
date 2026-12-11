package app

import (
	"encoding/json"
	"strings"
	"testing"

	"yingce/backend/internal/model"
)

const truncatedDramaBible = `{"text":"{\"characters\":[{\"name\":\"未完成"}`

func TestDramaBibleRetryRegeneratesTruncatedResult(t *testing.T) {
	svc, upstream := newDramaTestService(t)
	summary := createTestDramaWithMedia(t, svc, DramaReviewAuto, DramaMediaManual)
	projectID := summary.Project.ID
	runDramaTicks(t, svc, projectID, 1)
	job, err := svc.repo.LatestDramaJob(projectID, model.DramaJobBible, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := upstream.db.Model(&model.Task{}).Where("id = ?", job.TaskID).Update("result_json", truncatedDramaBible).Error; err != nil {
		t.Fatal(err)
	}
	if err := upstream.db.Model(job).Updates(map[string]any{"status": model.DramaJobFailed, "payload_json": ""}).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.UpdateDramaProduction(projectID, map[string]any{"status": model.DramaStatusPaused}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RetryFailedDrama("usr-drama", projectID, "all"); err != nil {
		t.Fatal(err)
	}
	runDramaTicks(t, svc, projectID, 5)
	row, err := svc.repo.DramaProduction(projectID)
	if err != nil || row.Stage != model.DramaStageProduce || upstream.byKind["bible"] < 2 {
		t.Fatalf("truncated response must be regenerated: row=%+v calls=%v err=%v", row, upstream.byKind, err)
	}
	stored, err := svc.repo.Task(job.TaskID)
	if err != nil || stored.ResultJSON != truncatedDramaBible {
		t.Fatalf("original response changed: %v", err)
	}
}

func TestDramaBibleProcessesSourcePastSample(t *testing.T) {
	svc, upstream := newDramaTestService(t)
	const first = "上卷开始"
	const last = "下卷终场独有角色"
	chapters := make([]DramaChapterInput, 10)
	for i := range chapters {
		chapters[i] = DramaChapterInput{Title: "正文", Text: strings.Repeat("甲", 10_000)}
	}
	chapters[0].Text = first + chapters[0].Text
	chapters[9].Text += last
	summary, err := svc.CreateDrama("usr-drama", CreateDramaRequest{
		Name: "长篇", Start: true,
		Settings: DramaSettings{MediaMode: DramaMediaManual, Models: fakeDramaModels, EpisodeMode: DramaEpisodeModeChapter, ChaptersPerEpisode: 1},
		Chapters: chapters,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.dramaTaskHook = func(userID string, req CreateTaskRequest, render *renderProject) (*model.Task, error) {
		task, err := upstream.submit(userID, req, render)
		if err != nil || !strings.Contains(req.Prompt, last) || !strings.Contains(req.Prompt, "【本批原文】") {
			return task, err
		}
		return task, upstream.db.Model(task).Update("result_json", `{"text":"{\"characters\":[{\"name\":\"末章人物\"},{\"name\":\"炎儿\"}],\"props\":[],\"scenes\":[]}"}`).Error
	}
	runDramaTicks(t, svc, summary.Project.ID, 24)
	var calls, firstCount, lastCount, sourceCount int
	for _, req := range upstream.requests {
		config, _ := req.Input["config"].(map[string]any)
		system, _ := config["systemPrompt"].(string)
		if !strings.Contains(system, "作品圣经") {
			continue
		}
		calls++
		firstCount += strings.Count(req.Prompt, first)
		lastCount += strings.Count(req.Prompt, last)
		sourceCount += strings.Count(req.Prompt, "甲") + strings.Count(req.Prompt, "乙")
	}
	row, err := svc.repo.DramaProduction(summary.Project.ID)
	if err != nil || row.Stage != model.DramaStageProduce || calls <= 1 || firstCount != 1 || lastCount != 1 || sourceCount != 100_000 {
		t.Fatalf("source coverage: requests=%d first=%d last=%d source=%d stage=%+v err=%v", calls, firstCount, lastCount, sourceCount, row, err)
	}
	casts, err := svc.repo.DramaCasts(summary.Project.ID)
	if err != nil {
		t.Fatal(err)
	}
	var finalCharacter bool
	for _, cast := range casts {
		finalCharacter = finalCharacter || cast.Name == "末章人物"
		if cast.Name == "炎儿" {
			t.Fatal("existing unambiguous alias must resolve to the original character")
		}
	}
	if !finalCharacter {
		t.Fatal("character from the end of the source must be persisted")
	}
}

func TestDramaBibleRetriesOnlyTruncatedBatch(t *testing.T) {
	svc, upstream := newDramaTestService(t)
	summary, err := svc.CreateDrama("usr-drama", CreateDramaRequest{
		Name: "批次恢复", Start: true,
		Settings: DramaSettings{MediaMode: DramaMediaManual, Models: fakeDramaModels, EpisodeMode: DramaEpisodeModeChapter, ChaptersPerEpisode: 1},
		Chapters: []DramaChapterInput{
			{Title: "首章", Text: strings.Repeat("甲", 10_000)},
			{Title: "次章", Text: strings.Repeat("乙", 10_000)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	projectID := summary.Project.ID
	runDramaTicks(t, svc, projectID, 2)
	failed, err := svc.repo.LatestDramaJob(projectID, model.DramaJobBible, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := upstream.db.Model(&model.Task{}).Where("id = ?", failed.TaskID).Update("result_json", truncatedDramaBible).Error; err != nil {
		t.Fatal(err)
	}
	runDramaTicks(t, svc, projectID, 3)
	retried, err := svc.repo.DramaJob(projectID, failed.ID)
	if err != nil || retried.Status != model.DramaJobSucceeded || retried.TaskID == failed.TaskID || !dramaAttemptRecorded(retried, failed.TaskID) {
		t.Fatalf("expected successful replacement preserving original task history: %+v %v", retried, err)
	}
	var sizes [][2]int
	for _, req := range upstream.requests {
		if strings.Contains(req.Prompt, "【本批原文】") {
			sizes = append(sizes, [2]int{strings.Count(req.Prompt, "甲"), strings.Count(req.Prompt, "乙")})
		}
	}
	want := [][2]int{{10_000, 0}, {0, 10_000}, {0, 5_000}, {0, 5_000}}
	if len(sizes) != len(want) {
		t.Fatalf("unexpected requests: %v", sizes)
	}
	for i := range want {
		if sizes[i] != want[i] {
			t.Fatalf("unexpected request coverage: %v", sizes)
		}
	}
}

func TestDramaBibleDatabaseFailureKeepsPaidResult(t *testing.T) {
	svc, upstream := newDramaTestService(t)
	projectID := createTestDramaWithMedia(t, svc, DramaReviewAuto, DramaMediaManual).Project.ID
	runDramaTicks(t, svc, projectID, 1)
	job, err := svc.repo.LatestDramaJob(projectID, model.DramaJobBible, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := upstream.db.Exec(`CREATE TRIGGER reject_bible_progress BEFORE UPDATE OF stage ON drama_productions
		WHEN NEW.stage <> OLD.stage BEGIN SELECT RAISE(ABORT, 'fixture write failure'); END`).Error; err != nil {
		t.Fatal(err)
	}
	runDramaTicks(t, svc, projectID, 1)
	deferred, err := svc.repo.DramaJob(projectID, job.ID)
	if err != nil || deferred.Status != model.DramaJobRunning || deferred.TaskID != job.TaskID {
		t.Fatalf("write failure must leave the original task available: %+v %v", deferred, err)
	}
	casts, err := svc.repo.DramaCasts(projectID)
	if err != nil || len(casts) != 0 {
		t.Fatalf("partial writes must roll back: %+v %v", casts, err)
	}
	if err := upstream.db.Exec(`DROP TRIGGER reject_bible_progress`).Error; err != nil {
		t.Fatal(err)
	}
	runDramaTicks(t, svc, projectID, 1)
	saved, err := svc.repo.DramaJob(projectID, job.ID)
	if err != nil || saved.Status != model.DramaJobSucceeded || saved.TaskID != job.TaskID || upstream.byKind["bible"] != 1 {
		t.Fatalf("database recovery must reuse the original response: %+v %v", saved, err)
	}
}

func TestRefreshDramaJobTextModelUpdatesExplicitRewriteModel(t *testing.T) {
	oldChoice := DramaModelChoice{ChannelID: "old-channel", ModelKey: "old-model"}
	newChoice := DramaModelChoice{ChannelID: "new-channel", ModelKey: "new-model"}
	payload, err := json.Marshal(dramaRevisionPayload{Rewrite: &dramaRewriteSteps{Script: &DramaRewriteStep{Model: oldChoice}}})
	if err != nil {
		t.Fatal(err)
	}
	job := model.DramaJob{Kind: model.DramaJobScript, PayloadJSON: string(payload)}
	updated, changed, err := refreshDramaJobTextModel(job, newChoice)
	if err != nil || !changed {
		t.Fatalf("rewrite payload was not refreshed: changed=%v err=%v", changed, err)
	}
	var decoded dramaRevisionPayload
	if err := json.Unmarshal([]byte(updated), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Rewrite == nil || decoded.Rewrite.Script == nil || decoded.Rewrite.Script.Model != newChoice || strings.Contains(updated, "old-model") {
		t.Fatalf("stale rewrite model remained: %s", updated)
	}
}

func TestDramaBibleRecoveryReusesOriginalTaskOnRetry(t *testing.T) {
	svc, fake := newDramaTestService(t)
	summary := createTestDramaWithMedia(t, svc, DramaReviewAuto, DramaMediaManual)
	projectID := summary.Project.ID
	raw, err := json.Marshal(map[string]string{"mode": "text", "text": `{"characters":[{"name":"甲","appearance":"白衣","looks":[]}],"name":"乙","appearance":"红衣","looks":[]}],"props":[],"scenes":[]}`})
	if err != nil {
		t.Fatal(err)
	}
	task := model.Task{ID: newID(), UserID: "usr-drama", ProjectID: projectID, Type: "canvas_text", Status: model.TaskStatusSucceeded, ResultJSON: string(raw)}
	job := model.DramaJob{ID: newID(), ProjectID: projectID, Kind: model.DramaJobBible, Status: model.DramaJobFailed, TaskID: task.ID, Error: "作品圣经解析失败"}
	if err := fake.db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	if err := fake.db.Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.UpdateDramaProduction(projectID, map[string]any{"status": model.DramaStatusPaused, "pause_reason": job.Error}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RetryFailedDrama("someone", projectID, "all"); err == nil {
		t.Fatal("retry must still enforce project ownership")
	}
	if _, err := svc.RetryFailedDrama("usr-drama", projectID, "all"); err != nil {
		t.Fatal(err)
	}
	runDramaTicks(t, svc, projectID, 2)
	var saved model.DramaJob
	if err := fake.db.First(&saved, "id = ?", job.ID).Error; err != nil {
		t.Fatal(err)
	}
	if saved.Status != model.DramaJobSucceeded || saved.TaskID != task.ID || fake.byKind["bible"] != 0 {
		t.Fatalf("retry must re-apply the paid result without generating another bible: %+v %v", saved, fake.byKind)
	}
	storedTask, err := svc.repo.Task(task.ID)
	if err != nil || storedTask.ResultJSON != string(raw) {
		t.Fatalf("original task result must remain intact: %v", err)
	}
	casts, err := svc.repo.DramaCasts(projectID)
	if err != nil || len(casts) != 2 || casts[0].Name != "甲" || casts[1].Name != "乙" {
		t.Fatalf("all recovered characters must be persisted: %+v %v", casts, err)
	}
}

func TestDramaBibleRecoveryRegeneratesWhenModelChanged(t *testing.T) {
	svc, fake := newDramaTestService(t)
	summary := createTestDramaWithMedia(t, svc, DramaReviewAuto, DramaMediaManual)
	projectID := summary.Project.ID
	raw, err := json.Marshal(map[string]string{"mode": "text", "text": `{"characters":[{"name":"甲","appearance":"白衣","looks":[]}],"props":[],"scenes":[]}`})
	if err != nil {
		t.Fatal(err)
	}
	task := model.Task{ID: newID(), UserID: "usr-drama", ProjectID: projectID, Type: "canvas_text", Model: "old-text", Status: model.TaskStatusSucceeded, ResultJSON: string(raw)}
	job := model.DramaJob{ID: newID(), ProjectID: projectID, Kind: model.DramaJobBible, Status: model.DramaJobFailed, TaskID: task.ID, Error: "作品圣经解析失败"}
	if err := fake.db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	if err := fake.db.Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.UpdateDramaProduction(projectID, map[string]any{"status": model.DramaStatusPaused, "pause_reason": job.Error}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RetryFailedDrama("usr-drama", projectID, "all"); err != nil {
		t.Fatal(err)
	}
	runDramaTicks(t, svc, projectID, 2)
	var saved model.DramaJob
	if err := fake.db.First(&saved, "id = ?", job.ID).Error; err != nil {
		t.Fatal(err)
	}
	if fake.byKind["bible"] != 1 || saved.Status != model.DramaJobSucceeded || saved.TaskID == task.ID {
		t.Fatalf("model change must submit a fresh bible task: %+v %v", saved, fake.byKind)
	}
	storedTask, err := svc.repo.Task(task.ID)
	if err != nil || storedTask.ResultJSON != string(raw) {
		t.Fatalf("original task result must remain intact: %v", err)
	}
}

func TestDramaTextTaskUsesChoiceAcceptsHistoricalChannelPrefix(t *testing.T) {
	task := &model.Task{Model: "CHANNEL_000015::deepseek-v4.1-flash"}
	choice := DramaModelChoice{ChannelID: "CHANNEL_000015", ModelKey: "deepseek-v4.1-flash"}
	if !dramaTextTaskUsesChoice(task, choice) {
		t.Fatal("historical channel-prefixed model should match the current channel model choice")
	}
	otherChannel := DramaModelChoice{ChannelID: "CHANNEL_000016", ModelKey: "deepseek-v4.1-flash"}
	if dramaTextTaskUsesChoice(task, otherChannel) {
		t.Fatal("a channel-prefixed historical model must not match a different channel")
	}
}
