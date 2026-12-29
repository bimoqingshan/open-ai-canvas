package app

import (
	"encoding/json"
	"testing"

	"yingce/backend/internal/model"
)

func TestDramaFallbackKeepsVideoRequestAndContinuity(t *testing.T) {
	s, db, _, _ := creationTestService(t)
	run := &dramaRun{s: s, project: &model.Project{ID: "project", UserID: "user"}}
	run.settings.AutoFallbackModel = true
	run.settings.AspectRatio = "9:16"
	upstream := &fakeDramaBackend{t: t, db: db, byKind: map[string]int{}}
	s.dramaTaskHook = upstream.submit
	job := &model.DramaJob{ID: newID(), Kind: model.DramaJobSegmentVideo, ProjectID: run.project.ID, AutoRetry: 2}
	for _, id := range []string{"a", "b"} {
		if err := db.Create(&model.ApiCallLog{ID: id, TaskID: id, RequestKind: "create", Status: model.ApiCallStatusFailed, StatusCode: 503}).Error; err != nil {
			t.Fatal(err)
		}
		recordDramaAttempt(job, id, string(model.TaskStatusFailed), "服务故障", 0)
	}
	add := func(key string, video VideoCapabilityConfig) {
		video.Resolutions, video.DefaultResolution = []string{"720p"}, "720p"
		seedCLIVideoModel(t, db, key, key, video.Operations, video.DefaultOperation)
		raw, err := json.Marshal(&ModelCapabilityConfig{Version: 1, Video: &video})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&model.ChannelModel{}).Where("id = ?", key).Update("capability_config_json", string(raw)).Error; err != nil {
			t.Fatal(err)
		}
		s.invalidateSystemCatalog()
	}
	check := func(want string) {
		t.Helper()
		config := map[string]any{"videoSeconds": "5", "size": "9:16", "videoGenerateAudio": "true"}
		input := map[string]any{"config": config, "metadata": run.metadata(job), "referenceImages": []any{map[string]any{"storageKey": "resource:frame"}}}
		_, err := run.createTaskWith(job, DramaModelChoice{ChannelID: "channel", ModelKey: "primary"}, "video", "image_to_video", "续接上段", input)
		if err != nil {
			t.Fatal(err)
		}
		got := upstream.requests[len(upstream.requests)-1]
		if got.Model != want || got.Operation != "image_to_video" || config["videoSeconds"] != "5" || len(got.Input["referenceImages"].([]any)) != 1 {
			options, unavailable, listErr := s.dramaModelOptions("user", "video")
			intent := ModelRequestIntentFromTaskInput(input, "canvas_video", got.Operation)
			quote, quoteErr := s.QuoteChannelModel("user", ChannelModelQuoteRequest{ChannelID: "channel", ModelKey: want, Intent: intent})
			t.Fatalf("selected %s (%s), want %s. options=%+v unavailable=%+v listErr=%v intent=%+v quote=%+v err=%v", got.Model, got.Operation, want, options, unavailable, listErr, intent, quote, quoteErr)
		}
	}
	add("primary", dramaVideoFixture())
	horizontal := dramaVideoFixture()
	horizontal.Ratios, horizontal.DefaultRatio = []string{"16:9"}, "16:9"
	add("horizontal", horizontal)
	textOnly := dramaVideoFixture()
	textOnly.Operations, textOnly.DefaultOperation = []string{"text_to_video"}, "text_to_video"
	add("text-only", textOnly)
	check("primary")
	add("alternate", dramaVideoFixture())
	check("alternate")
}

func TestDramaFallbackUsesPricedPermittedChoiceAfterTwoFailures(t *testing.T) {
	s, db, _, _ := creationTestService(t)
	primary := DramaModelChoice{ChannelID: "channel", ModelKey: "text-test"}
	run := &dramaRun{s: s, project: &model.Project{ID: "project", UserID: "user"}, settings: DramaSettings{MediaRetries: 3}}
	job := &model.DramaJob{ID: newID(), Kind: model.DramaJobScript, ProjectID: run.project.ID, EpisodeID: "episode", Status: model.DramaJobRunning, PayloadJSON: encodeDramaRevision(1)}
	if err := db.Create(job).Error; err != nil {
		t.Fatal(err)
	}
	upstream := &fakeDramaBackend{t: t, db: db, byKind: map[string]int{}}
	s.dramaTaskHook = upstream.submit
	check := func(want string) {
		t.Helper()
		_, err := run.createTaskWith(job, primary, "text", "text", "保留剧本", run.textInput(job, "剧本", DramaStepScript))
		if err != nil {
			t.Fatal(err)
		}
		req := upstream.requests[len(upstream.requests)-1]
		if req.Model != want || req.Input["config"].(map[string]any)["model"] != want || req.Prompt != "保留剧本" {
			t.Fatalf("selected %q want %q", req.Model, want)
		}
	}
	addChoice := func(key string, cost int64, enabled bool) {
		cfg := mustEncodeModelCapabilityConfig(t, DefaultModelCapabilityConfigForModel(string(model.ChannelInterfaceChatCompletion), key))
		if err := db.Create(&model.ChannelModel{ID: key, ChannelID: "channel", ModelKey: key, Capability: "text", Protocol: model.ChannelInterfaceChatCompletion, CapabilityConfigJSON: cfg, BillingMode: "fixed_request", UnitPriceMicrocredits: cost, PriceConfigured: true, Enabled: enabled}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.ChannelModelPriceTier{ID: key, ChannelModelID: key, SelectorKey: "{}", SelectorJSON: "{}", BillingMode: "fixed_request", UnitPriceMicrocredits: cost, PriceConfigured: true, Enabled: true}).Error; err != nil {
			t.Fatal(err)
		}
	}
	addChoice("expensive", 200, true)
	addChoice("disabled", 20, false)
	for _, id := range []string{"one", "two"} {
		metadata, _ := json.Marshal(map[string]any{"metadata": run.metadata(job)})
		task := &model.Task{ID: id, ProjectID: job.ProjectID, UserID: run.project.UserID, Type: "canvas_text", InputJSON: string(metadata), Status: model.TaskStatusFailed}
		if err := db.Create(&model.ApiCallLog{ID: id, TaskID: id, RequestKind: "create", Status: model.ApiCallStatusFailed, StatusCode: 429, ErrorCode: "rate_limit"}).Error; err != nil {
			t.Fatal(err)
		}
		job.TaskID, job.Status = id, model.DramaJobRunning
		recordDramaAttempt(job, id, string(task.Status), "上游限流", 0)
		if err := db.Save(job).Error; err != nil {
			t.Fatal(err)
		}
		if retried, err := run.scheduleDramaRetry(job, task); err != nil || retried {
			t.Fatalf("default must not retry text: %v %v", retried, err)
		}
		run.settings.AutoFallbackModel = true
		if retried, err := run.scheduleDramaRetry(job, task); err != nil || !retried {
			t.Fatalf("transient: %v %v", retried, err)
		}
		check(primary.ModelKey)
		run.settings.AutoFallbackModel = false
	}
	addChoice("alternate", 90, true)
	s.invalidateSystemCatalog()
	check(primary.ModelKey)
	run.settings.AutoFallbackModel = true
	check("alternate")
	if err := db.Model(&model.ApiCallLog{}).Where("id = ?", "two").Updates(map[string]any{"status_code": 400, "error_code": "content_policy"}).Error; err != nil {
		t.Fatal(err)
	}
	check(primary.ModelKey)
}
