package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"yingce/backend/internal/database"
	"yingce/backend/internal/repository"
	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
)

func TestEnsureBuiltinWorkbenchCatalogStartupWiring(t *testing.T) {
	db, err := database.Open(database.Config{Driver: "sqlite", DSN: "file:workbench-startup?mode=memory&cache=shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	svc := service.New(repository.New(db), t.TempDir())
	if err := ensureBuiltinWorkbenchCatalog(svc); err != nil {
		t.Fatal(err)
	}
	tools, err := repository.New(db).WorkbenchTools("image", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) == 0 {
		t.Fatal("startup initializer did not publish image workbench tools")
	}
}

func TestAllowedOriginWildcard(t *testing.T) {
	t.Setenv("CANVAS_CORS_ORIGINS", "*")
	context, _ := gin.CreateTestContext(httptest.NewRecorder())
	context.Request = httptest.NewRequest("GET", "http://backend/api/health", nil)
	if !allowedOrigin(context, "https://example.com") {
		t.Fatal("wildcard CORS should allow a valid HTTPS origin")
	}
	if allowedOrigin(context, "ftp://example.com") {
		t.Fatal("wildcard CORS should reject non-HTTP origins")
	}
}

func TestEnvironmentParsers(t *testing.T) {
	t.Setenv("CANVAS_AUTO_MIGRATE", "false")
	value, err := envBool("CANVAS_AUTO_MIGRATE", true)
	if err != nil || value {
		t.Fatalf("envBool = %v, %v", value, err)
	}
	t.Setenv("CANVAS_SHUTDOWN_TIMEOUT", "45s")
	duration, err := envDuration("CANVAS_SHUTDOWN_TIMEOUT", time.Minute)
	if err != nil || duration != 45*time.Second {
		t.Fatalf("envDuration = %v, %v", duration, err)
	}
}

func TestAllowedOriginUsesForwardedHost(t *testing.T) {
	t.Setenv("CANVAS_CORS_ORIGINS", "")
	context, _ := gin.CreateTestContext(httptest.NewRecorder())
	context.Request = httptest.NewRequest("GET", "http://backend/api/health", nil)
	context.Request.RemoteAddr = "127.0.0.1:12345"
	context.Request.Header.Set("X-Forwarded-Host", "spoofed.example.com, canvas.example.com")
	if !allowedOrigin(context, "https://canvas.example.com") {
		t.Fatal("rightmost forwarded public host from trusted proxy should be treated as same-origin")
	}
	if allowedOrigin(context, "https://spoofed.example.com") {
		t.Fatal("leftmost spoofed forwarded host should be rejected")
	}
}

func TestAllowedOriginIgnoresSpoofedForwardedHostFromUntrustedPeer(t *testing.T) {
	t.Setenv("CANVAS_CORS_ORIGINS", "")
	t.Setenv("CANVAS_TRUSTED_PROXIES", "")
	context, _ := gin.CreateTestContext(httptest.NewRecorder())
	context.Request = httptest.NewRequest("GET", "http://backend/api/health", nil)
	context.Request.RemoteAddr = "198.51.100.10:54321"
	context.Request.Header.Set("X-Forwarded-Host", "evil.example.com")
	if allowedOrigin(context, "https://evil.example.com") {
		t.Fatal("untrusted peer must not spoof X-Forwarded-Host for credentialed CORS")
	}
}

func TestParseCORSPolicyNormalizesConfiguredOrigins(t *testing.T) {
	policy, err := parseCORSPolicy(" https://Canvas.example.com/ , http://localhost:3000 ")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := policy.origins["https://canvas.example.com"]; !ok {
		t.Fatal("configured origin was not normalized")
	}
	if _, ok := policy.origins["http://localhost:3000"]; !ok {
		t.Fatal("configured port was not preserved")
	}
}

func TestParseCORSPolicyRejectsNonOriginValue(t *testing.T) {
	if _, err := parseCORSPolicy("https://example.com/app"); err == nil {
		t.Fatal("path-bearing CORS value should be rejected")
	}
	if _, err := parseCORSPolicy("ftp://example.com"); err == nil {
		t.Fatal("non-HTTP CORS value should be rejected")
	}
}

func TestAllowedOriginConfiguredListDoesNotFallbackToArbitraryLocalhost(t *testing.T) {
	t.Setenv("CANVAS_CORS_ORIGINS", "https://app.example.com")
	context, _ := gin.CreateTestContext(httptest.NewRecorder())
	context.Request = httptest.NewRequest("GET", "http://backend/api/health", nil)
	if allowedOrigin(context, "http://localhost:3000") {
		t.Fatal("configured CORS list should disable the implicit localhost fallback")
	}
}

func TestRedactCanvasSharePath(t *testing.T) {
	got := redactCanvasSharePath("/api/public/canvas-shares/private-token/resources/resource-1/file")
	if got != "/api/public/canvas-shares/:token/resources/resource-1/file" {
		t.Fatalf("unexpected redacted path: %s", got)
	}
	if got := redactCanvasSharePath("/api/tasks"); got != "/api/tasks" {
		t.Fatalf("unrelated path changed: %s", got)
	}
}

func TestCORSScopedToAPIRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("CANVAS_CORS_ORIGINS", "")
	mw, err := cors()
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.Use(mw)
	router.GET("/", func(c *gin.Context) { c.String(http.StatusOK, "home") })
	router.GET("/api/health", func(c *gin.Context) { c.String(http.StatusOK, "ok") })

	// Non-API route should not emit Access-Control-* headers.
	homeRec := httptest.NewRecorder()
	router.ServeHTTP(homeRec, httptest.NewRequest(http.MethodGet, "https://linghua.tv/", nil))
	if homeRec.Code != http.StatusOK || homeRec.Header().Get("Access-Control-Allow-Headers") != "" {
		t.Fatalf("GET / leaked CORS headers: code=%d allow-headers=%q", homeRec.Code, homeRec.Header().Get("Access-Control-Allow-Headers"))
	}

	// API GET without Origin should not emit Access-Control-Allow-Headers.
	apiNoOrigin := httptest.NewRecorder()
	router.ServeHTTP(apiNoOrigin, httptest.NewRequest(http.MethodGet, "https://linghua.tv/api/health", nil))
	if apiNoOrigin.Code != http.StatusOK || apiNoOrigin.Header().Get("Access-Control-Allow-Headers") != "" {
		t.Fatalf("GET /api/health without Origin leaked allow-headers: code=%d hdr=%q", apiNoOrigin.Code, apiNoOrigin.Header().Get("Access-Control-Allow-Headers"))
	}

	// Disallowed Origin on /api/* returns 403.
	evilRec := httptest.NewRecorder()
	evilReq := httptest.NewRequest(http.MethodGet, "https://linghua.tv/api/health", nil)
	evilReq.Header.Set("Origin", "https://evil.example.com")
	router.ServeHTTP(evilRec, evilReq)
	if evilRec.Code != http.StatusForbidden {
		t.Fatalf("disallowed Origin status = %d, want 403", evilRec.Code)
	}

	// Same-origin OPTIONS preflight returns 204 with Allow-Headers and Allow-Methods.
	optRec := httptest.NewRecorder()
	optReq := httptest.NewRequest(http.MethodOptions, "https://linghua.tv/api/health", nil)
	optReq.Host = "linghua.tv"
	optReq.Header.Set("Origin", "https://linghua.tv")
	router.ServeHTTP(optRec, optReq)
	if optRec.Code != http.StatusNoContent || optRec.Header().Get("Access-Control-Allow-Headers") == "" || optRec.Header().Get("Access-Control-Allow-Methods") == "" {
		t.Fatalf("OPTIONS preflight failed: code=%d headers=%v", optRec.Code, optRec.Header())
	}
}
