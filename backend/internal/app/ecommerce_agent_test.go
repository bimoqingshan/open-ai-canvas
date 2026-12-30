package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	_ "modernc.org/sqlite"
	"yingce/backend/internal/database"
	"yingce/backend/internal/ecommerceagent"
	"yingce/backend/internal/model"
	"yingce/backend/internal/platform"
	"yingce/backend/internal/repository"
)

func mockEcommerceAgentService(t *testing.T) (*Service, *gorm.DB) {
	t.Helper()
	t.Setenv("AI_MODE", "mock")
	t.Setenv("TEXT_API_KEY", "")
	t.Setenv("IMAGE_API_KEY", "")
	t.Setenv("REDIS_URL", "")
	db, err := gorm.Open(sqlite.Dialector{DriverName: "sqlite", DSN: "file:" + newID() + "?mode=memory&cache=shared"}, &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.AutoMigrate(&model.SystemSetting{}, &model.ModelChannel{}, &model.ChannelModel{}, &model.Resource{}, &model.CreditAccount{}, &model.CreditLedgerEntry{}, &model.BillingOrder{}, &model.EcommerceProject{}, &model.EcommerceAgentAnalysis{}, &model.EcommerceAgentRun{}, &model.EcommerceAgentPage{}, &model.EcommerceAgentCanvasVersion{}, &model.User{}, &model.UserGroup{}, &model.UserGroupChannel{}, &model.EcommerceKnowledgeSource{}, &model.EcommerceKnowledgeEntry{}, &model.ApiCallLog{}, &model.ModelPricing{}, &model.Task{}, &model.TaskLog{}, &model.Result{}, &model.TaskTextDelta{}); err != nil {
		t.Fatal(err)
	}
	if err = db.Create(&model.User{ID: "owner", Username: "owner"}).Error; err != nil {
		t.Fatal(err)
	}
	if err = db.Create(&model.CreditAccount{UserID: "owner", AvailableMicrocredits: 1_000_000}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.SystemSetting{Key: featureAvailabilitySettingKey, ValueJSON: `{"ecommerceEnabled":true,"imageWorkbenchEnabled":true}`}).Error; err != nil {
		t.Fatal(err)
	}
	repo := repository.New(db)
	coord, err := platform.NewCoordinator(repo.Dialect())
	if err != nil {
		t.Fatal(err)
	}
	return &Service{repo: repo, coordinator: coord, dataDir: t.TempDir(), activeCancels: make(map[string]context.CancelFunc)}, db
}

func TestEcommerceAgentVisionFailureFallsBackWithoutCaching(t *testing.T) {
	svc, db := mockEcommerceAgentService(t)
	t.Setenv("AI_MODE", "live")
	t.Setenv("TEXT_API_KEY", "")
	t.Setenv("CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS", "127.0.0.1")
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]string{"content": "not JSON"}}}})
	}))
	defer upstream.Close()
	channel := model.ModelChannel{ID: "vision-fallback-channel", Scope: model.ChannelScopeSystem, Enabled: true, Name: "Vision fallback", BaseURL: upstream.URL + "/v1", APIKey: "fixture-key", APIFormat: "openai"}
	selected := model.ChannelModel{ID: "vision-fallback-model", ChannelID: channel.ID, ModelKey: "vision-fixture", ProviderModelKey: "vision-fixture", Capability: "text", Protocol: model.ChannelInterfaceChatCompletion, Enabled: true, PriceConfigured: true}
	profile := DefaultModelCapabilityConfigForModel(string(selected.Protocol), selected.ModelKey)
	profile.Text.References.MaxImages = 1
	selected.CapabilityConfigJSON = mustEncodeModelCapabilityConfig(t, profile)
	if err := db.Create(&channel).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.SaveChannelModel(&selected); err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.SaveSystemSetting(&model.SystemSetting{Key: ecommerceAgentSettingKey, ValueJSON: `{"channelModelId":"vision-fallback-model","channelId":"vision-fallback-channel","modelKey":"vision-fixture"}`}); err != nil {
		t.Fatal(err)
	}
	image, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/N3sAAAAASUVORK5CYII=")
	if err != nil {
		t.Fatal(err)
	}
	resourceDir := filepath.Join(svc.dataDir, "resources")
	if err := os.MkdirAll(resourceDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(resourceDir, "product.png"), image, 0600); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Resource{ID: "product", UserID: "owner", Kind: "image", Status: model.ResourceStatusReady, MimeType: "image/png", Provider: "local", ObjectKey: "product.png", Size: int64(len(image))}).Error; err != nil {
		t.Fatal(err)
	}
	req := mockEcommerceRequest()
	req.FileInfoList = []ecommerceagent.FileInfo{{URL: "/api/resources/product/file"}}
	for i := 0; i < 2; i++ {
		analysis, err := svc.AnalyzeEcommerceAgent(context.Background(), "owner", req)
		if err != nil {
			t.Fatal(err)
		}
		if analysis.Brief.Confidence != 0 || !strings.Contains(strings.Join(analysis.Brief.VisualRisks, " "), "未核验商品图") || len(analysis.Recommendations) < 4 {
			t.Fatalf("unsafe fallback: %+v", analysis)
		}
	}
	if calls < 4 {
		t.Fatalf("fallback analysis was cached after vision failure: calls=%d", calls)
	}
}

