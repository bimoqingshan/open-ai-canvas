package yingceagent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	agentruntime "yingce/backend/internal/agent/runtime"
)

func TestRemoteRunCallsBridgeAndRejectsBadToken(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate test file")
	}
	serverPath := filepath.Clean(filepath.Join(filepath.Dir(source), "../../../../yingce-agent/server.mjs"))
	runtimePath := filepath.Join(t.TempDir(), "agent-runtime.mjs")
	script := `
let raw = "";
for await (const chunk of process.stdin) raw += chunk;
const request = JSON.parse(raw);
const response = await fetch(new URL("/tool", request.bridgeURL), {
  method: "POST",
  headers: { "content-type": "application/json", authorization: "Bearer " + request.bridgeToken },
  body: JSON.stringify({ name: "lookup" }),
});
if (!response.ok) {
  process.stdout.write(JSON.stringify({ event: "runtime_error", message: "bridge " + response.status }) + "\n");
  process.exitCode = 1;
} else {
  process.stdout.write(JSON.stringify({ event: "settled" }) + "\n");
}
`
	if err := os.WriteFile(runtimePath, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("ab", 16)
	cmd := exec.Command("node", serverPath)
	cmd.Env = append(os.Environ(),
		"YINGCE_AGENT_TOKEN="+token,
		"YINGCE_AGENT_RUNTIME="+runtimePath,
		"PORT=0",
		"MAX_CONCURRENT_SESSIONS=2",
		"YINGCE_AGENT_TEMP_DIR="+filepath.Join(t.TempDir(), "runs"),
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	reader := bufio.NewReader(stdout)
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(line, "YINGCE_AGENT_READY ") {
		t.Fatalf("server did not report its port: %q", line)
	}
	endpoint := "http://127.0.0.1:" + strings.TrimSpace(strings.TrimPrefix(line, "YINGCE_AGENT_READY "))

	health, err := http.Get(endpoint + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer health.Body.Close()
	if health.StatusCode != http.StatusOK {
		t.Fatalf("health status %d", health.StatusCode)
	}

	unauthorized, err := http.Post(endpoint+"/v1/runs", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	defer unauthorized.Body.Close()
	if unauthorized.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing token status %d", unauthorized.StatusCode)
	}

	called := false
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err = Run(ctx, endpoint, token, "127.0.0.1", agentruntime.ProcessRequest{
		Model: map[string]any{"id": "m"},
	}, agentruntime.Bridge{
		Model: func(context.Context, map[string]json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		},
		Tool: func(context.Context, map[string]json.RawMessage) (any, error) {
			called = true
			return map[string]any{"content": "ok"}, nil
		},
		Event: func(context.Context, map[string]json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("remote runtime did not call the Go tool bridge")
	}
	if err := SetLimit(ctx, endpoint, token, 16); err != nil {
		t.Fatal(err)
	}
	status, err := Inspect(ctx, endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if status.Limit != 16 {
		t.Fatalf("limit = %d, want 16", status.Limit)
	}
}

func TestRemoteClientBypassesHTTPProxyAndRefusesRedirects(t *testing.T) {
	var proxyHits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		http.Error(w, "proxy must not be used", http.StatusTeapot)
	}))
	defer proxy.Close()
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")

	var redirectHits atomic.Int32
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer redirectTarget.Close()

	var directHits atomic.Int32
	agentServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		directHits.Add(1)
		switch r.URL.Path {
		case "/healthz":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"active":0,"limit":4,"sessionCap":8,"queued":0}`))
		case "/v1/limit":
			http.Redirect(w, r, redirectTarget.URL, http.StatusFound)
		case "/v1/runs":
			http.Redirect(w, r, redirectTarget.URL, http.StatusTemporaryRedirect)
		default:
			http.NotFound(w, r)
		}
	}))
	defer agentServer.Close()

	token := strings.Repeat("cd", 16)
	ctx := context.Background()

	status, err := Inspect(ctx, agentServer.URL)
	if err != nil {
		t.Fatalf("Inspect failed: %v", err)
	}
	if !status.OK || status.Limit != 4 {
		t.Fatalf("unexpected status: %+v", status)
	}

	if err := SetLimit(ctx, agentServer.URL, token, 2); err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("SetLimit redirect err = %v, want HTTP 302", err)
	}

	noop := func(context.Context, map[string]json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil }
	bridge := agentruntime.Bridge{Model: noop, Tool: noop, Event: noop}
	if err := Run(ctx, agentServer.URL, token, "127.0.0.1", agentruntime.ProcessRequest{Model: map[string]any{"id": "m"}}, bridge); err == nil || !strings.Contains(err.Error(), "HTTP 307") {
		t.Fatalf("Run redirect err = %v, want HTTP 307", err)
	}

	if proxyHits.Load() != 0 {
		t.Fatalf("remoteClient routed %d request(s) through HTTP_PROXY", proxyHits.Load())
	}
	if redirectHits.Load() != 0 {
		t.Fatalf("remoteClient followed %d redirect(s)", redirectHits.Load())
	}
	if directHits.Load() != 3 {
		t.Fatalf("directHits = %d, want 3", directHits.Load())
	}
}

func TestRemoteRunRejectsPayloadOver32MiB(t *testing.T) {
	var hits atomic.Int32
	agentServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer agentServer.Close()

	token := strings.Repeat("ef", 16)
	noop := func(context.Context, map[string]json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil }
	bridge := agentruntime.Bridge{Model: noop, Tool: noop, Event: noop}

	err := Run(context.Background(), agentServer.URL, token, "127.0.0.1", agentruntime.ProcessRequest{
		Prompt: strings.Repeat("a", maxRemoteRequestBytes+1),
		Model:  map[string]any{"id": "m"},
	}, bridge)
	if err == nil || !strings.Contains(err.Error(), "32 MiB") {
		t.Fatalf("oversized request err = %v, want 32 MiB limit error", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("oversized request still hit remote server %d time(s)", hits.Load())
	}
}

func TestRemoteRunCancelsBridgeContextOnRunCancellation(t *testing.T) {
	toolEntered := make(chan struct{})
	toolCancelled := make(chan error, 1)

	agentServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req agentruntime.ProcessRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		bridgeReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, req.BridgeURL+"/tool", strings.NewReader(`{"name":"slow"}`))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		bridgeReq.Header.Set("Authorization", "Bearer "+req.BridgeToken)
		resp, err := http.DefaultClient.Do(bridgeReq)
		if err == nil {
			_ = resp.Body.Close()
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer agentServer.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	noop := func(context.Context, map[string]json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil }
	bridge := agentruntime.Bridge{
		Model: noop,
		Event: noop,
		Tool: func(callCtx context.Context, _ map[string]json.RawMessage) (any, error) {
			close(toolEntered)
			<-callCtx.Done()
			toolCancelled <- callCtx.Err()
			return nil, callCtx.Err()
		},
	}

	runDone := make(chan error, 1)
	go func() {
		runDone <- Run(ctx, agentServer.URL, strings.Repeat("12", 16), "127.0.0.1", agentruntime.ProcessRequest{
			Model: map[string]any{"id": "m"},
		}, bridge)
	}()

	select {
	case <-toolEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("remote agent did not invoke Go bridge /tool")
	}

	cancel()

	select {
	case err := <-toolCancelled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("bridge tool ctx err = %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight Go bridge handler did not cancel when remote Run ctx cancelled")
	}

	select {
	case err := <-runDone:
		if err == nil {
			t.Fatal("cancelled remote Run unexpectedly succeeded")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("remote Run did not exit after cancellation")
	}
}

func TestResolveBridgeHostAutoAndExplicit(t *testing.T) {
	resolved, err := resolveBridgeHost("auto", "http://127.0.0.1:8080")
	if err != nil {
		t.Fatalf("resolveBridgeHost(auto): %v", err)
	}
	if resolved == "" || resolved == "auto" {
		t.Fatalf("resolved = %q, expected routable host/IP", resolved)
	}
	explicit, err := resolveBridgeHost("backend", "http://yingce-agent:8090")
	if err != nil || explicit != "backend" {
		t.Fatalf("resolveBridgeHost(explicit) = (%q, %v)", explicit, err)
	}
}

func TestRemoteResponseHeaderTimeoutScalesWithQueueTimeout(t *testing.T) {
	t.Setenv("YINGCE_AGENT_QUEUE_TIMEOUT_SECONDS", "600")
	got := remoteResponseHeaderTimeout()
	want := remoteExpectContinueTimeout() + 2*time.Minute
	if got != want || got <= 10*time.Minute {
		t.Fatalf("remoteResponseHeaderTimeout() = %v, want %v (> 10m)", got, want)
	}
}
