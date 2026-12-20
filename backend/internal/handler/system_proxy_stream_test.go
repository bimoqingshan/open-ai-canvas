package handler

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
)

func TestSystemProxyEventStreamFlushesBeforeUpstreamCompletes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-release
		_, _ = io.WriteString(w, "data: second\n\n")
	}))
	defer upstream.Close()

	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp, err := http.Get(upstream.URL)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		context, _ := gin.CreateTestContext(w)
		context.Request = r
		_, _ = streamSystemProxyResponse(context, resp, 1<<20)
	}))
	defer proxy.Close()

	client := &http.Client{Timeout: 3 * time.Second}
	response, err := client.Get(proxy.URL)
	if err != nil {
		close(release)
		t.Fatal(err)
	}
	if response.Header.Get("X-Accel-Buffering") != "no" {
		close(release)
		_ = response.Body.Close()
		t.Fatalf("X-Accel-Buffering = %q", response.Header.Get("X-Accel-Buffering"))
	}
	line, err := bufio.NewReader(response.Body).ReadString('\n')
	if err != nil {
		close(release)
		_ = response.Body.Close()
		t.Fatal(err)
	}
	if line != "data: first\n" {
		close(release)
		_ = response.Body.Close()
		t.Fatalf("first streamed line = %q", line)
	}
	close(release)
	_ = response.Body.Close()
}

func TestSystemProxyEventStreamEnforcesResponseLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	response := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(response)
	context.Request = httptest.NewRequest(http.MethodPost, "/api/ai/system/channel/responses", nil)
	upstream := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: too large\n\n")),
	}

	captured, err := streamSystemProxyResponse(context, upstream, 4)
	if !errors.Is(err, errSystemProxyResponseTooLarge) {
		t.Fatalf("error = %v", err)
	}
	if len(captured) != 0 || response.Body.Len() != 0 {
		t.Fatalf("captured = %q, response = %q", captured, response.Body.String())
	}
}

func TestSystemProxyBinaryStreamEnforcesResponseLimitWithoutOverflowByte(t *testing.T) {
	gin.SetMode(gin.TestMode)
	response := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(response)
	context.Request = httptest.NewRequest(http.MethodPost, "/api/ai/system/channel/videos", nil)
	upstream := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"video/mp4"}},
		Body:       io.NopCloser(strings.NewReader("1234567890")),
	}

	err := streamSystemProxyBinaryWithService(context, nil, upstream, 4)
	if !errors.Is(err, errSystemProxyResponseTooLarge) {
		t.Fatalf("error = %v, want errSystemProxyResponseTooLarge", err)
	}
	if response.Body.Len() > 4 {
		t.Fatalf("wrote %d bytes (> limit 4): %q", response.Body.Len(), response.Body.String())
	}
}

func TestSystemProxyEventStreamCompactsNonImageAuditBodyAndRetainsUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var body bytes.Buffer
	filler := `data: {"id":"chatcmpl-proxy","choices":[{"delta":{"content":"` + strings.Repeat("x", 512) + `"}}]}

`
	for body.Len() < 5<<20 {
		body.WriteString(filler)
	}
	body.WriteString(`data: {"id":"chatcmpl-proxy","choices":[],"usage":{"prompt_tokens":321,"completion_tokens":654}}` + "\n\n")
	body.WriteString("data: [DONE]\n\n")

	response := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(response)
	context.Request = httptest.NewRequest(http.MethodPost, "/api/ai/system/channel/chat/completions", nil)
	upstream := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(&body),
	}

	auditBody, err := streamSystemProxyResponseWithService(context, nil, upstream, 16<<20, false)
	if err != nil {
		t.Fatalf("streamSystemProxyResponseWithService() error = %v", err)
	}
	if len(auditBody) >= 1<<20 {
		t.Fatalf("auditBody len = %d, want compact < 1 MiB", len(auditBody))
	}
	log := &model.ApiCallLog{Capability: "text", Path: "/v1/chat/completions"}
	(&service.Service{}).EnrichAPICallLog(log, auditBody)
	if !log.UsageAvailable || log.InputTokens != 321 || log.OutputTokens != 654 || log.ProviderRequestID != "chatcmpl-proxy" {
		t.Fatalf("EnrichAPICallLog() = %#v", log)
	}
}

