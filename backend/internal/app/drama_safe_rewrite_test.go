package app

import (
	"encoding/json"
	"strings"
	"testing"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
)

const dramaRewriteTestHeader = "参考图1 仅作为场景附件发送。"

func dramaModerationFixture(t *testing.T, kind string, enabled bool) (*Service, *gorm.DB, *model.DramaJob) {
	t.Helper()
	s, db, job, source := dramaRecoveryFixture(t, model.DramaJobCastImage)
	row, err := s.repo.DramaProduction(job.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	cfg := parseDramaSettings(row.SettingsJSON)
	cfg.SafeRewrite = enabled
	config := map[string]any{"channelId": "channel", "channelModelKey": "gpt-image-2", "size": "1424x800", "count": "1"}
	source.Model = "gpt-image-2"
	if kind == "video" {
		job.Kind, job.CastID, job.EpisodeID, job.ShotID = model.DramaJobSegmentVideo, "", "episode", "segment"
		source.Type, source.Operation, source.Model = "canvas_video", "text_to_video", "seedance-test"
		capability := DefaultModelCapabilityConfigForModel(string(model.ChannelInterfaceVolcengineArkVideo), source.Model)
		for _, item := range []any{
			&model.DramaEpisode{ID: job.EpisodeID, ProjectID: job.ProjectID, Stage: model.DramaEpisodeVideo, Revision: 1},
			&model.DramaSegment{ID: job.ShotID, EpisodeID: job.EpisodeID, ProjectID: job.ProjectID, Revision: 1, VideoStatus: model.DramaMediaFailed, VideoPrompt: source.Prompt, PromptStatus: model.DramaMediaReady},
			&model.ChannelModel{ID: "video", ChannelID: "channel", ModelKey: source.Model, DisplayName: "视频测试", Capability: "video", Protocol: model.ChannelInterfaceVolcengineArkVideo, CapabilityConfigJSON: mustEncodeModelCapabilityConfig(t, capability), BillingMode: "per_second", PriceConfigured: true, Enabled: true},
			&model.ChannelModelPriceTier{ID: "video-tier", ChannelModelID: "video", SelectorKey: "{}", SelectorJSON: "{}", BillingMode: "per_second", UnitPriceMicrocredits: 1, PriceConfigured: true, Enabled: true},
		} {
			if err := db.Create(item).Error; err != nil {
				t.Fatal(err)
			}
		}
		config = map[string]any{"channelId": "channel", "channelModelKey": source.Model, "size": "9:16", "videoSeconds": "5", "videoGenerateAudio": "true"}
		cfg.Models.Video = DramaModelChoice{ChannelID: "channel", ModelKey: source.Model}
	} else {
		if err := db.Model(&model.DramaCast{}).Where("id = ?", job.CastID).Update("kind", kind).Error; err != nil {
			t.Fatal(err)
		}
		cfg.Models.Image = DramaModelChoice{ChannelID: "channel", ModelKey: source.Model}
	}
	run := dramaRun{project: &model.Project{ID: job.ProjectID}, settings: cfg}
	metadata := run.metadata(job)
	if kind == "video" {
		metadata["videoEditOperation"] = source.Operation
		metadata[dramaAttachmentHeaderKey] = dramaRewriteTestHeader
		source.Prompt = dramaRewriteTestHeader + "\n\n" + source.Prompt
	} else {
		metadata["assetRatio"] = "16:9"
	}
	input, err := json.Marshal(map[string]any{"metadata": metadata, "config": config})
	if err != nil {
		t.Fatal(err)
	}
	settings, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	row.SettingsJSON = string(settings)
	source.InputJSON, source.ResultJSON, source.Status, source.Error = string(input), "", model.TaskStatusFailed, "content_policy_violation"
	job.AttemptsJSON, job.Error = "", source.Error
	recordDramaAttempt(job, source.ID, string(source.Status), source.Error, 0)
	for _, item := range []any{source, job, row} {
		if err := db.Save(item).Error; err != nil {
			t.Fatal(err)
		}
	}
	return s, db, job
}

func TestDramaSafeRewriteRequiresTwoConfirmations(t *testing.T) {
	for _, kind := range []string{"scene", "character", "video"} {
		t.Run(kind, func(t *testing.T) {
			s, db, job := dramaModerationFixture(t, kind, true)
			req := dramaRecoveryConfirmation(t, s, job, dramaSafeRewrite)
			unconfirmed := req
			unconfirmed.ConfirmCharge = false
			if _, err := s.RecoverDramaJob("user", job.ProjectID, job.ID, unconfirmed); err == nil {
				t.Fatal("accepted unconfirmed text charge")
			}
			if _, err := s.RecoverDramaJob("other", job.ProjectID, job.ID, req); err == nil {
				t.Fatal("wrong owner")
			}
			submitted, err := s.RecoverDramaJob("user", job.ProjectID, job.ID, req)
			if err != nil || submitted.Status != model.DramaJobFailed || submitted.TaskID != "original" {
				t.Fatalf("original job changed: %+v %v", submitted, err)
			}
			if _, err := s.RecoverDramaJob("user", job.ProjectID, job.ID, req); err == nil {
				t.Fatal("charged twice for rewrite")
			}
			detail, err := s.DramaJobDetail("user", job.ProjectID, job.ID)
			if err != nil || detail.Recovery != nil || detail.SafeRewrite == nil || detail.SafeRewrite.Status != "pending" {
				t.Fatalf("unexpected preview %+v, %v", detail, err)
			}
			textTask, err := s.repo.Task(detail.SafeRewrite.TaskID)
			if err != nil || textTask.Type != "canvas_text" || textTask.BillingOrderID == "" || textTask.Prompt != "细雨中的渡口，无人。" {
				t.Fatalf("text task %+v %v", textTask, err)
			}
			const candidate = "雨中的渡口只剩一盏灯。"
			if err := db.Model(textTask).Updates(map[string]any{"status": model.TaskStatusSucceeded, "result_json": `{"text":"` + candidate + `"}`}).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.repo.SettleBillingOrder(textTask.BillingOrderID, "ok"); err != nil {
				t.Fatal(err)
			}
			if err := s.tickDrama(&model.DramaProduction{ProjectID: job.ProjectID}); err != nil {
				t.Fatal(err)
			}
			prefix := ""
			if kind == "video" {
				prefix = dramaRewriteTestHeader + "\n\n"
			}
			detail, err = s.DramaJobDetail("user", job.ProjectID, job.ID)
			if err != nil || detail.Job.Status != model.DramaJobFailed || detail.SafeRewrite == nil || detail.SafeRewrite.Status != "ready" || detail.SafeRewrite.CandidatePrompt != prefix+candidate || detail.SafeRewrite.OriginalPrompt != prefix+textTask.Prompt || detail.Recovery == nil || detail.Recovery.Action != dramaApplySafeRewrite || detail.Recovery.ReservedMicrocredits <= 0 {
				t.Fatalf("preview %+v, offer %+v, err %v", detail.SafeRewrite, detail.Recovery, err)
			}
			confirm := RecoverDramaJobRequest{Action: dramaApplySafeRewrite, SourceTaskID: "original", Token: detail.Recovery.Token, ConfirmCharge: true}
			var count int64
			if err := db.Model(&model.Task{}).Where("project_id = ?", job.ProjectID).Count(&count).Error; err != nil || count != 2 {
				t.Fatalf("premature submission: %d, %v", count, err)
			}
			submitted, err = s.RecoverDramaJob("user", job.ProjectID, job.ID, confirm)
			if err != nil || submitted.Status != model.DramaJobRunning {
				t.Fatalf("confirmed task %+v %v", submitted, err)
			}
			media, err := s.repo.Task(submitted.TaskID)
			if err != nil || media.Prompt != prefix+candidate || !dramaMediaTaskMatchesJob(media, job) || !isDramaRecoveryTask(media) || !strings.Contains(media.InputJSON, candidate) {
				t.Fatalf("unexpected media %+v, %v", media, err)
			}
			if _, err := s.RecoverDramaJob("user", job.ProjectID, job.ID, confirm); err == nil {
				t.Fatal("duplicate media charge")
			}
			if err := db.Model(media).Updates(map[string]any{"status": model.TaskStatusFailed, "error": "content_policy_violation"}).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.repo.RefundBillingOrder(media.BillingOrderID, "rejected"); err != nil {
				t.Fatal(err)
			}
			if err := s.tickDrama(&model.DramaProduction{ProjectID: job.ProjectID}); err != nil {
				t.Fatal(err)
			}
			detail, err = s.DramaJobDetail("user", job.ProjectID, job.ID)
			if err != nil || detail.Job.Status != model.DramaJobFailed || detail.Recovery != nil || detail.SafeRewrite != nil || len(detail.Attempts) != 2 {
				t.Fatalf("must not start another rewrite: %+v %v", detail, err)
			}
		})
	}
}

func TestDramaSafeRewriteChecksOriginalAndCandidate(t *testing.T) {
	s, db, job := dramaModerationFixture(t, "scene", false)
	expectNoOffer := func() {
		t.Helper()
		d, err := s.DramaJobDetail("user", job.ProjectID, job.ID)
		if err != nil || d.Recovery != nil {
			t.Fatalf("unexpected offer: %+v, %v", d.Recovery, err)
		}
	}
	expectNoOffer()
	row, err := s.repo.DramaProduction(job.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	cfg := parseDramaSettings(row.SettingsJSON)
	cfg.SafeRewrite = true
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(row).Update("settings_json", string(b)).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", "original").Update("error", "HTTP 429").Error; err != nil {
		t.Fatal(err)
	}
	expectNoOffer()
	if err := db.Model(&model.Task{}).Where("id = ?", "original").Update("error", "内容审核未通过").Error; err != nil {
		t.Fatal(err)
	}
	req := dramaRecoveryConfirmation(t, s, job, dramaSafeRewrite)
	if _, err := s.RecoverDramaJob("user", job.ProjectID, job.ID, req); err != nil {
		t.Fatal(err)
	}
	d, err := s.DramaJobDetail("user", job.ProjectID, job.ID)
	if err != nil || d.SafeRewrite == nil {
		t.Fatalf("missing preview %+v %v", d, err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", d.SafeRewrite.TaskID).Updates(map[string]any{"status": "succeeded", "result_json": `{"text":"参考图2 人物走过场景"}`}).Error; err != nil {
		t.Fatal(err)
	}
	expectNoOffer()
	if err := db.Model(&model.Task{}).Where("id = ?", d.SafeRewrite.TaskID).Update("result_json", `{"text":"天空放晴，渡口空无一人。"}`).Error; err != nil {
		t.Fatal(err)
	}
	d, err = s.DramaJobDetail("user", job.ProjectID, job.ID)
	if err != nil || d.Recovery == nil {
		t.Fatalf("missing offer: %+v %v", d, err)
	}
	if err := db.Model(&model.DramaCast{}).Where("id = ?", job.CastID).Update("revision", 2).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecoverDramaJob("user", job.ProjectID, job.ID, RecoverDramaJobRequest{Action: d.Recovery.Action, SourceTaskID: "original", Token: d.Recovery.Token, ConfirmCharge: true}); err == nil {
		t.Fatal("accepted stale quote")
	}
	expectNoOffer()
}

func TestDramaSafeRewriteRequiresLiveOwnedReferences(t *testing.T) {
	s, db, job := dramaModerationFixture(t, "video", true)
	source, err := s.repo.Task(job.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	var input map[string]any
	if err := json.Unmarshal([]byte(source.InputJSON), &input); err != nil {
		t.Fatal(err)
	}
	input["referenceImages"] = []map[string]string{{"id": "cast:lead", "storageKey": "resource:bad-ratio"}}
	encoded, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(source).Update("input_json", string(encoded)).Error; err != nil {
		t.Fatal(err)
	}
	req := dramaRecoveryConfirmation(t, s, job, dramaSafeRewrite)
	if err := db.Model(&model.Resource{}).Where("id = ?", "bad-ratio").Update("user_id", "other").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecoverDramaJob("user", job.ProjectID, job.ID, req); err == nil {
		t.Fatal("reference ownership changed after quote")
	}
	var count int64
	if err := db.Model(&model.BillingOrder{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("charged for stale reference %d %v", count, err)
	}
}
