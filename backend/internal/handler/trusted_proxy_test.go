package handler

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestForwardedHeadersUseRightmostValueForTrustedPeer(t *testing.T) {
	t.Setenv("CANVAS_TRUSTED_PROXIES", "")
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest("GET", "http://backend/api/health", nil)
	ctx.Request.RemoteAddr = "127.0.0.1:4321"
	ctx.Request.Header.Set("X-Forwarded-Proto", "https, http")
	ctx.Request.Header.Set("X-Forwarded-Host", "evil.example.com, real.example.com")

	if got := ForwardedProto(ctx); got != "http" {
		t.Fatalf("ForwardedProto = %q, want %q", got, "http")
	}
	if RequestIsHTTPS(ctx) {
		t.Fatal("RequestIsHTTPS should be false when rightmost X-Forwarded-Proto is http")
	}
	if got := ForwardedHost(ctx); got != "real.example.com" {
		t.Fatalf("ForwardedHost = %q, want %q", got, "real.example.com")
	}

	ctx.Request.Header.Add("X-Forwarded-Proto", "https")
	if got := ForwardedProto(ctx); got != "https" {
		t.Fatalf("ForwardedProto after second header = %q, want %q", got, "https")
	}
	ctx.Request.Header.Set("X-Forwarded-Host", "evil.example.com, bad host")
	if got := ForwardedHost(ctx); got != "" {
		t.Fatalf("ForwardedHost with whitespace = %q, want empty", got)
	}
	ctx.Request.Header.Set("X-Forwarded-Host", "evil.example.com, ")
	if got := ForwardedHost(ctx); got != "" {
		t.Fatalf("ForwardedHost with trailing empty entry = %q, want empty", got)
	}
}

func TestForwardedHeadersIgnoredForUntrustedPeer(t *testing.T) {
	t.Setenv("CANVAS_TRUSTED_PROXIES", "")
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest("GET", "http://backend/api/health", nil)
	ctx.Request.RemoteAddr = "203.0.113.10:4321"
	ctx.Request.Header.Set("X-Forwarded-Proto", "https")
	ctx.Request.Header.Set("X-Forwarded-Host", "canvas.example.com")

	if got := ForwardedProto(ctx); got != "" {
		t.Fatalf("ForwardedProto from untrusted peer = %q, want empty", got)
	}
	if got := ForwardedHost(ctx); got != "" {
		t.Fatalf("ForwardedHost from untrusted peer = %q, want empty", got)
	}
}
