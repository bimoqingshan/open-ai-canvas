package handler

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
)

func TestRegisterCanvasAPIExposesOpenAPIAndProjects(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	RegisterCanvasAPI(router.Group("/api"), &service.Service{})

	wanted := map[string]bool{
		"POST /api/agent/quote":                                             false,
		"POST /api/agent/analyze":                                           false,
		"POST /api/agent/recommend":                                         false,
		"POST /api/agent/generate":                                          false,
		"POST /api/agent/generate/stream":                                   false,
		"GET /api/openapi.yaml":                                             false,
		"GET /api/auth/settings":                                            false,
		"POST /api/auth/login":                                              false,
		"POST /api/auth/register":                                           false,
		"GET /api/admin/settings/captcha":                                   false,
		"PATCH /api/admin/settings/captcha":                                 false,
		"GET /api/admin/settings/database-backup":                           false,
		"PATCH /api/admin/settings/database-backup":                         false,
		"POST /api/admin/settings/database-backup/test-storage":             false,
		"POST /api/admin/database-backups/key":                              false,
		"GET /api/admin/database-backups/key/download":                      false,
		"POST /api/admin/database-backups":                                  false,
		"GET /api/admin/database-backups":                                   false,
		"POST /api/admin/database-backups/:id/cancel":                       false,
		"GET /api/admin/database-backups/:id/download":                      false,
		"GET /api/workbench/tools":                                          false,
		"GET /api/workbench/tasks":                                          false,
		"POST /api/workbench/tasks":                                         false,
		"GET /api/projects":                                                 false,
		"POST /api/dramas/:id/jobs/:jobId/cancel":                           false,
		"POST /api/dramas/:id/episodes/:episodeId/rewrite":                  false,
		"GET /api/teams":                                                    false,
		"GET /api/teams/credit-overview":                                    false,
		"POST /api/teams/:teamId/groups":                                    false,
		"POST /api/team-invitations/:id/accept":                             false,
		"GET /api/teams/:teamId/wallet":                                     false,
		"POST /api/teams/:teamId/asset-publications":                        false,
		"POST /api/teams/:teamId/workspace/tasks/quote":                     false,
		"PATCH /api/teams/:teamId/workspace/canvas-projects/:id/operations": false,
		"GET /api/teams/:teamId/workspace/assets":                           false,
		"POST /api/tasks":                                                   false,
		"GET /api/voice-profiles/library":                                   false,
		"POST /api/voice-profiles/sync":                                     false,
		"POST /api/voice-profiles/operations":                               false,
		"PUT /api/voice-profiles/rates":                                     false,
		"POST /api/tasks/:id/recover-media":                                 false,
		"GET /api/resources":                                                false,
		"GET /api/resources/:id/image-grid":                                 false,
		"GET /api/teams/:teamId/workspace/resources/:id/image-grid":         false,
		"POST /api/dramas/:id/cast/spreadsheet-import":                      false,
		"GET /api/skills/presets":                                           false,
		"GET /api/agent/skills/usage":                                       false,
		"GET /api/admin/request-protocols":                                  false,
		"POST /api/admin/request-protocols":                                 false,
		"POST /api/admin/request-protocols/check":                           false,
	}
	for _, route := range router.Routes() {
		key := route.Method + " " + route.Path
		if _, exists := wanted[key]; exists {
			wanted[key] = true
		}
	}
	for route, found := range wanted {
		if !found {
			t.Errorf("route %s is not registered", route)
		}
	}

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/openapi.yaml", nil))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "openapi: 3.0.3") || !strings.Contains(recorder.Body.String(), "url: /api") {
		t.Fatalf("openapi.yaml status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("openapi.yaml Cache-Control=%q, want no-store", got)
	}

	t.Setenv("CANVAS_EXPOSE_OPENAPI", "false")
	hidden := httptest.NewRecorder()
	router.ServeHTTP(hidden, httptest.NewRequest(http.MethodGet, "/api/openapi.yaml", nil))
	if hidden.Code != http.StatusNotFound {
		t.Fatalf("openapi.yaml with CANVAS_EXPOSE_OPENAPI=false status=%d, want 404", hidden.Code)
	}

	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/skills/presets", nil))
	if recorder.Code != http.StatusUnauthorized || strings.Contains(recorder.Body.String(), `"presets"`) {
		t.Fatalf("skills presets status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestRequestOriginPrefersPublicBaseURL(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/origin", func(c *gin.Context) {
		ok(c, gin.H{"origin": requestOrigin(c)})
	})

	t.Setenv("CANVAS_PUBLIC_BASE_URL", "https://trusted.example.com/subpath")
	req := httptest.NewRequest(http.MethodGet, "/origin", nil)
	req.Host = "evil.attacker.invalid"
	req.Header.Set("X-Forwarded-Proto", "http")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `"https://trusted.example.com"`) {
		t.Fatalf("requestOrigin ignored CANVAS_PUBLIC_BASE_URL: %s", rec.Body.String())
	}

	t.Setenv("CANVAS_PUBLIC_BASE_URL", "")
	req2 := httptest.NewRequest(http.MethodGet, "/origin", nil)
	req2.RemoteAddr = "127.0.0.1:1234"
	req2.Host = "studio.example.com"
	req2.Header.Set("X-Forwarded-Proto", "https")
	rec2 := httptest.NewRecorder()
	engine.ServeHTTP(rec2, req2)
	if !strings.Contains(rec2.Body.String(), `"https://studio.example.com"`) {
		t.Fatalf("requestOrigin fallback mismatch: %s", rec2.Body.String())
	}

	req3 := httptest.NewRequest(http.MethodGet, "/origin", nil)
	req3.RemoteAddr = "203.0.113.5:1234"
	req3.Host = "studio.example.com"
	req3.Header.Set("X-Forwarded-Proto", "https")
	rec3 := httptest.NewRecorder()
	engine.ServeHTTP(rec3, req3)
	if !strings.Contains(rec3.Body.String(), `"http://studio.example.com"`) {
		t.Fatalf("untrusted peer spoofed X-Forwarded-Proto: %s", rec3.Body.String())
	}
}

