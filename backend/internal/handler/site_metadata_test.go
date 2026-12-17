package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestBuildSitemap(t *testing.T) {
	body, err := buildSitemap("https://canvas.example", []string{"/", "/welcome"})
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if !strings.HasPrefix(text, "<?xml version=\"1.0\" encoding=\"UTF-8\"?>") {
		t.Fatalf("sitemap missing XML header: %q", text)
	}
	for _, want := range []string{"https://canvas.example/", "https://canvas.example/welcome", "sitemaps.org/schemas/sitemap/0.9"} {
		if !strings.Contains(text, want) {
			t.Fatalf("sitemap missing %q: %s", want, text)
		}
	}
}

func TestBuildRobots(t *testing.T) {
	text := buildRobots("https://canvas.example")
	for _, want := range []string{"Allow: /", "Disallow: /api/", "Disallow: /admin", "Sitemap: https://canvas.example/sitemap.xml"} {
		if !strings.Contains(text, want) {
			t.Fatalf("robots missing %q: %s", want, text)
		}
	}
}

func TestSiteMetadataRoutesSetVaryHost(t *testing.T) {
	t.Setenv("REDIS_URL", "")
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.SystemSetting{}); err != nil {
		t.Fatal(err)
	}
	svc := service.New(repository.New(db), t.TempDir())
	t.Cleanup(func() { _ = svc.Close() })

	router := gin.New()
	RegisterSiteMetadataRoutes(router, svc)

	for _, path := range []string{"/robots.txt", "/sitemap.xml"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "studio.example.com"
		req.Header.Set("X-Forwarded-Proto", "https")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		if vary := rec.Header().Get("Vary"); !strings.Contains(vary, "Host") {
			t.Fatalf("GET %s Vary=%q, want Host", path, vary)
		}
	}
}
