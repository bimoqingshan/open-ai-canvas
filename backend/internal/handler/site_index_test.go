package handler

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yingce/backend/internal/database"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestRenderSiteMetadataDefaults(t *testing.T) {
	block := renderSiteMetadata("https://canvas.example", "/", nil)
	for _, want := range []string{
		`<title>影策</title>`,
		`<meta name="description" content="影策，面向 AI 影视与短剧创作的工作台。" />`,
		`<link rel="canonical" href="https://canvas.example/" />`,
		`<link rel="icon" href="/favicon.ico" sizes="any" />`,
		`<link rel="icon" href="/favicon-light.png" type="image/png" media="(prefers-color-scheme: light)" />`,
		`<link rel="icon" href="/favicon-dark.png" type="image/png" media="(prefers-color-scheme: dark)" />`,
		`<link rel="apple-touch-icon" href="/apple-touch-icon.png" />`,
	} {
		if !strings.Contains(block, want) {
			t.Fatalf("default metadata missing %q in:\n%s", want, block)
		}
	}
	if strings.Contains(block, "og:image") {
		t.Fatalf("default metadata must not advertise an image:\n%s", block)
	}
	if strings.Contains(block, "keywords") {
		t.Fatalf("default metadata must not advertise empty keywords:\n%s", block)
	}
}

func TestRenderSiteMetadataUsesConfiguredAppearance(t *testing.T) {
	appearance := &service.PublicAppearanceSetting{
		BrandName:      "蚁流",
		SEOTitle:       "蚁流工作台",
		SEODescription: "蚁流，面向短剧创作的工作台。",
		SEOKeywords:    "短剧, 影视",
		LogoConfigured: true,
		Revision:       "rev1",
	}
	appearance.ActiveSkin.Tokens.Light.Canvas = "#0f0f11"

	block := renderSiteMetadata("https://antflows.com", "/login", appearance)
	for _, want := range []string{
		`<title>蚁流工作台</title>`,
		`<meta property="og:site_name" content="蚁流" />`,
		`<meta name="keywords" content="短剧, 影视" />`,
		`<meta name="theme-color" content="#0f0f11" />`,
		`<link rel="canonical" href="https://antflows.com/login" />`,
		`<link rel="icon" href="/brand-icon?v=rev1" />`,
		`<meta property="og:image" content="https://antflows.com/brand-icon?v=rev1" />`,
	} {
		if !strings.Contains(block, want) {
			t.Fatalf("configured metadata missing %q in:\n%s", want, block)
		}
	}
	if strings.Contains(block, "影策") {
		t.Fatalf("configured metadata leaked the built-in brand:\n%s", block)
	}
	if strings.Contains(block, "favicon-light.png") || strings.Contains(block, "favicon-dark.png") {
		t.Fatalf("configured metadata must not mix in static theme icons:\n%s", block)
	}
}

func TestRenderSiteMetadataEscapesAppearanceCopy(t *testing.T) {
	appearance := &service.PublicAppearanceSetting{
		BrandName:      `"><script>alert(1)</script>`,
		SEOTitle:       `</title><script>alert(2)</script>`,
		SEODescription: `" onload="alert(3)`,
	}
	block := renderSiteMetadata("https://canvas.example", "/", appearance)
	for _, forbidden := range []string{"<script>", `onload="alert(3)`} {
		if strings.Contains(block, forbidden) {
			t.Fatalf("metadata did not escape %q:\n%s", forbidden, block)
		}
	}
	if !strings.Contains(block, "&lt;script&gt;") {
		t.Fatalf("expected escaped markup in:\n%s", block)
	}
}

func TestReplaceSiteMetadata(t *testing.T) {
	body := []byte("<head>\n" + siteMetadataStart + "\n<title>影策</title>\n" + siteMetadataEnd + "\n</head>")
	out := string(replaceSiteMetadata(body, "<title>蚁流</title>"))
	if !strings.Contains(out, "<title>蚁流</title>") {
		t.Fatalf("metadata block was not injected:\n%s", out)
	}
	if strings.Contains(out, "<title>影策</title>") {
		t.Fatalf("static default survived injection:\n%s", out)
	}
	if !strings.HasPrefix(out, "<head>") || !strings.HasSuffix(out, "</head>") {
		t.Fatalf("surrounding markup changed:\n%s", out)
	}
}

