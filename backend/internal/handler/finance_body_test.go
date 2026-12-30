package handler

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"yingce/backend/internal/model"
	"yingce/backend/internal/service"
)

func TestFinanceJSONBodyLimits(t *testing.T) {
	router, svc, db, _ := newDiscoverHandlerTestRouter(t)
	RegisterFinanceRoutes(router.Group("/api"), svc)
	for _, role := range []model.UserRole{model.UserRoleAdmin, model.UserRoleUser} {
		id := "finance-" + string(role)
		if err := db.Create(&model.User{ID: id, Username: id, Role: role, Status: model.UserStatusActive}).Error; err != nil {
			t.Fatal(err)
		}
	}
	admin := testSessionCookie(t, db, "finance-admin")
	member := testSessionCookie(t, db, "finance-user")
	call := func(cookie *http.Cookie, method, path string, body io.Reader) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api"+path, body)
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		return res
	}
	check := func(t *testing.T, res *httptest.ResponseRecorder, status int, msg string) {
		t.Helper()
		got := decodeFailureEnvelope(t, res)
		if res.Code != status || got.Code != status || got.Msg != msg || got.Reason != string(service.ReasonForStatus(status)) {
			t.Fatalf("status=%d response=%+v, want %d %q", res.Code, got, status, msg)
		}
	}

	const tooLarge = "请求体超过大小限制"
	for _, tc := range []struct {
		method, path string
		limit        int
	}{
		{"POST", "/wallet/redeem", 16 << 10},
		{"PATCH", "/admin/settings/captcha", 16 << 10},
		{"PATCH", "/admin/settings/linuxdo", 16 << 10},
		{"PATCH", "/admin/settings/registration", 64 << 10},
		{"PATCH", "/admin/settings/credits", 64 << 10},
		{"PATCH", "/admin/settings/billing-auto-refund", 16 << 10},
		{"PATCH", "/admin/settings/email", 64 << 10},
		{"PATCH", "/admin/channels/ch/models/m/enabled", 16 << 10},
		{"PATCH", "/admin/channels/ch/models/m/sort", 16 << 10},
		{"POST", "/admin/channels/ch/models", 2 << 20},
		{"PATCH", "/admin/channels/ch/models/m", 2 << 20},
		{"POST", "/admin/channels/ch/models/import", 64 << 10},
		{"POST", "/admin/channels/ch/models/test", 64 << 10},
		{"POST", "/admin/channels/ch/models/batch-delete", 32 << 10},
		{"POST", "/admin/channels/ch/models/batch-reprice", 2 << 20},
		{"POST", "/admin/channel-models/batch-reprice", 2 << 20},
		{"POST", "/admin/redeem-batches", 64 << 10},
		{"POST", "/admin/users/member/credits/adjust", 16 << 10},
		{"POST", "/admin/billing-orders/batch-resolve", 64 << 10},
		{"POST", "/admin/billing-orders/order/resolve", 16 << 10},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			body := strings.NewReader(`{}` + strings.Repeat(" ", tc.limit-1))
			check(t, call(admin, tc.method, tc.path, body), http.StatusRequestEntityTooLarge, tooLarge)
		})
	}
	const protocol = `{"modelIds":["m"],"protocol":"chat-completion"}`
	t.Run("unknown length including trailing bytes", func(t *testing.T) {
		for _, tc := range []struct {
			method, path, prefix, suffix string
			limit                        int
		}{
			{"PATCH", "/admin/settings/email", `{"host":"`, `"}`, 64 << 10},
			{"PATCH", "/admin/settings/credits", `{"defaultMultiplierBasisPoints":10000}`, "", 64 << 10},
			{"POST", "/admin/channel-models/batch-protocol", protocol + ` {"next":"`, `"}`, 32 << 10},
			{"POST", "/admin/channel-models/batch-update", `{"models":[]}`, "", 2 << 20},
		} {
			body := io.MultiReader(strings.NewReader(tc.prefix), strings.NewReader(strings.Repeat(" ", tc.limit)), strings.NewReader(tc.suffix))
			check(t, call(admin, tc.method, tc.path, body), http.StatusRequestEntityTooLarge, tooLarge)
		}
	})
	t.Run("authorization and validation", func(t *testing.T) {
		const path = "/admin/channel-models/batch-protocol"
		for cookie, want := range map[*http.Cookie]int{nil: http.StatusUnauthorized, member: http.StatusForbidden} {
			if res := call(cookie, "POST", path, strings.NewReader(strings.Repeat("x", 33<<10))); res.Code != want {
				t.Fatalf("authorization status=%d, want %d", res.Code, want)
			}
		}
		const invalid = "请求参数格式无效"
		const enabled = "/admin/channels/ch/models/m/enabled"
		check(t, call(admin, "PATCH", enabled, strings.NewReader(`{"enabled":"bad"}`)), http.StatusBadRequest, invalid)
		check(t, call(admin, "PATCH", enabled, strings.NewReader(`{}`)), http.StatusBadRequest, "请提供 enabled")
		check(t, call(admin, "POST", path, strings.NewReader(protocol+" {}")), http.StatusBadRequest, invalid)
		check(t, call(admin, "POST", "/admin/channel-models/batch-reprice", strings.NewReader(`{}`)), http.StatusBadRequest, invalid)
	})
	t.Run("registration agreement at limit", func(t *testing.T) {
		agreement := strings.Repeat("字", 20_000)
		body := `{"enabled":true,"agreementContent":"` + agreement + `"}`
		res := call(admin, "PATCH", "/admin/settings/registration", io.MultiReader(strings.NewReader(body), strings.NewReader(strings.Repeat(" ", (64<<10)-len(body)))))
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), agreement) {
			t.Fatalf("registration status=%d, want accepted 20,000-character agreement", res.Code)
		}
	})
	t.Run("single model larger than 64 KiB", func(t *testing.T) {
		channel := model.ModelChannel{ID: "large-model", Scope: model.ChannelScopeSystem, Enabled: true, ModelsJSON: `[]`}
		if err := db.Create(&channel).Error; err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(service.ChannelModelRequest{
			ModelKey: "large-text", Capability: "text", Protocol: string(model.ChannelInterfaceChatCompletion),
			CapabilityConfig: service.DefaultModelCapabilityConfigForModel(string(model.ChannelInterfaceChatCompletion), "large-text"),
			PriceTiers:       []service.ChannelModelPriceTierRequest{{BillingMode: "fixed_request", PriceConfigured: true, UnitPriceMicrocredits: 12}},
		})
		if err != nil {
			t.Fatal(err)
		}
		res := call(admin, "POST", "/admin/channels/"+channel.ID+"/models", strings.NewReader(strings.Repeat(" ", (2<<20)-len(body))+string(body)))
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "large-text") {
			t.Fatalf("single model status=%d body=%s", res.Code, res.Body.String())
		}
	})
}
