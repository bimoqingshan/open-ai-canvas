package app

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
)

func dramaRecoveryFixture(t *testing.T, kind string) (*Service, *gorm.DB, *model.DramaJob, *model.Task) {
	t.Helper()
	s, db, _, _ := creationTestService(t)
	cfg := DramaSettings{Models: DramaModels{Text: DramaModelChoice{ChannelID: "channel", ModelKey: "text-test"}, Image: DramaModelChoice{ChannelID: "channel", ModelKey: "wrong-ratio"}}, MediaRetries: 3, AutoFallbackModel: true, EpisodeMode: DramaEpisodeModeAuto}
	settings, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	project := &model.Project{ID: "project", UserID: "user", Name: "渡口", Status: model.ProjectStatusActive}
	row := &model.DramaProduction{ProjectID: project.ID, UserID: project.UserID, Status: model.DramaStatusPaused, Stage: model.DramaStageProduce, SettingsJSON: string(settings), BudgetMicrocredits: 1000}
	job := &model.DramaJob{ID: "failed-job", ProjectID: project.ID, Kind: kind, Status: model.DramaJobFailed, Error: "原始结果格式异常", Attempt: 1, PayloadJSON: encodeDramaRevision(1)}
	task := &model.Task{ID: "original", UserID: project.UserID, ProjectID: project.ID, Status: model.TaskStatusSucceeded, Type: "canvas_text", Operation: "text", Model: "text-test"}
	run := dramaRun{project: project, settings: parseDramaSettings(string(settings))}
	rows := []any{project, row}
	chapter := &model.ProjectUnit{ID: "chapter", ProjectID: project.ID, Kind: model.ProjectUnitKindChapter, Status: model.ProjectUnitStatusReady, Title: "渡口", SourceText: "她等在码头。"}
	rows = append(rows, chapter)
	if kind == model.DramaJobCastImage {
		job.CastID = "cast"
		cast := &model.DramaCast{ID: job.CastID, ProjectID: project.ID, Revision: 1, Kind: "scene", Name: "渡口", Appearance: "细雨中的渡口", ImageStatus: model.DramaMediaFailed}
		task.Type, task.Operation, task.Model, task.Prompt = "canvas_image", "text_to_image", "wrong-ratio", "细雨中的渡口，无人。"
		resource := &model.Resource{ID: "bad-ratio", UserID: project.UserID, Status: model.ResourceStatusReady, Kind: "image", Width: 1024, Height: 1024, MimeType: "image/png", Size: 1}
		take := &model.DramaTake{ID: "old-take", ProjectID: project.ID, OwnerID: cast.ID, Kind: "cast", TaskID: task.ID, ResourceID: resource.ID}
		profile := DefaultModelCapabilityConfigForModel(string(model.ChannelInterfaceOpenAIImage), "gpt-image-2")
		profile.Image.Size = ImageSizeConfig{Parameter: "aspect_ratio", Values: []string{"16:9"}, Default: "16:9", Presets: []ImageSizePreset{{Tier: "1k", Ratio: "16:9", Size: "1424x800", Width: 1424, Height: 800}}}
		profile.Image.Quality = ImageQualityConfig{Supported: false, Default: "auto"}
		profile.Image.Resolution = ImageResolutionConfig{Supported: false, Default: "auto"}
		profile.Image.Parameters = nil
		alternate := &model.ChannelModel{ID: "img", ChannelID: "channel", ModelKey: "gpt-image-2", DisplayName: "横图模型", Capability: "image", Protocol: model.ChannelInterfaceOpenAIImage, CapabilityConfigJSON: mustEncodeModelCapabilityConfig(t, profile), BillingMode: "fixed_request", UnitPriceMicrocredits: 75, PriceConfigured: true, Enabled: true}
		tier := &model.ChannelModelPriceTier{ID: "img-price", ChannelModelID: alternate.ID, SelectorKey: "{}", SelectorJSON: "{}", BillingMode: "fixed_request", UnitPriceMicrocredits: 75, PriceConfigured: true, Enabled: true}
		rows = append(rows, cast, resource, take, alternate, tier)
		task.ResultJSON = `{"mode":"image","images":[{"resourceId":"bad-ratio"}]}`
	} else {
		switch kind {
		case model.DramaJobScript:
			job.EpisodeID = "episode"
			episode := &model.DramaEpisode{ID: job.EpisodeID, ProjectID: job.ProjectID, ChapterIDsJSON: encodeStringList([]string{chapter.ID}), Stage: model.DramaEpisodeScript, Error: job.Error, Revision: 1, SourceFormat: model.DramaSourceNovel}
			rows = append(rows, episode)
		case model.DramaJobPlan:
			job.PayloadJSON = `{"start":0,"end":1,"invalidOutput":"分集解析失败"}`
		case model.DramaJobBible:
			row.Stage = model.DramaStageBible
			job.PayloadJSON = `{"ranges":[{"chapterId":"chapter","start":0,"end":5000}]}`
		case model.DramaJobCastExtract:
			job.EpisodeID = "episode"
			job.CastID = "late"
			job.PayloadJSON = `{"castIds":["late"]}`
			rows = append(rows, &model.DramaCast{ID: job.CastID, ProjectID: job.ProjectID, Kind: "scene", Name: "渡口"}, &model.DramaEpisode{ID: job.EpisodeID, ProjectID: job.ProjectID, ChapterIDsJSON: encodeStringList([]string{chapter.ID}), Stage: model.DramaEpisodePrompts, Revision: 1})
		}
		text, err := json.Marshal(map[string]string{"text": `{"broken":"` + strings.Repeat("她等在码头。", 14)})
		if err != nil {
			t.Fatal(err)
		}
		task.ResultJSON = string(text)
	}
	metadata := run.metadata(job)
	if kind == model.DramaJobCastImage {
		metadata["assetRatio"] = "16:9"
	}
	input, err := json.Marshal(map[string]any{"metadata": metadata, "config": map[string]string{"channelId": "channel", "channelModelKey": task.Model}})
	if err != nil {
		t.Fatal(err)
	}
	task.InputJSON = string(input)
	if kind != model.DramaJobScript {
		job.TaskID = task.ID
	}
	recordDramaAttempt(job, task.ID, string(task.Status), "", 20)
	for _, v := range append(rows, task, job) {
		if err := db.Create(v).Error; err != nil {
			t.Fatal(err)
		}
	}
	return s, db, job, task
}