func TestReplaceSiteMetadataWithoutMarkersKeepsTemplate(t *testing.T) {
	body := []byte("<head><title>影策</title></head>")
	if out := replaceSiteMetadata(body, "<title>蚁流</title>"); string(out) != string(body) {
		t.Fatalf("template without markers must be served unchanged, got:\n%s", out)
	}
}

func TestJoinSiteOriginAndColorGuard(t *testing.T) {
	if got := joinSiteOrigin("", "/login"); got != "/login" {
		t.Fatalf("empty origin should keep relative path, got %q", got)
	}
	if got := joinSiteOrigin("https://canvas.example", "/"); got != "https://canvas.example/" {
		t.Fatalf("unexpected canonical %q", got)
	}
	for _, valid := range []string{"#fff", "#0f0f11", "#0f0f11ff"} {
		if !isSiteColor(valid) {
			t.Fatalf("expected %q to be a valid color", valid)
		}
	}
	for _, invalid := range []string{"", "red", "#12", "#gggggg", "rgb(0,0,0)"} {
		if isSiteColor(invalid) {
			t.Fatalf("expected %q to be rejected", invalid)
		}
	}
}

func TestSiteIndexHeadRoutes(t *testing.T) {
	t.Setenv("REDIS_URL", "")
	gin.SetMode(gin.TestMode)

	dir := t.TempDir()
	indexPath := filepath.Join(dir, "index.html")
	indexHTML := "<!doctype html><html><head>\n" + siteMetadataStart + "\n<title>影策</title>\n" + siteMetadataEnd + "\n</head><body></body></html>"
	if err := os.WriteFile(indexPath, []byte(indexHTML), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CANVAS_WEB_INDEX_PATH", indexPath)

	db, err := gorm.Open(sqlite.Open("file:site-index-head-routes?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "resources"), 0o750); err != nil {
		t.Fatal(err)
	}
	pngBytes := []byte("\x89PNG\r\n\x1a\nfake-png-payload")
	if err := os.WriteFile(filepath.Join(dir, "resources", "brand-logo.png"), pngBytes, 0o640); err != nil {
		t.Fatal(err)
	}
	logo := model.Resource{
		ID:        "brand-logo-res",
		UserID:    "admin",
		Kind:      "image",
		Status:    model.ResourceStatusReady,
		Provider:  "local",
		ObjectKey: "brand-logo.png",
		MimeType:  "image/png",
		Size:      int64(len(pngBytes)),
	}
	if err := db.Create(&logo).Error; err != nil {
		t.Fatal(err)
	}
	svc := service.New(repository.New(db), dir)
	t.Cleanup(func() { _ = svc.Close() })

	admin := &model.User{ID: "admin", Role: model.UserRoleAdmin, Status: model.UserStatusActive}
	setting, err := svc.AdminAppearance(admin)
	if err != nil {
		t.Fatal(err)
	}
	setting.LogoResourceID = logo.ID
	if _, err := svc.UpdateAppearance(admin, setting.AppearanceSetting); err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	RegisterSiteIndexRoutes(router, svc)

	for _, tc := range []struct {
		path            string
		wantContentType string
	}{
		{path: "/", wantContentType: "text/html"},
		{path: "/index.html", wantContentType: "text/html"},
		{path: "/brand-icon", wantContentType: "image/png"},
	} {
		req := httptest.NewRequest(http.MethodHead, tc.path, nil)
		req.Host = "canvas.example"
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("HEAD %s status=%d, want 200 (body=%q)", tc.path, rec.Code, rec.Body.String())
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("HEAD %s returned non-empty body (%d bytes)", tc.path, rec.Body.Len())
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, tc.wantContentType) {
			t.Fatalf("HEAD %s Content-Type=%q, want substring %q", tc.path, ct, tc.wantContentType)
		}
	}
}