func TestEcommerceAgentLiveTextUsesAdminChannelWithoutEnvKey(t *testing.T) {
	svc, db := mockEcommerceAgentService(t)
	t.Setenv("AI_MODE", "live")
	t.Setenv("TEXT_API_KEY", "")
	t.Setenv("CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS", "127.0.0.1")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer fixture-key" {
			t.Errorf("text channel request path=%q auth=%q", r.URL.Path, r.Header.Get("Authorization"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]string{"content": `{"category":"耳机"}`}}}})
	}))
	defer upstream.Close()
	channel := model.ModelChannel{ID: "agent-text-channel", Scope: model.ChannelScopeSystem, Enabled: true, Name: "Agent text", BaseURL: upstream.URL + "/v1", APIKey: "fixture-key", APIFormat: "openai"}
	selected := model.ChannelModel{ID: "agent-text-model", ChannelID: channel.ID, ModelKey: "gpt-4o-mini", ProviderModelKey: "gpt-4o-mini", Capability: "text", Protocol: model.ChannelInterfaceChatCompletion, Enabled: true, PriceConfigured: true}
	profile := DefaultModelCapabilityConfigForModel(string(selected.Protocol), selected.ModelKey)
	profile.Text.References.MaxImages = 1
	selected.CapabilityConfigJSON = mustEncodeModelCapabilityConfig(t, profile)
	if err := db.Create(&channel).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.SaveChannelModel(&selected); err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.SaveSystemSetting(&model.SystemSetting{Key: ecommerceAgentSettingKey, ValueJSON: `{"channelModelId":"agent-text-model","channelId":"agent-text-channel","modelKey":"gpt-4o-mini"}`}); err != nil {
		t.Fatal(err)
	}
	cfg, err := svc.ecommerceConfiguredText("owner", ecommerceConfig())
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	if cfg.TextProvider == nil || cfg.TextProvider.Model != "gpt-4o-mini" || cfg.TextProvider.APIKey != "fixture-key" {
		t.Fatalf("admin text channel was not selected: %+v", cfg.TextProvider)
	}
	var result struct {
		Category string `json:"category"`
	}
	if err := svc.ecommerceChatJSON(context.Background(), cfg, "text-test", "system", "describe", []string{"data:image/png;base64,aGVsbG8="}, &result); err != nil || result.Category != "耳机" {
		t.Fatalf("admin text channel response=%+v err=%v", result, err)
	}
}

func TestEcommerceAgentLiveImageUsesConfiguredChannelModel(t *testing.T) {
	svc, db := mockEcommerceAgentService(t)
	t.Setenv("AI_MODE", "live")
	t.Setenv("ECOMMERCE_PROMOTION_CHANNEL_ID", "image-channel")
	channel := model.ModelChannel{ID: "image-channel", Scope: model.ChannelScopeSystem, Enabled: true, Name: "Image fixture", BaseURL: "https://example.com/v1", APIKey: "fixture-key", APIFormat: "openai"}
	selected := model.ChannelModel{ID: "image-model", ChannelID: channel.ID, ModelKey: "gpt-image-2", ProviderModelKey: "gpt-image-2", Capability: "image", Protocol: model.ChannelInterfaceOpenAIImage, Enabled: true, PriceConfigured: true}
	profile := DefaultModelCapabilityConfigForModel(string(selected.Protocol), selected.ModelKey)
	encodedProfile, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	selected.CapabilityConfigJSON = string(encodedProfile)
	if err := db.Create(&channel).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.SaveChannelModel(&selected); err != nil {
		t.Fatal(err)
	}
	req := mockEcommerceRequest()
	req.ModelKey = selected.ModelKey
	cfg, err := svc.ecommerceLiveImageConfig(req, ecommerceConfig())
	if err != nil || cfg.ImageProvider == nil || cfg.ImageProvider.ChannelID != channel.ID || cfg.ImageProvider.CapabilityConfig == nil {
		t.Fatalf("live image channel=%+v err=%v", cfg.ImageProvider, err)
	}
	req.ModelKey = "gpt-image-2-1K"
	if _, err := svc.ecommerceLiveImageConfig(req, ecommerceConfig()); err == nil {
		t.Fatal("unconfigured model alias was accepted")
	}
}

