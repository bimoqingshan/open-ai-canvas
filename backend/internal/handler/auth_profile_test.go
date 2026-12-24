package handler

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"yingce/backend/internal/auth"
	"yingce/backend/internal/database"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
	"yingce/backend/internal/service"
)

func profileHandlerFixture(t *testing.T) (*gin.Engine, *gorm.DB, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	db, err := gorm.Open(sqlite.Open(filepath.Join(dir, "fixture.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("old-password")
	if err != nil {
		t.Fatal(err)
	}
	user := model.User{ID: "profile-user", Username: "profile-user", DisplayName: "Creator", Role: model.UserRoleUser, Status: model.UserStatusActive, PasswordHash: hash}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&[]model.AuthSession{
		{ID: "profile-session", UserID: user.ID, TokenHash: auth.HashToken("fixture-token"), ExpiresAt: time.Now().Add(time.Hour)},
		{ID: "profile-other-session", UserID: user.ID, TokenHash: auth.HashToken("other-token"), ExpiresAt: time.Now().Add(time.Hour)},
	}).Error; err != nil {
		t.Fatal(err)
	}
	svc := service.New(repository.New(db), dir)
	ConfigureRuntime(svc)
	t.Cleanup(func() { ConfigureRuntime(nil); svc.Close(); sqlDB, _ := db.DB(); _ = sqlDB.Close() })
	router := gin.New()
	RegisterAuthRoutes(router.Group("/api"), svc)
	return router, db, "profile-session.fixture-token"
}

func profileRequest(router http.Handler, method, path, body, cookie string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: cookie})
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestProfileRoutesRejectAnonymousBeforeMutation(t *testing.T) {
	router, _, _ := profileHandlerFixture(t)
	for _, route := range []struct{ method, path string }{
		{"GET", "/api/auth/profile"}, {"PATCH", "/api/auth/profile"}, {"PUT", "/api/auth/profile/avatar"},
		{"DELETE", "/api/auth/profile/avatar"}, {"GET", "/api/auth/profile/avatar/profile-user"},
		{"POST", "/api/auth/profile/avatar/default"},
		{"POST", "/api/auth/profile/password"}, {"POST", "/api/auth/profile/email-code"},
		{"POST", "/api/auth/profile/email"}, {"GET", "/api/auth/profile/linuxdo/start"},
	} {
		rec := profileRequest(router, route.method, route.path, "{}", "")
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s returned %d", route.method, route.path, rec.Code)
		}
	}
}

func TestSessionRestoresUserWithLegacyAgentHistoryQuota(t *testing.T) {
	router, db, cookie := profileHandlerFixture(t)
	setting := model.SystemSetting{Key: model.RuntimePolicySettingKey, ValueJSON: `{"resource":{"agentHistoryMB":50000},"task":{"activeTaskLimit":17}}`}
	if err := db.Create(&setting).Error; err != nil {
		t.Fatal(err)
	}
	response := profileRequest(router, http.MethodGet, "/api/auth/session", "", cookie)
	var session struct {
		Code int
		Data struct {
			User          struct{ ID string }
			RuntimeLimits struct{ ActiveTaskLimit int }
		}
	}
	if err := json.Unmarshal(response.Body.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || session.Code != 0 || session.Data.User.ID != "profile-user" || session.Data.RuntimeLimits.ActiveTaskLimit != 17 {
		t.Fatalf("restore session: status=%d payload=%+v", response.Code, session)
	}
}

func TestProfilePasswordHTTPRevokesSessionsAndClearsCookie(t *testing.T) {
	router, db, cookie := profileHandlerFixture(t)
	wrong := profileRequest(router, "POST", "/api/auth/profile/password", `{"currentPassword":"wrong-password","newPassword":"new-password"}`, cookie)
	if wrong.Code != 401 {
		t.Fatalf("wrong password status %d: %s", wrong.Code, wrong.Body.String())
	}
	var count int64
	db.Model(&model.AuthSession{}).Count(&count)
	if count != 2 {
		t.Fatalf("failed change revoked sessions: %d", count)
	}
	rec := profileRequest(router, "POST", "/api/auth/profile/password", `{"currentPassword":"old-password","newPassword":"new-password"}`, cookie)
	if rec.Code != 200 {
		t.Fatalf("change status %d: %s", rec.Code, rec.Body.String())
	}
	cleared := false
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.SessionCookieName && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("successful change did not clear login cookie")
	}
	var user model.User
	db.First(&user, "id = ?", "profile-user")
	if bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte("new-password")) != nil {
		t.Fatal("new password not persisted")
	}
	db.Model(&model.AuthSession{}).Count(&count)
	if count != 0 {
		t.Fatalf("sessions remain after change: %d", count)
	}
	if status := profileRequest(router, "GET", "/api/auth/profile", "", cookie).Code; status != 401 {
		t.Fatalf("old cookie still accepted: %d", status)
	}
}