func TestDramaJobRecoveryAppliesResultOnceWhilePaused(t *testing.T) {
	for _, kind := range []string{model.DramaJobPlan, model.DramaJobCastImage} {
		t.Run(kind, func(t *testing.T) {
			svc, db, job, source := dramaRecoveryFixture(t, kind)
			action := dramaRepairJSON
			if kind == model.DramaJobCastImage {
				action = dramaRedrawImage
			}
			req := dramaRecoveryConfirmation(t, svc, job, action)
			submitted, err := svc.RecoverDramaJob("user", job.ProjectID, job.ID, req)
			if err != nil {
				t.Fatal(err)
			}
			task, err := svc.repo.Task(submitted.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			var result string
			if kind == model.DramaJobCastImage {
				if err := db.Create(&model.Resource{ID: "corrected", UserID: "user", Kind: "image", Status: model.ResourceStatusReady, Width: 1424, Height: 800, Size: 1, MimeType: "image/png", ObjectKey: "fixed.png"}).Error; err != nil {
					t.Fatal(err)
				}
				result = `{"mode":"image","images":[{"resourceId":"corrected"}]}`
			} else {
				var input canvasGenerationInput
				if err := json.Unmarshal([]byte(task.InputJSON), &input); err != nil || input.TextOptions.ResponseFormat != "json_object" {
					t.Fatalf("JSON recovery request lost its output format: %+v, %v", input.TextOptions, err)
				}
				text, err := json.Marshal(map[string]string{"text": `{"episodes":[{"chapters":[1],"title":"旧码头","synopsis":"她在等船。"}]}`})
				if err != nil {
					t.Fatal(err)
				}
				result = string(text)
			}
			if err := db.Model(task).Updates(map[string]any{"status": model.TaskStatusSucceeded, "result_json": result}).Error; err != nil {
				t.Fatal(err)
			}
			if err := svc.repo.SettleBillingOrder(task.BillingOrderID, "ok"); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				if err := svc.tickDrama(&model.DramaProduction{ProjectID: job.ProjectID}); err != nil {
					t.Fatal(err)
				}
			}
			detail, err := svc.DramaJobDetail("user", job.ProjectID, job.ID)
			if err != nil || detail.Job.Status != model.DramaJobSucceeded || detail.Recovery != nil || len(detail.Attempts) != 2 || detail.Attempts[0].CostMicrocredits <= 0 || detail.Attempts[1].TaskID != source.ID {
				t.Fatalf("applied result %+v, %v", detail, err)
			}
			p, err := svc.repo.DramaProduction(job.ProjectID)
			if err != nil || p.Status != model.DramaStatusPaused || p.SpentMicrocredits != detail.Attempts[0].CostMicrocredits {
				t.Fatalf("double settlement: %+v, %v", p, err)
			}
			if kind == model.DramaJobCastImage {
				cast, err := svc.repo.DramaCast(job.ProjectID, job.CastID)
				if err != nil || cast.ImageStatus != model.DramaMediaReady || cast.ImageResourceID != "corrected" {
					t.Fatalf("cast %+v, %v", cast, err)
				}
				var takes []model.DramaTake
				if err := db.Where("owner_id = ?", cast.ID).Order("created_at").Find(&takes).Error; err != nil || len(takes) != 2 || takes[0].ResourceID != "bad-ratio" || takes[1].ResourceID != "corrected" {
					t.Fatalf("takes %+v, %v", takes, err)
				}
			} else {
				episodes, err := svc.repo.DramaEpisodes(job.ProjectID)
				if err != nil || len(episodes) != 1 || episodes[0].Title != "旧码头" {
					t.Fatalf("episodes %+v, %v", episodes, err)
				}
			}
		})
	}
}