func mockEcommerceRequest() ecommerceagent.Request {
	return ecommerceagent.Request{FileInfoList: []ecommerceagent.FileInfo{{URL: "https://example.invalid/product.png"}}, Query: "蓝牙耳机外观", Platform: "Amazon", Language: "英语", GenerateType: 200, ImageCount: 5, SelectedRecommendationID: "r4", ModelKey: "gpt-image-2-1K", Channel: "promotion", IdempotencyKey: "mock-e2e"}
}

func TestEcommerceAgentMockFullChainAndReplay(t *testing.T) {
	svc, _ := mockEcommerceAgentService(t)
	req := mockEcommerceRequest()
	events := make([]ecommerceagent.Event, 0)
	view, err := svc.GenerateEcommerceAgent(context.Background(), "owner", req, func(e ecommerceagent.Event) error { events = append(events, e); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if view.Run.Status != "completed" || view.Run.SuccessPages != 5 || len(view.Pages) != 5 || view.PosterCanvas == nil {
		t.Fatalf("view=%+v", view)
	}
	if len(events) != 10 || events[0].Event != "workflow_started" || events[1].Event != "node_finished" || events[2].Event != "node_finished" || events[8].Event != "node_finished" || events[9].Event != "message" {
		t.Fatalf("event order=%v", events)
	}
	images := 0
	for _, object := range view.PosterCanvas.Objects {
		if object.Type == "image" {
			images++
		}
		if object.Type == "i-text" && object.Top < 1224 {
			t.Fatalf("Amazon hero contains text: %+v", object)
		}
	}
	if images != 5 {
		t.Fatalf("images=%d", images)
	}
	account, _ := svc.repo.CreditAccount("owner")
	if account.AvailableMicrocredits != 840_000 || account.ReservedMicrocredits != 0 {
		t.Fatalf("account=%+v", account)
	}
	replayed := make([]ecommerceagent.Event, 0)
	other, err := svc.GenerateEcommerceAgent(context.Background(), "owner", req, func(e ecommerceagent.Event) error { replayed = append(replayed, e); return nil })
	if err != nil || other.Run.ID != view.Run.ID || len(replayed) != 7 {
		t.Fatalf("replay=%+v events=%d err=%v", other, len(replayed), err)
	}
	account, _ = svc.repo.CreditAccount("owner")
	if account.AvailableMicrocredits != 840_000 {
		t.Fatal("replay deducted credit")
	}
}

func TestEcommerceAgentDisconnectRefundsUndeliveredPages(t *testing.T) {
	svc, _ := mockEcommerceAgentService(t)
	req := mockEcommerceRequest()
	req.IdempotencyKey = "disconnect"
	var runID string
	completed := 0
	_, err := svc.GenerateEcommerceAgent(context.Background(), "owner", req, func(e ecommerceagent.Event) error {
		if e.Event == "workflow_started" {
			runID = e.TaskID
		}
		if e.Event == "iteration_completed" {
			completed++
			if completed == 3 {
				return errors.New("client disconnected")
			}
		}
		return nil
	})
	if err == nil || runID == "" {
		t.Fatalf("disconnect err=%v run=%q", err, runID)
	}
	view, err := svc.EcommerceAgentTask("owner", runID)
	if err != nil {
		t.Fatal(err)
	}
	if view.Run.SuccessPages != 3 || view.Run.Status != "failed" {
		t.Fatalf("run=%+v", view.Run)
	}
	account, _ := svc.repo.CreditAccount("owner")
	if account.AvailableMicrocredits != 904_000 || account.ReservedMicrocredits != 0 {
		t.Fatalf("partial refund=%+v", account)
	}
}

func TestEcommerceAgentCancelRecordsRemainingPagesAndRefunds(t *testing.T) {
	svc, _ := mockEcommerceAgentService(t)
	req := mockEcommerceRequest()
	req.IdempotencyKey = "cancel-partial"
	var runID string
	completed := 0
	_, err := svc.GenerateEcommerceAgent(context.Background(), "owner", req, func(e ecommerceagent.Event) error {
		if e.Event == "workflow_started" {
			runID = e.TaskID
		}
		if e.Event == "iteration_completed" {
			completed++
			if completed == 2 {
				if _, cancelErr := svc.CancelEcommerceAgent("owner", runID); cancelErr != nil {
					return cancelErr
				}
			}
		}
		return nil
	})
	if err == nil || runID == "" {
		t.Fatalf("cancel err=%v run=%q", err, runID)
	}
	view, err := svc.EcommerceAgentTask("owner", runID)
	if err != nil {
		t.Fatal(err)
	}
	if view.Run.Status != "cancelled" || view.Run.ErrorCode != "CANCELLED" || len(view.Pages) != 5 || view.Run.SuccessPages < 2 || view.Run.SuccessPages >= 5 {
		t.Fatalf("cancelled run=%+v pages=%+v", view.Run, view.Pages)
	}
	for _, page := range view.Pages {
		if page.Status != "completed" && (page.Status != "failed" || page.Error != "CANCELLED") {
			t.Fatalf("unfinished page missing cancellation: %+v", page)
		}
	}
	account, _ := svc.repo.CreditAccount("owner")
	wantAvailable := int64(1_000_000 - view.Run.SuccessPages*32_000)
	if account.AvailableMicrocredits != wantAvailable || account.ReservedMicrocredits != 0 {
		t.Fatalf("partial cancellation account=%+v want available=%d", account, wantAvailable)
	}
}

func TestEcommerceAgentTimeoutRecordsAllPagesAndRefunds(t *testing.T) {
	svc, _ := mockEcommerceAgentService(t)
	t.Setenv("GENERATE_TIMEOUT_MS", "1000")
	req := mockEcommerceRequest()
	req.IdempotencyKey = "timeout-before-render"
	var runID string
	_, err := svc.GenerateEcommerceAgent(context.Background(), "owner", req, func(e ecommerceagent.Event) error {
		if e.Event == "workflow_started" {
			runID = e.TaskID
			time.Sleep(1100 * time.Millisecond)
		}
		return nil
	})
	if err == nil || runID == "" {
		t.Fatalf("timeout err=%v run=%q", err, runID)
	}
	view, err := svc.EcommerceAgentTask("owner", runID)
	if err != nil {
		t.Fatal(err)
	}
	if view.Run.Status != "failed" || view.Run.ErrorCode != "MODEL_TIMEOUT" || view.Run.SuccessPages != 0 || len(view.Pages) != 5 {
		t.Fatalf("timeout run=%+v pages=%+v", view.Run, view.Pages)
	}
	for _, page := range view.Pages {
		if page.Status != "failed" || page.Error != "MODEL_TIMEOUT" {
			t.Fatalf("unfinished page missing timeout: %+v", page)
		}
	}
	account, _ := svc.repo.CreditAccount("owner")
	if account.AvailableMicrocredits != 1_000_000 || account.ReservedMicrocredits != 0 {
		t.Fatalf("timeout refund=%+v", account)
	}
}

func ecommerceStorageTestService(t *testing.T) (*Service, *gorm.DB) {
	t.Helper()
	db := newSQLiteTestDB(t)
	if err := database.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.User{ID: "owner", Username: "owner"}).Error; err != nil {
		t.Fatal(err)
	}
	svc := New(repository.New(db), t.TempDir())
	t.Cleanup(func() { _ = svc.Close() })
	return svc, db
}

func TestEcommerceAgentGeneratedURLRejectsOversizedImage(t *testing.T) {
	svc, db := ecommerceStorageTestService(t)
	t.Setenv("CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS", "127.0.0.1")
	if err := svc.repo.SaveSystemSetting(&model.SystemSetting{Key: runtimePolicySettingKey, ValueJSON: `{"resource":{"generatedFileMB":1}}`}); err != nil {
		t.Fatal(err)
	}
	oversized := make([]byte, megabytes(1)+1)
	copy(oversized, mediaTestPNG(t))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(oversized)
	}))
	defer server.Close()
	if _, _, err := svc.ecommerceAgentGeneratedURL(t.Context(), "owner", nil, server.URL+"/generated.png", "1:1"); !errors.Is(err, errRemoteResourceSizeExceeded) {
		t.Errorf("oversized URL error=%v, want download limit rejection", err)
	}
	var agentErr *EcommerceAgentError
	if _, _, err := svc.ecommerceAgentGeneratedURL(t.Context(), "owner", oversized, "", "1:1"); !errors.As(err, &agentErr) || agentErr.Code != "UPSTREAM_ERROR" {
		t.Errorf("oversized base64 error=%v, want generated size rejection", err)
	}
	for _, table := range []any{&model.Resource{}, &model.UploadReservation{}, &model.UserDailyUploadUsage{}} {
		var count int64
		if err := db.Model(table).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("%T rows=%d err=%v after oversized rejection", table, count, err)
		}
	}
}