func TestDefaultRequestBodyLimitMiddlewareRejectsSpoofedContentTypeAndAllowsLargeRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	api := engine.Group("/api")
	api.Use(DefaultRequestBodyLimitMiddleware(64))

	readBodyErr := func(c *gin.Context) {
		_, err := io.ReadAll(c.Request.Body)
		if err != nil {
			c.String(http.StatusRequestEntityTooLarge, err.Error())
			return
		}
		c.Status(http.StatusOK)
	}
	api.POST("/auth/login", readBodyErr)
	api.POST("/diagnostics/preview", readBodyErr)
	api.POST("/linghua/mcp", readBodyErr)
	api.POST("/linghua/cli/dramas", readBodyErr)
	api.POST("/linghua/cli/generate", readBodyErr)
	api.POST("/linghua/cli/canvases", readBodyErr)
	api.POST("/auth/profile/avatar", readBodyErr)
	api.POST("/feedbacks/attachments", readBodyErr)
	api.POST("/projects/:id/units/import", readBodyErr)
	api.POST("/creation-runs/:id/canvas-commit", readBodyErr)
	api.PUT("/assets/:id", readBodyErr)
	api.POST("/plugins", readBodyErr)
	api.POST("/plugins/eagle/items", readBodyErr)
	api.PUT("/plugins/:id/activation", readBodyErr)
	api.POST("/plugins/:id/enable", readBodyErr)
	api.POST("/plugins/:id/disable", readBodyErr)
	api.DELETE("/assets/:id", readBodyErr)

	oversized := bytes.Repeat([]byte("a"), 128)
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/auth/login"},
		{http.MethodPut, "/api/plugins/sample/activation"},
		{http.MethodPost, "/api/plugins/sample/enable"},
		{http.MethodPost, "/api/plugins/sample/disable"},
		{http.MethodDelete, "/api/assets/sample"},
	} {
		for _, ct := range []string{"application/json", "application/octet-stream", "multipart/form-data; boundary=xyz"} {
			req := httptest.NewRequest(tc.method, tc.path, bytes.NewReader(oversized))
			req.Header.Set("Content-Type", ct)
			rec := httptest.NewRecorder()
			engine.ServeHTTP(rec, req)
			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("%s %s with Content-Type=%q got status=%d, want 413", tc.method, tc.path, ct, rec.Code)
			}
		}
	}

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/diagnostics/preview"},
		{http.MethodPost, "/api/linghua/mcp"},
		{http.MethodPost, "/api/linghua/cli/dramas"},
		{http.MethodPost, "/api/linghua/cli/generate"},
		{http.MethodPost, "/api/linghua/cli/canvases"},
		{http.MethodPost, "/api/auth/profile/avatar"},
		{http.MethodPost, "/api/feedbacks/attachments"},
		{http.MethodPost, "/api/projects/p1/units/import"},
		{http.MethodPost, "/api/creation-runs/run-1/canvas-commit"},
		{http.MethodPut, "/api/assets/a1"},
		{http.MethodPost, "/api/plugins"},
		{http.MethodPost, "/api/plugins/eagle/items"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewReader(oversized))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s got status=%d, want 200 (route should manage its own larger limit)", tc.method, tc.path, rec.Code)
		}
	}

	if !isAdminUploadRoute("/admin/skills/:id/files") {
		t.Fatal("expected /admin/skills/:id/files to be treated as an admin upload route")
	}
}