func TestDramaJobRecoveryDoesNotRepeatAfterFailure(t *testing.T) {
	for _, kind := range []string{model.DramaJobBible, model.DramaJobScript, model.DramaJobCastImage} {
		t.Run(kind, func(t *testing.T) {
			svc, db, job, source := dramaRecoveryFixture(t, kind)
			action := dramaRepairJSON
			if kind == model.DramaJobCastImage {
				action = dramaRedrawImage
			}
			req := dramaRecoveryConfirmation(t, svc, job, action)
			submitted, err := svc.RecoverDramaJob("user", job.ProjectID, job.ID, req)
			if err != nil {
				t.Fatal(err)
			}
			task, err := svc.repo.Task(submitted.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			if kind == model.DramaJobCastImage {
				if err := db.Model(task).Updates(map[string]any{"status": model.TaskStatusFailed, "error": "上游超时"}).Error; err != nil {
					t.Fatal(err)
				}
				if err := svc.repo.RefundBillingOrder(task.BillingOrderID, "上游超时"); err != nil {
					t.Fatal(err)
				}
				if err := db.Create(&model.ApiCallLog{ID: "timeout", TaskID: task.ID, RequestKind: "create", Status: model.ApiCallStatusFailed, StatusCode: 503}).Error; err != nil {
					t.Fatal(err)
				}
			} else {
				if err := db.Model(task).Updates(map[string]any{"status": model.TaskStatusSucceeded, "result_json": source.ResultJSON}).Error; err != nil {
					t.Fatal(err)
				}
				if err := svc.repo.SettleBillingOrder(task.BillingOrderID, "ok"); err != nil {
					t.Fatal(err)
				}
			}
			project, production, err := svc.dramaForUser("user", job.ProjectID)
			if err != nil {
				t.Fatal(err)
			}
			production.Status = model.DramaStatusRunning
			run := dramaRun{s: svc, project: project, production: production, settings: parseDramaSettings(production.SettingsJSON)}
			if err := run.syncJobs(); err != nil {
				t.Fatal(err)
			}
			detail, err := svc.DramaJobDetail("user", job.ProjectID, job.ID)
			if err != nil || detail.Job.Status != model.DramaJobFailed || detail.Recovery != nil || len(detail.Attempts) != 2 || detail.Job.NextRetryAt != nil {
				t.Fatalf("recovery requeued: %+v, %v", detail, err)
			}
			var count int64
			if err := db.Model(&model.BillingOrder{}).Count(&count).Error; err != nil || count != 1 {
				t.Fatalf("orders %d, %v", count, err)
			}
		})
	}
}

func TestDramaJobRecoveryConcurrentConfirmationCommitsOnce(t *testing.T) {
	svc, db, job, _ := dramaRecoveryFixture(t, model.DramaJobScript)
	req := dramaRecoveryConfirmation(t, svc, job, dramaRepairJSON)
	start := make(chan struct{})
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			_, err := svc.RecoverDramaJob("user", job.ProjectID, job.ID, req)
			results <- err
		}()
	}
	close(start)
	var succeeded, conflicts int
	for i := 0; i < 2; i++ {
		err := <-results
		var conflict *AppError
		if err == nil {
			succeeded++
		} else if errors.As(err, &conflict) && conflict.Status == 409 {
			conflicts++
		} else {
			t.Errorf("unexpected result: %v", err)
		}
	}
	var orders int64
	if err := db.Model(&model.BillingOrder{}).Count(&orders).Error; err != nil || orders != 1 || succeeded != 1 || conflicts != 1 {
		t.Fatalf("successes %d, conflicts %d, orders %d: %v", succeeded, conflicts, orders, err)
	}
}