func TestEcommerceAgentGeneratedURLAcceptsExactLimitAboveReferenceLimit(t *testing.T) {
	svc, _ := ecommerceStorageTestService(t)
	t.Setenv("CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS", "127.0.0.1")
	if err := svc.repo.SaveSystemSetting(&model.SystemSetting{Key: runtimePolicySettingKey, ValueJSON: `{"resource":{"generatedFileMB":11}}`}); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, megabytes(11))
	copy(data, mediaTestPNG(t))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(data)
	}))
	defer server.Close()
	resource := seedLocalTestImageResource(t, svc, "owner", data)
	localURL := "/api/resources/" + resource.ID + "/file"
	if _, _, _, err := svc.ecommerceReference("owner", localURL); err == nil {
		t.Fatal("product references must still be limited to 10 MB")
	}
	for _, test := range []struct {
		name string
		data []byte
		url  string
	}{
		{"base64", data, ""},
		{"remote", nil, server.URL + "/generated.png"},
		{"local", nil, localURL},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, id, err := svc.ecommerceAgentGeneratedURL(t.Context(), "owner", test.data, test.url, "1:1"); err != nil || id == "" {
				t.Fatalf("generated image at exact size limit: id=%q err=%v", id, err)
			}
		})
	}
}

func TestEcommerceAgentCancelledContextSkipsUploadAndDiscardRemovesUnpersistedResource(t *testing.T) {
	svc, db := ecommerceStorageTestService(t)

	pixel := image.NewRGBA(image.Rect(0, 0, 2, 2))
	pixel.Set(0, 0, color.RGBA{R: 255, A: 255})
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, pixel); err != nil {
		t.Fatal(err)
	}
	pngBytes := pngBuf.Bytes()

	// 1. Cancelled context must skip UploadResourceFile entirely.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if urlStr, resID, err := svc.ecommerceAgentGeneratedURL(cancelledCtx, "owner", pngBytes, "", "1:1"); err == nil || urlStr != "" || resID != "" {
		t.Fatalf("cancelled upload returned url=%q resID=%q err=%v, want context error and no upload", urlStr, resID, err)
	}
	var count int64
	if err := db.Model(&model.Resource{}).Where("user_id = ?", "owner").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("cancelled context created %d resources, want 0", count)
	}

	// 2. An already-uploaded unpersisted resource is discarded cleanly (no free unbilled resource left behind).
	urlStr, resID, err := svc.ecommerceAgentGeneratedURL(context.Background(), "owner", pngBytes, "", "1:1")
	if err != nil || resID == "" || !strings.Contains(urlStr, resID) {
		t.Fatalf("upload failed: url=%q resID=%q err=%v", urlStr, resID, err)
	}
	svc.discardUnpersistedEcommerceResource("owner", resID)
	if err := db.Model(&model.Resource{}).Where("id = ?", resID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("discarded resource still present in DB: count=%d", count)
	}
}

