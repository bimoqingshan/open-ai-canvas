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