func dramaRecoveryConfirmation(t *testing.T, s *Service, job *model.DramaJob, action string) RecoverDramaJobRequest {
	t.Helper()
	detail, err := s.DramaJobDetail("user", job.ProjectID, job.ID)
	offer := detail.Recovery
	if err != nil || offer == nil || offer.Action != action || offer.SourceTaskID != "original" || offer.Token == "" || offer.ModelLabel == "" {
		t.Fatalf("expected %s, offer=%+v, err=%v", action, offer, err)
	}
	expected := int64(100)
	if action == dramaRedrawImage {
		expected = 75
	}
	if offer.ReservedMicrocredits != expected {
		t.Fatalf("reservation %d, want %d", offer.ReservedMicrocredits, expected)
	}
	return RecoverDramaJobRequest{Action: offer.Action, SourceTaskID: offer.SourceTaskID, Token: offer.Token, ConfirmCharge: true}
}

func TestDramaJobRecoveryRequiresConfirmationAndChargesOnce(t *testing.T) {
	for _, kind := range []string{model.DramaJobScript, model.DramaJobBible, model.DramaJobPlan, model.DramaJobCastExtract, model.DramaJobCastImage} {
		t.Run(kind, func(t *testing.T) {
			s, db, job, source := dramaRecoveryFixture(t, kind)
			action := dramaRepairJSON
			if kind == model.DramaJobCastImage {
				action = dramaRedrawImage
			}
			req := dramaRecoveryConfirmation(t, s, job, action)
			recoverJob := func() (DramaJobView, error) { return s.RecoverDramaJob("user", job.ProjectID, job.ID, req) }
			req.ConfirmCharge = false
			if _, err := recoverJob(); err == nil {
				t.Fatal("submitted without consent")
			}
			req.ConfirmCharge = true
			submitted, err := recoverJob()
			if err != nil || submitted.TaskID == "" || submitted.Status != model.DramaJobRunning || submitted.ID != job.ID {
				t.Fatalf("recovery failed: %+v, %v", submitted, err)
			}
			var conflict *AppError
			if _, err := recoverJob(); !errors.As(err, &conflict) || conflict.Status != 409 {
				t.Fatalf("duplicate did not conflict: %v", err)
			}
			var count int64
			if err := db.Model(&model.BillingOrder{}).Count(&count).Error; err != nil || count != 1 {
				t.Fatalf("orders=%d, %v", count, err)
			}
			stored, err := s.repo.Task(source.ID)
			if err != nil || stored.ResultJSON != source.ResultJSON {
				t.Fatalf("lost original: %+v, %v", stored, err)
			}
			task, err := s.repo.Task(submitted.TaskID)
			if err != nil || !isDramaRecoveryTask(task) || !dramaTaskMatchesJob(task, job) || task.BillingOrderID == "" {
				t.Fatalf("task missing %v or untracked", err)
			}
			if kind == model.DramaJobCastImage {
				if task.Model != "gpt-image-2" || task.Prompt != source.Prompt || !strings.Contains(task.InputJSON, "16:9") {
					t.Fatalf("redraw request: %s %s", task.Model, task.InputJSON)
				}
				cast, err := s.repo.DramaCast(job.ProjectID, job.CastID)
				if err != nil || cast.ImageStatus != model.DramaMediaRunning {
					t.Fatalf("cast = %+v, %v", cast, err)
				}
			} else if !strings.Contains(task.Prompt, strings.Repeat("她等在码头。", 14)) {
				t.Fatal("original text was lost")
			}
			p, err := s.repo.DramaProduction(job.ProjectID)
			if err != nil || p.Status != model.DramaStatusPaused {
				t.Fatalf("resumed other work: %+v, %v", p, err)
			}
			detail, err := s.DramaJobDetail("user", job.ProjectID, job.ID)
			if err != nil || len(detail.Attempts) != 2 || detail.Attempts[1].TaskID != source.ID || detail.Attempts[1].CostMicrocredits != 20 || detail.Recovery != nil {
				t.Fatalf("history: %+v, %v", detail, err)
			}
		})
	}
}