func TestEcommerceAgentLiveCreditFloorAndDailyQuota(t *testing.T) {
	svc, db := mockEcommerceAgentService(t)
	if err := db.Model(&model.CreditAccount{}).Where("user_id = ?", "owner").Update("available_microcredits", 1).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.ensureEcommerceLiveCredits("owner", 1); err == nil {
		t.Fatal("expected dust balance (1 microcredit) to be rejected")
	}
	if err := db.Model(&model.CreditAccount{}).Where("user_id = ?", "owner").Update("available_microcredits", ecommerceLiveMinCredits).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.ensureEcommerceLiveCredits("owner", 1); err != nil {
		t.Fatalf("expected min balance %d to pass, got %v", ecommerceLiveMinCredits, err)
	}
	for i := 0; i < 2; i++ {
		if err := svc.enforceEcommerceAgentDailyQuota(context.Background(), "quota-user", "analyze", 2); err != nil {
			t.Fatalf("call %d unexpectedly rejected: %v", i+1, err)
		}
	}
	if err := svc.enforceEcommerceAgentDailyQuota(context.Background(), "quota-user", "analyze", 2); err == nil {
		t.Fatal("expected 3rd call beyond daily quota to be rejected")
	}
}

func TestEcommerceAgentProviderCallsAttachAnalyticsAndProxy(t *testing.T) {
	svc, db := mockEcommerceAgentService(t)
	t.Setenv("AI_MODE", "live")
	t.Setenv("CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS", "127.0.0.1")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]string{"content": `{"category":"耳机"}`}}}})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/images/edits") {
			pixel := image.NewRGBA(image.Rect(0, 0, 1, 1))
			pixel.Set(0, 0, color.RGBA{R: 255, A: 255})
			var buf bytes.Buffer
			_ = png.Encode(&buf, pixel)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"b64_json": base64.StdEncoding.EncodeToString(buf.Bytes())}}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer upstream.Close()

	var proxyHits int
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits++
		http.Error(w, "proxy reached", http.StatusBadGateway)
	}))
	defer proxySrv.Close()

	textCh := model.ModelChannel{ID: "ec-text-ch", Scope: model.ChannelScopeSystem, Enabled: true, Name: "EC Text", BaseURL: upstream.URL + "/v1", APIKey: "fixture-key", APIFormat: "openai"}
	textModel := model.ChannelModel{ID: "ec-text-m", ChannelID: textCh.ID, ModelKey: "gpt-4o-mini", ProviderModelKey: "gpt-4o-mini", Capability: "text", Protocol: model.ChannelInterfaceChatCompletion, Enabled: true, PriceConfigured: true}
	profile := DefaultModelCapabilityConfigForModel(string(textModel.Protocol), textModel.ModelKey)
	profile.Text.References.MaxImages = 1
	textModel.CapabilityConfigJSON = mustEncodeModelCapabilityConfig(t, profile)
	imgCh := model.ModelChannel{ID: "ec-img-ch", Scope: model.ChannelScopeSystem, Enabled: true, Name: "EC Img", BaseURL: upstream.URL + "/v1", APIKey: "fixture-key", APIFormat: "openai", ProxyURL: proxySrv.URL}
	if err := db.Create(&textCh).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.SaveChannelModel(&textModel); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&imgCh).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.SaveSystemSetting(&model.SystemSetting{Key: ecommerceAgentSettingKey, ValueJSON: `{"channelModelId":"ec-text-m","channelId":"ec-text-ch","modelKey":"gpt-4o-mini"}`}); err != nil {
		t.Fatal(err)
	}

	cfg, err := svc.ecommerceConfiguredText("owner", ecommerceConfig())
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Category string `json:"category"`
	}
	if err := svc.ecommerceChatJSON(context.Background(), cfg, "ec-text-task", "system", "describe", nil, &out); err != nil || out.Category != "耳机" {
		t.Fatalf("ecommerceChatJSON err=%v out=%+v", err, out)
	}

	var logs []model.ApiCallLog
	if err := db.Where("user_id = ? AND channel_id = ?", "owner", textCh.ID).Find(&logs).Error; err != nil {
		t.Fatal(err)
	}
	if len(logs) != 1 || logs[0].Capability != "text" || logs[0].TaskID != "ec-text-task" {
		t.Fatalf("expected text ApiCallLog with analytics metadata, got %+v", logs)
	}

	cfg.ImageModel = "gpt-image-1"
	cfg.ImageProvider = &providerConfig{ChannelID: imgCh.ID, BaseURL: upstream.URL + "/v1", APIKey: "fixture-key", APIFormat: "openai", Model: "gpt-image-1"}
	_, _, imgErr := svc.ecommerceImage(context.Background(), cfg, "ec-img-task", "product", "1:1", "image/png", []byte("png"), 100)
	if imgErr == nil || proxyHits == 0 {
		t.Fatalf("expected image request to route via channel ProxyURL (proxyHits=%d, err=%v)", proxyHits, imgErr)
	}
	if err := db.Where("user_id = ? AND channel_id = ?", "owner", imgCh.ID).Find(&logs).Error; err != nil {
		t.Fatal(err)
	}
	if len(logs) != 1 || logs[0].Capability != "image" || logs[0].TaskID != "ec-img-task" {
		t.Fatalf("expected image ApiCallLog with analytics metadata, got %+v", logs)
	}
}