func TestProfilePasswordRejectsOversizedUTF8WithoutRevokingSessions(t *testing.T) {
	router, db, cookie := profileHandlerFixture(t)
	body, err := json.Marshal(map[string]string{"currentPassword": "old-password", "newPassword": strings.Repeat("密", 25)})
	if err != nil {
		t.Fatal(err)
	}
	rec := profileRequest(router, "POST", "/api/auth/profile/password", string(body), cookie)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized UTF-8 password status %d, want 400", rec.Code)
	}
	var count int64
	if err := db.Model(&model.AuthSession{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("invalid password revoked sessions: %d", count)
	}
}

func TestProfileDefaultAvatarSelectionPersistsAndRejectsUnknownPreset(t *testing.T) {
	router, db, cookie := profileHandlerFixture(t)
	invalid := profileRequest(router, "POST", "/api/auth/profile/avatar/default", `{"preset":"unsupported"}`, cookie)
	if invalid.Code != 400 {
		t.Fatalf("unknown preset status %d", invalid.Code)
	}
	valid := profileRequest(router, "POST", "/api/auth/profile/avatar/default", `{"preset":"cat"}`, cookie)
	if valid.Code != 200 {
		t.Fatalf("selection status %d: %s", valid.Code, valid.Body.String())
	}
	var user model.User
	if err := db.First(&user, "id = ?", "profile-user").Error; err != nil {
		t.Fatal(err)
	}
	if user.AvatarMode != "default" || user.AvatarPreset != "cat" || user.AvatarVersion != "" {
		t.Fatal("selected default was not persisted")
	}
	reloaded := profileRequest(router, "GET", "/api/auth/profile", "", cookie)
	if reloaded.Code != 200 || !strings.Contains(reloaded.Body.String(), `"avatarPreset":"cat"`) {
		t.Fatalf("reloaded profile lost selection: %d", reloaded.Code)
	}
}

