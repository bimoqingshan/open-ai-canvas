package handler

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"yingce/backend/internal/model"
	"yingce/backend/internal/service"
)

func TestDramaJobRecoveryRoute(t *testing.T) {
	db, _, request := dramaPresetTestAPI(t)
	cfg, err := json.Marshal(service.DefaultModelCapabilityConfigForModel(string(model.ChannelInterfaceChatCompletion), "text-repair"))
	if err != nil {
		t.Fatal(err)
	}
	result, err := json.Marshal(map[string]string{"text": `{"episodes":[{"title":"` + strings.Repeat("原有剧情", 20)})
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range []any{
		&model.ModelChannel{ID: "ch", Scope: model.ChannelScopeSystem, Enabled: true, Name: "可用渠道"},
		&model.ChannelModel{ID: "cm", ChannelID: "ch", ModelKey: "text-repair", DisplayName: "文本模型", Capability: "text", Protocol: model.ChannelInterfaceChatCompletion, CapabilityConfigJSON: string(cfg), BillingMode: "fixed_request", UnitPriceMicrocredits: 100, PriceConfigured: true, Enabled: true},
		&model.ChannelModelPriceTier{ID: "price", ChannelModelID: "cm", SelectorKey: "{}", SelectorJSON: "{}", BillingMode: "fixed_request", UnitPriceMicrocredits: 100, PriceConfigured: true, Enabled: true},
		&model.CreditAccount{UserID: "owner", AvailableMicrocredits: 1000},
		&model.Project{ID: "show", UserID: "owner", Type: "short-drama", Name: "渡口", Status: model.ProjectStatusActive},
		&model.ProjectUnit{ID: "chapter", ProjectID: "show", Kind: model.ProjectUnitKindChapter, Title: "第一章", SourceText: "渡口的夜。", Status: model.ProjectUnitStatusReady},
		&model.DramaProduction{ProjectID: "show", UserID: "owner", Status: model.DramaStatusPaused, Stage: model.DramaStageProduce, SettingsJSON: `{"models":{"text":{"channelId":"ch","modelKey":"text-repair"}}}`},
		&model.Task{ID: "source", ProjectID: "show", UserID: "owner", Type: "canvas_text", Operation: "text", Status: model.TaskStatusSucceeded, InputJSON: `{"metadata":{"source":"drama_production","domainProjectId":"show","dramaJobId":"job"}}`, ResultJSON: string(result)},
		&model.DramaJob{ID: "job", TaskID: "source", ProjectID: "show", Kind: model.DramaJobPlan, Status: model.DramaJobFailed, PayloadJSON: `{"start":0,"end":1,"invalidOutput":"格式异常"}`, AttemptsJSON: `[{"taskId":"source","status":"succeeded"}]`},
	} {
		if err := db.Create(record).Error; err != nil {
			t.Fatal(err)
		}
	}
	const path = "/show/jobs/job"
	var detail struct {
		Recovery struct {
			Action, SourceTaskID, ModelLabel, Token string
			ReservedMicrocredits                    int64
		} `json:"recovery"`
	}
	if err := json.Unmarshal(request(http.MethodGet, path, "owner", nil, http.StatusOK), &detail); err != nil {
		t.Fatal(err)
	}
	offer := detail.Recovery
	if offer.Action != "repair_json" || offer.SourceTaskID != "source" || offer.Token == "" || offer.ModelLabel != "文本模型" || offer.ReservedMicrocredits != 100 {
		t.Fatal("missing recovery offer")
	}
	req := map[string]any{"action": offer.Action, "sourceTaskId": offer.SourceTaskID, "token": offer.Token}
	request(http.MethodPost, path+"/recover", "owner", req, http.StatusBadRequest)
	req["confirmCharge"] = true
	request(http.MethodPost, path+"/recover", "", req, http.StatusUnauthorized)
	request(http.MethodPost, path+"/recover", "reader", req, http.StatusNotFound)
	var job struct{ ID, Status, TaskID string }
	if err := json.Unmarshal(request(http.MethodPost, path+"/recover", "owner", req, http.StatusOK), &job); err != nil {
		t.Fatal(err)
	}
	if job.ID != "job" || job.Status != "running" || job.TaskID == "" || job.TaskID == "source" {
		t.Fatalf("wrong response %+v", job)
	}
	request(http.MethodPost, path+"/recover", "owner", req, http.StatusConflict)
	var count int64
	if err := db.Model(&model.BillingOrder{}).Where("user_id = ?", "owner").Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("billing orders=%d, %v", count, err)
	}
}