func TestDramaJobRecoveryRequotesWhenBillingChanges(t *testing.T) {
	svc, db, job, _ := dramaRecoveryFixture(t, model.DramaJobScript)
	req := dramaRecoveryConfirmation(t, svc, job, dramaRepairJSON)
	features := defaultFeatureAvailability()
	features.CreditsEnabled = false
	if _, err := svc.UpdateFeatureAvailability(&model.User{ID: "admin", Role: model.UserRoleAdmin}, features); err != nil {
		t.Fatal(err)
	}
	detail, err := svc.DramaJobDetail("user", job.ProjectID, job.ID)
	if err != nil || detail.Recovery == nil || detail.Recovery.ReservedMicrocredits != 0 || detail.Recovery.Token == req.Token {
		t.Fatalf("offer after pricing change: %+v, %v", detail.Recovery, err)
	}
	var conflict *AppError
	if _, err := svc.RecoverDramaJob("user", job.ProjectID, job.ID, req); !errors.As(err, &conflict) || conflict.Status != 409 {
		t.Fatalf("old quote accepted: %v", err)
	}
	req.Token = detail.Recovery.Token
	if _, err := svc.RecoverDramaJob("user", job.ProjectID, job.ID, req); err != nil {
		t.Fatal(err)
	}
	var orders int64
	if err := db.Model(&model.BillingOrder{}).Count(&orders).Error; err != nil || orders != 0 {
		t.Fatalf("unexpected orders=%d, %v", orders, err)
	}
}

func TestDramaJobRecoveryRejectsUnusableImageCandidate(t *testing.T) {
	svc, db, job, _ := dramaRecoveryFixture(t, model.DramaJobCastImage)
	profile := DefaultModelCapabilityConfigForModel(string(model.ChannelInterfaceOpenAIImage), "gpt-image-2")
	// 本协议必须把画幅映射成具体像素，只有比例枚举无法提交。
	profile.Image.Size = ImageSizeConfig{Parameter: "aspect_ratio", Values: []string{"16:9"}, Default: "16:9"}
	if err := db.Model(&model.ChannelModel{}).Where("id = ?", "img").Update("capability_config_json", mustEncodeModelCapabilityConfig(t, profile)).Error; err != nil {
		t.Fatal(err)
	}
	svc.invalidateSystemCatalog()
	detail, err := svc.DramaJobDetail("user", job.ProjectID, job.ID)
	if err != nil || detail.Recovery != nil {
		t.Fatalf("unusable model offered: %+v, %v", detail.Recovery, err)
	}
}

func TestDramaJobRecoveryRejectsStaleOrOverBudget(t *testing.T) {
	for _, target := range []string{"budget", "chapter", "episode", "cast", "token", "model", "valid-output", "unsettled"} {
		t.Run(target, func(t *testing.T) {
			kind, action := model.DramaJobScript, dramaRepairJSON
			if target == "cast" {
				kind, action = model.DramaJobCastImage, dramaRedrawImage
			}
			svc, db, job, task := dramaRecoveryFixture(t, kind)
			req := dramaRecoveryConfirmation(t, svc, job, action)
			var err error
			switch target {
			case "budget":
				err = db.Model(&model.DramaProduction{}).Where("project_id = ?", job.ProjectID).Update("budget_microcredits", 20).Error
			case "chapter":
				err = db.Model(&model.ProjectUnit{}).Where("project_id = ?", job.ProjectID).Update("updated_at", time.Now().Add(time.Second)).Error
			case "episode":
				err = db.Model(&model.DramaEpisode{}).Where("id = ?", job.EpisodeID).Update("revision", 2).Error
			case "cast":
				err = db.Model(&model.DramaCast{}).Where("id = ?", job.CastID).Update("locked", true).Error
			case "token":
				req.Token += "changed"
			case "model":
				err = db.Model(&model.ChannelModel{}).Where("id = ?", "cm").Update("enabled", false).Error
				svc.invalidateSystemCatalog()
			case "valid-output":
				data, encodeErr := json.Marshal(map[string]string{"text": `{"shots":[{"action":"` + strings.Repeat("她来到码头。", 14) + `"}]}`})
				if encodeErr != nil {
					t.Fatal(encodeErr)
				}
				err = db.Model(&model.Task{}).Where("id = ?", task.ID).Update("result_json", string(data)).Error
			case "unsettled":
				err = db.Model(&model.Task{}).Where("id = ?", task.ID).Update("billing_order_id", "missing").Error
			}
			if err != nil {
				t.Fatal(err)
			}
			_, err = svc.RecoverDramaJob("user", job.ProjectID, job.ID, req)
			var appErr *AppError
			if !errors.As(err, &appErr) || target == "budget" && appErr.Status != 400 || target != "budget" && appErr.Status != 409 {
				t.Fatalf("got %v", err)
			}
			var count int64
			if err := db.Model(&model.BillingOrder{}).Count(&count).Error; err != nil || count != 0 {
				t.Fatalf("orders=%d, %v", count, err)
			}
			if err := db.Model(&model.Task{}).Count(&count).Error; err != nil || count != 1 {
				t.Fatalf("tasks=%d, %v", count, err)
			}
		})
	}
}