func TestSystemProxyImageEventStreamEnforcesRelayMemoryBudget(t *testing.T) {
	gin.SetMode(gin.TestMode)
	budget := newRelayMemoryBudget(6 << 20)

	var body bytes.Buffer
	chunk := "data: " + strings.Repeat("x", 512<<10) + "\n\n"
	for body.Len() < 8<<20 {
		body.WriteString(chunk)
	}

	response := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(response)
	context.Request = httptest.NewRequest(http.MethodPost, "/api/ai/system/channel/images/generations", nil)
	upstream := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(&body),
	}

	_, release, err := streamSystemProxyResponseWithBudget(context, nil, upstream, 16<<20, true, budget)
	if release != nil {
		release()
	}
	if !errors.Is(err, errRelayMemoryBudgetExhausted) {
		t.Fatalf("err = %v, want errRelayMemoryBudgetExhausted", err)
	}
	if budget.currentUsed() != 0 {
		t.Fatalf("budget leaked after exhaustion: used=%d", budget.currentUsed())
	}
}

func TestSystemProxyEventStreamRedactsSecretsAcrossChunks(t *testing.T) {
	gin.SetMode(gin.TestMode)
	secret := "sk-live-super-secret-987654"
	headerTok := "custom-header-token-xyz123"
	reader, writer := io.Pipe()
	go func() {
		_, _ = io.WriteString(writer, "data: {\"err\":\"echo sk-live-super-")
		time.Sleep(10 * time.Millisecond)
		_, _ = io.WriteString(writer, "secret-987654 and Bearer "+headerTok+"\"}\n\n")
		_ = writer.Close()
	}()

	response := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(response)
	context.Request = httptest.NewRequest(http.MethodPost, "/api/ai/system/channel/chat/completions", nil)
	upstream := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       reader,
	}

	secrets := collectSystemProxySecrets(
		&model.ModelChannel{APIKey: secret},
		[]service.OutboundHeader{{Name: "Authorization", Value: "Bearer " + headerTok}},
	)
	auditBody, release, err := streamSystemProxyResponseWithBudget(context, nil, upstream, 1<<20, true, globalRelayMemoryBudget, secrets...)
	if release != nil {
		release()
	}
	if err != nil {
		t.Fatalf("streamSystemProxyResponseWithBudget() error = %v", err)
	}
	out := response.Body.String()
	if strings.Contains(out, secret) || strings.Contains(out, headerTok) {
		t.Fatalf("stream leaked secret: %q", out)
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in output: %q", out)
	}
	if strings.Contains(string(auditBody), secret) || strings.Contains(string(auditBody), headerTok) {
		t.Fatalf("audit body leaked secret: %q", string(auditBody))
	}
}

func TestSafeSystemProxyContentTypeAndBinaryAllowlist(t *testing.T) {
	cases := []struct {
		raw  string
		body []byte
		want string
	}{
		{"text/html; charset=utf-8", []byte("<script>alert(1)</script>"), "text/plain; charset=utf-8"},
		{"image/svg+xml", []byte("<svg onload=alert(1)/>"), "text/plain; charset=utf-8"},
		{"application/xhtml+xml", []byte("<html></html>"), "text/plain; charset=utf-8"},
		{"text/html", []byte(`{"error":"bad"}`), "application/json; charset=utf-8"},
		{"application/json; charset=utf-8", []byte(`{"ok":true}`), "application/json; charset=utf-8"},
		{"application/problem+json", []byte(`{"title":"err"}`), "application/problem+json"},
		{"text/event-stream", nil, "text/event-stream"},
		{"image/png", nil, "image/png"},
		{"video/mp4", nil, "video/mp4"},
		{"audio/mpeg", nil, "audio/mpeg"},
		{"application/pdf", nil, "application/pdf"},
	}
	for _, tc := range cases {
		got := safeSystemProxyContentType(tc.raw, tc.body)
		if got != tc.want {
			t.Fatalf("safeSystemProxyContentType(%q, %q) = %q, want %q", tc.raw, tc.body, got, tc.want)
		}
	}
	if isSafeSystemProxyBinaryType("image/svg+xml") || isSafeSystemProxyBinaryType("text/html") {
		t.Fatalf("svg/html must not be allowed as binary stream")
	}
	if !isSafeSystemProxyBinaryType("image/png") || !isSafeSystemProxyBinaryType("video/mp4") {
		t.Fatalf("png/mp4 should be allowed as binary stream")
	}
}
