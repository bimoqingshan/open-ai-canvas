package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	_ "modernc.org/sqlite"
	"yingce/backend/internal/auth"
	"yingce/backend/internal/database"
	"yingce/backend/internal/ecommerceagent"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
	"yingce/backend/internal/service"
)

const ecommerceAgentHTTPUserID = "ecommerce-http-user"

func ecommerceAgentHTTPFixture(t *testing.T) (*gorm.DB, *service.Service, func(bool, string, string, string) *httptest.ResponseRecorder) {
	t.Helper()
	t.Setenv("AI_MODE", "mock")
	t.Setenv("TEXT_API_KEY", "")
	t.Setenv("IMAGE_API_KEY", "")
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Dialector{DriverName: "sqlite", DSN: "file:ecommerce-agent-http?mode=memory&cache=shared"}, &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.AutoMigrate(database.Models()...); err != nil {
		t.Fatal(err)
	}
	user := model.User{ID: ecommerceAgentHTTPUserID, Username: ecommerceAgentHTTPUserID, Role: model.UserRoleUser, Status: model.UserStatusActive}
	if err = db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if err = db.Create(&model.AuthSession{ID: "ecommerce-http-session", UserID: user.ID, TokenHash: auth.HashToken("test-token"), ExpiresAt: time.Now().Add(time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	if err = db.Create(&model.CreditAccount{UserID: user.ID, AvailableMicrocredits: 1_000_000}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.SystemSetting{Key: "feature_availability", ValueJSON: `{"ecommerceEnabled":true,"imageWorkbenchEnabled":true}`}).Error; err != nil {
		t.Fatal(err)
	}
	svc := service.New(repository.New(db), t.TempDir())
	t.Cleanup(func() { svc.Close(); sqlDB, _ := db.DB(); _ = sqlDB.Close() })
	router := gin.New()
	RegisterEcommerceAgentRoutes(router.Group("/api"), svc)
	call := func(authenticated bool, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if authenticated {
			req.AddCookie(&http.Cookie{Name: service.SessionCookieName, Value: "ecommerce-http-session.test-token"})
		}
		out := httptest.NewRecorder()
		router.ServeHTTP(out, req)
		return out
	}
	return db, svc, call
}

func TestEcommerceAgentHTTPMockSSEAndTaskRecovery(t *testing.T) {
	db, _, call := ecommerceAgentHTTPFixture(t)
	body := `{"fileInfoList":[{"url":"https://example.invalid/product.png"}],"query":"蓝牙耳机","platform":"Amazon","language":"英语","generateType":200,"imageCount":5,"needText":false,"idempotencyKey":"http-mock"}`
	if r := call(true, "POST", "/api/agent/quote", body); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"pageCount":5`) {
		t.Fatalf("quote=%d %s", r.Code, r.Body.String())
	}
	var preQuoteAccount model.CreditAccount
	if err := db.Where("user_id = ?", ecommerceAgentHTTPUserID).First(&preQuoteAccount).Error; err != nil || preQuoteAccount.AvailableMicrocredits != 1_000_000 || preQuoteAccount.ReservedMicrocredits != 0 {
		t.Fatalf("quote changed credits: %+v %v", preQuoteAccount, err)
	}
	if r := call(false, "POST", "/api/agent/analyze", body); r.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous analyze=%d", r.Code)
	}
	if r := call(true, "POST", "/api/agent/analyze", body); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"recommendations"`) {
		t.Fatalf("analyze=%d %s", r.Code, r.Body.String())
	}
	r := call(true, "POST", "/api/agent/generate/stream", body)
	if r.Code != http.StatusOK || !strings.HasPrefix(r.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("SSE headers=%d %v", r.Code, r.Header())
	}
	for _, event := range []string{`"event":"workflow_started"`, `"event":"iteration_completed"`, `"event":"message"`, `"done":true`} {
		if !strings.Contains(r.Body.String(), event) {
			t.Fatalf("missing %s in SSE: %s", event, r.Body.String())
		}
	}
	if strings.Contains(r.Body.String(), `"type":"i-text"`) {
		t.Fatalf("no-text request added canvas text: %s", r.Body.String())
	}
	var run model.EcommerceAgentRun
	if err := db.Where("user_id = ?", ecommerceAgentHTTPUserID).First(&run).Error; err != nil {
		t.Fatal(err)
	}
	if r := call(true, "GET", "/api/task/"+run.ID, ""); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"successPages":5`) {
		t.Fatalf("task=%d %s", r.Code, r.Body.String())
	}
	if r := call(true, "GET", "/api/agent/projects/"+run.ProjectID+"/task", ""); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), run.ID) {
		t.Fatalf("project task=%d %s", r.Code, r.Body.String())
	}
	if r := call(false, "GET", "/api/agent/projects/"+run.ProjectID+"/task", ""); r.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous project task=%d", r.Code)
	}
}

func TestEcommerceAgentHTTPStorageAdmissionAndReplay(t *testing.T) {
	db, svc, call := ecommerceAgentHTTPFixture(t)
	t.Setenv("AI_MODE", "live")
	t.Setenv("TEXT_API_KEY", "fixture-key")
	t.Setenv("TEXT_BASE_URL", "https://127.0.0.1/v1")
	t.Setenv("CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS", "127.0.0.1")
	t.Setenv("ECOMMERCE_PROMOTION_CHANNEL_ID", "image-channel")
	const userID = ecommerceAgentHTTPUserID
	policy, err := svc.RuntimePolicy()
	if err != nil {
		t.Fatal(err)
	}
	profile, err := json.Marshal(service.DefaultModelCapabilityConfigForModel(string(model.ChannelInterfaceOpenAIImage), "gpt-image-2"))
	if err != nil {
		t.Fatal(err)
	}
	full := &model.Resource{ID: "full", UserID: userID, Status: model.ResourceStatusReady, Provider: "local", ObjectKey: "full", Size: policy.Resource.StoredFileGB << 30}
	for _, item := range []any{
		&model.ModelChannel{ID: "image-channel", Scope: model.ChannelScopeSystem, Enabled: true, Name: "Image fixture", BaseURL: "https://127.0.0.1/v1", APIKey: "fixture-key", APIFormat: "openai"},
		&model.ChannelModel{ID: "image-model", ChannelID: "image-channel", ModelKey: "gpt-image-2", ProviderModelKey: "gpt-image-2", Capability: "image", Protocol: model.ChannelInterfaceOpenAIImage, CapabilityConfigJSON: string(profile), Enabled: true, BillingMode: "fixed_request", UnitPriceMicrocredits: 100, PriceConfigured: true},
		&model.ChannelModelPriceTier{ID: "price", ChannelModelID: "image-model", SelectorKey: `{"operation":"image_to_image"}`, SelectorJSON: `{"operation":"image_to_image"}`, ProviderModelKey: "gpt-image-2", BillingMode: "fixed_request", UnitPriceMicrocredits: 100, PriceConfigured: true, Enabled: true},
		full,
	} {
		if err := db.Create(item).Error; err != nil {
			t.Fatal(err)
		}
	}
	// 缺失的本地商品图会在分析开始时失败；容量不足应在读取它之前返回。
	const body = `{"fileInfoList":[{"url":"/api/resources/not-read/file"}],"query":"蓝牙耳机","platform":"Amazon","language":"英语","generateType":100,"imageCount":1,"modelKey":"gpt-image-2","idempotencyKey":"storage-test"}`
	if r := call(true, "POST", "/api/agent/quote", body); r.Code != http.StatusOK {
		t.Fatalf("quote should still work: %d %s", r.Code, r.Body.String())
	}
	checkDenied := func(payload, reason, hint string) {
		t.Helper()
		r := call(true, "POST", "/api/agent/generate", payload)
		var failure struct {
			Code        int
			Reason, Msg string
		}
		if err := json.Unmarshal(r.Body.Bytes(), &failure); err != nil || r.Code != http.StatusForbidden || failure.Code != service.CodeQuotaExceeded || failure.Reason != reason || !strings.Contains(failure.Msg, hint) {
			t.Errorf("generate: %d %s", r.Code, r.Body.String())
		}
		r = call(true, "POST", "/api/agent/generate/stream", payload)
		var event struct {
			Event, Answer string
			Data          struct {
				Done, Error bool
				Code        string
			}
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(r.Body.String(), "data: ")), &event); err != nil || r.Code != http.StatusOK || event.Event != "message" || !event.Data.Done || !event.Data.Error || event.Data.Code != strings.ToUpper(reason) || event.Answer != "ERROR: "+failure.Msg {
			t.Errorf("stream: %d %s", r.Code, r.Body.String())
		}
	}
	checkDenied(body, "storage_capacity_exceeded", "文件容量")
	for _, row := range []any{&model.EcommerceProject{}, &model.EcommerceAgentRun{}, &model.BillingOrder{}, &model.CreditLedgerEntry{}, &model.UploadReservation{}} {
		var count int64
		if err := db.Model(row).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("storage rejection created %T: count=%d err=%v", row, count, err)
		}
	}
	t.Setenv("AI_MODE", "mock")
	if r := call(true, "POST", "/api/agent/generate", body); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"successPages":1`) {
		t.Fatalf("mock generation blocked: %d %s", r.Code, r.Body.String())
	}
	t.Setenv("AI_MODE", "live")
	if r := call(true, "POST", "/api/agent/generate/stream", body); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"replayed":true`) {
		t.Fatalf("idempotent replay blocked: %d %s", r.Code, r.Body.String())
	}
	if err := db.Delete(full).Error; err != nil {
		t.Fatal(err)
	}
	day := time.Now().UTC().Format("2006-01-02")
	if err := db.Create(&model.UserDailyUploadUsage{ID: userID + ":" + day, UserID: userID, Day: day, Bytes: policy.Resource.DailyUploadMB << 20}).Error; err != nil {
		t.Fatal(err)
	}
	checkDenied(strings.Replace(body, "storage-test", "daily-test", 1), "quota_exceeded", "上传额度")
}

func TestEcommerceSSEWriterNeverEmitsPingAfterDone(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for iter := 0; iter < 50; iter++ {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		stream := &ecommerceSSEWriter{writer: c.Writer}
		if err := stream.Write(ecommerceagent.Event{Event: "workflow_started"}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if !stream.WriteHeartbeat() {
					return
				}
			}
		}()
		if err := stream.Write(ecommerceagent.Event{Event: "message", Data: map[string]any{"done": true}}); err != nil {
			t.Fatal(err)
		}
		// Any heartbeat called after done: true must return false and emit nothing.
		if stream.WriteHeartbeat() {
			t.Fatal("WriteHeartbeat returned true after done: true")
		}
		stream.Close()
		wg.Wait()

		body := recorder.Body.String()
		doneIdx := strings.Index(body, `"done":true`)
		if doneIdx < 0 {
			t.Fatalf("missing done event in %q", body)
		}
		if strings.Contains(body[doneIdx:], `"event":"PING"`) {
			t.Fatalf("PING emitted after done:true in %q", body)
		}
	}
}