func TestProfileAvatarHTTPPersistsServesAndRestoresDefault(t *testing.T) {
	router, db, cookie := profileHandlerFixture(t)
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", "avatar.png")
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(part, image.NewNRGBA(image.Rect(0, 0, 40, 20))); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("PUT", "/api/auth/profile/avatar", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: cookie})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("upload status %d: %s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Data struct {
			User struct {
				AvatarURL string `json:"avatarUrl"`
			} `json:"user"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(envelope.Data.User.AvatarURL, "/api/auth/profile/avatar/profile-user?v=") {
		t.Fatalf("missing versioned avatar URL: %s", envelope.Data.User.AvatarURL)
	}
	content := profileRequest(router, "GET", envelope.Data.User.AvatarURL, "", cookie)
	etag := content.Header().Get("ETag")
	if content.Code != 200 || content.Header().Get("Content-Type") != "image/png" || content.Header().Get("Cache-Control") != "private, max-age=86400" || etag == "" {
		t.Fatalf("avatar response %d %v", content.Code, content.Header())
	}
	revalidatedReq := httptest.NewRequest("GET", envelope.Data.User.AvatarURL, nil)
	revalidatedReq.Header.Set("If-None-Match", etag)
	revalidatedReq.AddCookie(&http.Cookie{Name: service.SessionCookieName, Value: cookie})
	revalidated := httptest.NewRecorder()
	router.ServeHTTP(revalidated, revalidatedReq)
	if revalidated.Code != http.StatusNotModified {
		t.Fatalf("revalidated avatar status %d, want 304", revalidated.Code)
	}
	if foreign := profileRequest(router, "GET", "/api/auth/profile/avatar/other-user", "", cookie); foreign.Code != 403 {
		t.Fatalf("foreign avatar status %d", foreign.Code)
	}
	reset := profileRequest(router, "DELETE", "/api/auth/profile/avatar", "", cookie)
	if reset.Code != 200 {
		t.Fatalf("reset avatar status %d: %s", reset.Code, reset.Body.String())
	}
	var user model.User
	db.First(&user, "id = ?", "profile-user")
	if user.AvatarMode != "default" || user.AvatarVersion != "" {
		t.Fatalf("default not persisted: %q", user.AvatarMode)
	}
}

func TestProfileLinuxDOReauthStartSetsStateCookieAndSecurityHeaders(t *testing.T) {
	router, db, cookie := profileHandlerFixture(t)
	if err := db.Create(&model.UserIdentity{
		ID: "ident-ld-1", UserID: "profile-user", Provider: "linuxdo", Subject: "ld-sub-1", ProviderUsername: "lduser",
	}).Error; err != nil {
		t.Fatal(err)
	}
	settingJSON := `{"enabled":true,"clientId":"cid","clientSecret":"csec","authorizationUrl":"https://connect.linux.do/oauth2/authorize","tokenUrl":"https://connect.linux.do/oauth2/token","userInfoUrl":"https://connect.linux.do/api/user","redirectUrl":"https://app.example.com/api/auth/linuxdo/callback","scopes":["user"]}`
	if err := db.Create(&model.SystemSetting{Key: "linuxdo_oauth", ValueJSON: settingJSON}).Error; err != nil {
		t.Fatal(err)
	}
	rec := profileRequest(router, http.MethodGet, "/api/auth/profile/linuxdo/start", "", cookie)
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, body = %s, want 302", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}
	if rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", rec.Header().Get("Referrer-Policy"))
	}
	location := rec.Header().Get("Location")
	parsed, err := url.Parse(location)
	if err != nil {
		t.Fatalf("parse Location %q: %v", location, err)
	}
	wantState := parsed.Query().Get("state")
	if wantState == "" {
		t.Fatalf("Location %q missing state query param", location)
	}
	var gotCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == linuxdoStateCookie {
			gotCookie = c
			break
		}
	}
	if gotCookie == nil || gotCookie.Value != wantState || !gotCookie.HttpOnly || gotCookie.MaxAge != 600 {
		t.Fatalf("state cookie = %+v, want value=%q HttpOnly MaxAge=600", gotCookie, wantState)
	}
}

func TestProfileDisplayNameHTTPUpdatesAndValidates(t *testing.T) {
	router, db, cookie := profileHandlerFixture(t)
	for _, body := range []string{`{"displayName":""}`, `{"displayName":"   "}`, `{"displayName":"bad\nname"}`} {
		rec := profileRequest(router, http.MethodPatch, "/api/auth/profile", body, cookie)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid displayName %s returned %d: %s", body, rec.Code, rec.Body.String())
		}
	}
	longBody, err := json.Marshal(map[string]string{"displayName": strings.Repeat("字", 41)})
	if err != nil {
		t.Fatal(err)
	}
	if rec := profileRequest(router, http.MethodPatch, "/api/auth/profile", string(longBody), cookie); rec.Code != http.StatusBadRequest {
		t.Fatalf("overlong displayName returned %d: %s", rec.Code, rec.Body.String())
	}
	rec := profileRequest(router, http.MethodPatch, "/api/auth/profile", `{"displayName":"  导演小王  "}`, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/auth/profile status %d: %s", rec.Code, rec.Body.String())
	}
	var user model.User
	if err := db.First(&user, "id = ?", "profile-user").Error; err != nil {
		t.Fatal(err)
	}
	if user.DisplayName != "导演小王" {
		t.Fatalf("persisted displayName = %q, want %q", user.DisplayName, "导演小王")
	}
	reloaded := profileRequest(router, http.MethodGet, "/api/auth/profile", "", cookie)
	if reloaded.Code != http.StatusOK || !strings.Contains(reloaded.Body.String(), `"displayName":"导演小王"`) {
		t.Fatalf("reloaded profile lost displayName: status=%d body=%s", reloaded.Code, reloaded.Body.String())
	}
}
