package app

import (
	"encoding/json"
	"testing"
	"time"

	"yingce/backend/internal/model"

	"gorm.io/gorm"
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
	run.settings.FallbackModels.Video = DramaModelChoice{ChannelID: "channel", ModelKey: "horizontal"}
	if err := s.validateDramaModelOverrides("user", run.settings); err == nil {
		t.Fatal("cannot save a horizontal-only video fallback for a portrait work")
	}
	check("primary")
	add("alternate", dramaVideoFixture())
	check("alternate")
	add("preferred", dramaVideoFixture())
	run.settings.FallbackModels.Video.ModelKey = "preferred"
	if err := s.validateDramaModelOverrides("user", run.settings); err != nil {
		t.Fatal(err)
	}
	check("preferred")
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
	for _, key := range []string{"expensive", "disabled", "missing", primary.ModelKey} {
		run.settings.FallbackModels.Text = DramaModelChoice{ChannelID: "channel", ModelKey: key}
		if (key == "disabled" || key == "missing") && s.validateDramaModelOverrides("user", run.settings) == nil {
			t.Fatalf("saved an unavailable model %q", key)
		}
		check("alternate")
	}
	addChoice("preferred", 95, true)
	s.invalidateSystemCatalog()
	run.settings.FallbackModels.Text.ModelKey = "preferred"
	run.settings.AutoFallbackModel = false
	check(primary.ModelKey)
	run.settings.AutoFallbackModel = true
	check("preferred")
	record := func(key string, status model.ApiCallStatus, code int) {
		t.Helper()
		if err := db.Create(&model.ApiCallLog{
			ID: newID(), UserID: run.project.UserID, ChannelID: "channel", Model: key, Capability: "text",
			RequestKind: "create", Status: status, StatusCode: code,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	record("preferred", model.ApiCallStatusFailed, 429)
	record("preferred", model.ApiCallStatusFailed, 503)
	check("preferred")
	record("preferred", model.ApiCallStatusSucceeded, 200)
	record("preferred", model.ApiCallStatusSucceeded, 200)
	record("preferred", model.ApiCallStatusFailed, 408)
	check("alternate")
	for range 3 {
		record("alternate", model.ApiCallStatusFailed, 503)
	}
	check(primary.ModelKey)
	record("preferred", model.ApiCallStatusSucceeded, 200)
	check("preferred")
	if err := db.Model(&model.ApiCallLog{}).Where("id = ?", "two").Updates(map[string]any{"status_code": 400, "error_code": "content_policy"}).Error; err != nil {
		t.Fatal(err)
	}
	check(primary.ModelKey)
}

func TestDramaFallbackHealthScopesRecentCreateResults(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		s, db, _, _ := creationTestService(t)
		checkDramaFallbackHealth(t, s, db)
	})
	t.Run("postgres", func(t *testing.T) {
		_, pg := newProjectNameConflictPostgresService(t)
		s, db, _, _ := creationTestServiceOnDatabase(t, pg)
		checkDramaFallbackHealth(t, s, db)
	})
}

func checkDramaFallbackHealth(t *testing.T, s *Service, db *gorm.DB) {
	t.Helper()
	run := &dramaRun{s: s, project: &model.Project{UserID: "user"}}
	var logs []model.ApiCallLog
	now := time.Now()
	for _, channel := range []string{"a", "b", "c"} {
		task := model.Task{ID: newID(), UserID: "user", LogicalModelID: "logical"}
		if err := db.Create(&task).Error; err != nil {
			t.Fatal(err)
		}
		call := model.ApiCallLog{
			UserID: "user", ChannelID: "a", Model: "same", Capability: "image", RequestKind: "create",
			Status: model.ApiCallStatusFailed, StatusCode: 503, CreatedAt: now.Add(-time.Minute),
		}
		otherUser, poll, text, expired := call, call, call, call
		otherUser.UserID, poll.RequestKind, text.Capability, expired.CreatedAt = "other", "poll", "text", now.Add(-6*time.Minute)
		refused, cancelled := call, call
		refused.ErrorCode, cancelled.ProviderStatus = "content_policy", "cancelled"
		logical, direct := call, call
		logical.TaskID, logical.ChannelID = task.ID, channel
		direct.ChannelID = "unhealthy"
		logs = append(logs, otherUser, poll, text, expired, refused, cancelled, logical, direct)
	}
	for range 51 {
		logs = append(logs, model.ApiCallLog{
			UserID: "user", ChannelID: "a", Model: "popular", Capability: "image",
			RequestKind: "create", Status: model.ApiCallStatusSucceeded, CreatedAt: now,
		})
	}
	for i := range logs {
		logs[i].ID = newID()
	}
	if err := db.CreateInBatches(logs, 10).Error; err != nil {
		t.Fatal(err)
	}
	health, err := run.recentFallbackHealth("image")
	if err != nil {
		t.Fatal(err)
	}
	if len(health) != 3 || !health["l:logical"].unhealthy() || !health["c:unhealthy:same"].unhealthy() || health["c:a:popular"].total != 50 {
		t.Fatalf("unexpected health counts: %+v", health)
	}
}

func TestDramaFallbackPreferredRedrawRequiresFreshConfirmation(t *testing.T) {
	s, db, job, _ := dramaRecoveryFixture(t, model.DramaJobCastImage)
	previous := dramaRecoveryConfirmation(t, s, job, dramaRedrawImage)
	var candidate model.ChannelModel
	if err := db.First(&candidate, "id = ?", "img").Error; err != nil {
		t.Fatal(err)
	}
	candidate.ID, candidate.ModelKey, candidate.DisplayName = "selected-image", "selected-image", "指定画师"
	if err := db.Create(&candidate).Error; err != nil {
		t.Fatal(err)
	}
	tier := model.ChannelModelPriceTier{ID: "selected-price", ChannelModelID: candidate.ID, SelectorKey: "{}", SelectorJSON: "{}", BillingMode: "fixed_request", UnitPriceMicrocredits: 75, PriceConfigured: true, Enabled: true}
	if err := db.Create(&tier).Error; err != nil {
		t.Fatal(err)
	}
	s.invalidateSystemCatalog()
	_, row, err := s.dramaForUser("user", job.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	settings := parseDramaSettings(row.SettingsJSON)
	settings.AutoFallbackModel = false
	settings.FallbackModels.Image = DramaModelChoice{ChannelID: candidate.ChannelID, ModelKey: candidate.ModelKey}
	if err := s.repo.UpdateDramaProduction(job.ProjectID, map[string]any{"settings_json": encodeDramaSettings(settings)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecoverDramaJob("user", job.ProjectID, job.ID, previous); err == nil {
		t.Fatal("an earlier confirmation must not authorize a different model")
	}
	current := dramaRecoveryConfirmation(t, s, job, dramaRedrawImage)
	submitted, err := s.RecoverDramaJob("user", job.ProjectID, job.ID, current)
	if err != nil {
		t.Fatal(err)
	}
	var task model.Task
	if err := db.First(&task, "id = ?", submitted.TaskID).Error; err != nil || task.Model != candidate.ModelKey {
		t.Fatalf("redraw used %q instead of the preferred model: %v", task.Model, err)
	}
}

func TestDramaFallbackSettingsReferences(t *testing.T) {
	for _, bad := range []DramaModelChoice{{ChannelID: "only"}, {ModelKey: "only"}, {LogicalModelID: "logical", ChannelID: "channel", ModelKey: "model"}} {
		if err := (DramaSettings{FallbackModels: DramaFallbackModels{Image: bad}}).validateBatchOptions(); err == nil {
			t.Fatalf("accepted malformed choice %+v", bad)
		}
	}
	cfg := DramaSettings{FallbackModels: DramaFallbackModels{Text: DramaModelChoice{LogicalModelID: "story"}, Image: DramaModelChoice{ChannelID: "channel", ModelKey: "image"}}}
	if err := cfg.validateBatchOptions(); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := parseDramaSettings(string(raw)).FallbackModels; got != cfg.FallbackModels {
		t.Fatalf("lost fallback choices %+v", got)
	}
}
