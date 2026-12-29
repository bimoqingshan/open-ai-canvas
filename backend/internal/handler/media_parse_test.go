package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"yingce/backend/internal/model"
	"yingce/backend/internal/service"
)

func TestMediaParseRoutes(t *testing.T) {
	router, svc, _, _ := newDiscoverHandlerTestRouter(t)
	RegisterWorkbenchRoutes(router.Group("/api"), svc)
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/public/media-parse", http.StatusOK},
		{"POST", "/workbench/media-parse", http.StatusUnauthorized},
		{"GET", "/admin/workbench/media-parse", http.StatusUnauthorized},
		{"PUT", "/admin/workbench/media-parse", http.StatusUnauthorized},
		{"POST", "/admin/workbench/media-parse/test", http.StatusUnauthorized},
		{"GET", "/admin/workbench/media-parse/logs", http.StatusUnauthorized},
	} {
		res := httptest.NewRecorder()
		router.ServeHTTP(res, httptest.NewRequest(tc.method, "/api"+tc.path, nil))
		if res.Code != tc.status {
			t.Fatalf("%s %s: %d %s", tc.method, tc.path, res.Code, res.Body.String())
		}
		if tc.status == 200 && (res.Header().Get("Cache-Control") != "no-store" || !strings.Contains(res.Body.String(), `"enabled":false`) || strings.Contains(res.Body.String(), "endpoint") || strings.Contains(res.Body.String(), "secret")) {
			t.Fatal(res.Body.String())
		}
	}
}

func TestMediaParseSessionAndBilling(t *testing.T) {
	t.Setenv("REDIS_URL", "")
	t.Setenv("CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS", "127.0.0.1")
	router, svc, db, _ := newDiscoverHandlerTestRouter(t)
	RegisterWorkbenchRoutes(router.Group("/api"), svc)
	for _, role := range []model.UserRole{model.UserRoleAdmin, model.UserRoleUser} {
		if err := db.Create(&model.User{ID: string(role), Username: string(role), Role: role, Status: model.UserStatusActive}).Error; err != nil {
			t.Fatal(err)
		}
	}
	admin := testSessionCookie(t, db, string(model.UserRoleAdmin))
	user := testSessionCookie(t, db, string(model.UserRoleUser))
	if err := db.Create(&model.CreditAccount{UserID: string(model.UserRoleUser), AvailableMicrocredits: 100000}).Error; err != nil {
		t.Fatal(err)
	}
	request := func(cookie *http.Cookie, method, path, body string, status int) string {
		t.Helper()
		req := httptest.NewRequest(method, "/api"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != status {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, res.Code, status, res.Body.String())
		}
		return res.Body.String()
	}

	const settingsPath = "/admin/workbench/media-parse"
	const submitPath = "/workbench/media-parse"
	const submission = `{"text":"文案 https://v.douyin.com/example","submission":"parser-session-00001","priceMicrocredits":100000}`
	request(user, "GET", settingsPath, "", http.StatusForbidden)
	request(user, "PUT", settingsPath, "{}", http.StatusForbidden)
	request(user, "POST", settingsPath+"/test", "{}", http.StatusForbidden)
	request(user, "GET", settingsPath+"/logs", "", http.StatusForbidden)
	request(user, "POST", submitPath, submission, http.StatusForbidden)
	request(user, "POST", submitPath, submission+"{}", http.StatusBadRequest)
	request(user, "POST", submitPath, strings.Repeat(" ", 32<<10)+submission, http.StatusBadRequest)
	if body := request(user, "POST", submitPath, `{"unexpectedField":"value"}`, http.StatusBadRequest); strings.Contains(body, "unexpectedField") {
		t.Fatal("decoder details leaked")
	}

	var calls atomic.Int32
	parser := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "POST" || r.URL.Path != "/api/v1/parse" {
			t.Error("unexpected parser request")
		}
		fmt.Fprint(w, `{"retcode":200,"succ":true,"data":{"platform":"抖音","video_url":"https://cdn.example.org/video"}}`)
	}))
	defer parser.Close()
	var config struct {
		Data service.MediaParseSettingsRequest `json:"data"`
	}
	initial := request(admin, "GET", settingsPath, "", http.StatusOK)
	if err := json.Unmarshal([]byte(initial), &config); err != nil {
		t.Fatal(err)
	}
	config.Data.Settings.Enabled = true
	config.Data.Settings.Endpoint = parser.URL + "/api/v1/parse"
	raw, err := json.Marshal(config.Data)
	if err != nil {
		t.Fatal(err)
	}
	request(admin, "PUT", settingsPath, string(raw), http.StatusOK)
	public := request(nil, "GET", "/public/media-parse", "", http.StatusOK)
	if !strings.Contains(public, `"priceMicrocredits":100000`) || strings.Contains(public, parser.URL) {
		t.Fatal("unexpected public price or connection data")
	}
	result := request(user, "POST", submitPath, submission, http.StatusOK)
	if !strings.Contains(result, `"chargedMicrocredits":100000`) || !strings.Contains(result, "cdn.example.org") {
		t.Fatal("missing user result or charge")
	}
	request(user, "POST", submitPath, submission, http.StatusConflict)
	request(user, "POST", submitPath, strings.Replace(submission, "00001", "00002", 1), http.StatusPaymentRequired)
	logs := request(admin, "GET", settingsPath+"/logs?status=success", "", http.StatusOK)
	if calls.Load() != 1 || !strings.Contains(logs, `"total":1`) || strings.Contains(logs, "douyin.com") || strings.Contains(logs, "cdn.example.org") {
		t.Fatal("unexpected call count or log data")
	}
}
