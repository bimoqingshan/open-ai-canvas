package runtime

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const requestLimit = 32 << 20
const lineLimit = 4 << 20
const bridgeCloseGrace = 10 * time.Second

type Bridge struct {
	Model func(context.Context, map[string]json.RawMessage) (any, error)
	Tool  func(context.Context, map[string]json.RawMessage) (any, error)
	Event func(context.Context, map[string]json.RawMessage) (any, error)
}

type ProcessRequest struct {
	BridgeURL     string           `json:"bridgeURL"`
	BridgeToken   string           `json:"bridgeToken"`
	SessionJSONL  string           `json:"sessionJSONL,omitempty"`
	SessionID     string           `json:"sessionId,omitempty"`
	UserID        string           `json:"userId,omitempty"`
	CanvasID      string           `json:"canvasId,omitempty"`
	RunID         string           `json:"runId,omitempty"`
	Prompt        string           `json:"prompt"`
	SystemPrompt  string           `json:"systemPrompt"`
	EnabledSkills []map[string]any `json:"enabledSkills,omitempty"`
	Profile       map[string]any   `json:"profile,omitempty"`
	Features      map[string]any   `json:"features,omitempty"`
	Tools         []map[string]any `json:"tools"`
	Compaction    map[string]any   `json:"compaction,omitempty"`
	Permissions   map[string]any   `json:"permissions,omitempty"`
	Model         map[string]any   `json:"model"`
}

// BridgeServer is the per-run callback endpoint. The Node runtime calls it for
// model, tool, and event steps. Authorization is the bearer token; binding can
// be loopback for the embedded process or the container network for yingce-agent.
type BridgeServer struct {
	URL   string
	Token string
	Close func()
}

// MaxAgentRunDuration 返回单次 Agent 运行允许的最大总时长（与嵌入/远程运行时保持一致）。
func MaxAgentRunDuration() time.Duration {
	return maxAgentRunDuration()
}

func maxAgentRunDuration() time.Duration {
	const (
		defaultSeconds = 4200
		maxSeconds     = 7200
	)
	raw := strings.TrimSpace(os.Getenv("YINGCE_AGENT_MAX_RUN_SECONDS"))
	if raw == "" {
		return defaultSeconds * time.Second
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds < 60 {
		return defaultSeconds * time.Second
	}
	if seconds > maxSeconds {
		seconds = maxSeconds
	}
	return time.Duration(seconds) * time.Second
}

func Run(ctx context.Context, request ProcessRequest, bridge Bridge) error {
	ctx, cancelRun := context.WithTimeout(ctx, maxAgentRunDuration())
	defer cancelRun()
	release, err := acquireAgentProcess(ctx)
	if err != nil {
		return err
	}
	defer release()
	if bridge.Model == nil || bridge.Tool == nil || bridge.Event == nil {
		return errors.New("agent bridge handlers are incomplete")
	}
	runtimeDir, err := RuntimeDir()
	if err != nil {
		return err
	}
	server, err := StartBridgeContext(ctx, "127.0.0.1:0", "127.0.0.1", bridge)
	if err != nil {
		return err
	}
	defer server.Close()
	request.BridgeURL = server.URL
	request.BridgeToken = server.Token
	payload, err := json.Marshal(request)
	if err != nil {
		return fmt.Errorf("encode Agent runtime request: %w", err)
	}
	if len(payload) > requestLimit {
		return errors.New("agent runtime request exceeds 32 MiB")
	}
	directory, err := createRunDirectory()
	if err != nil {
		return fmt.Errorf("create Agent runtime directory: %w", err)
	}
	defer directory.cleanup()
	cmd := exec.CommandContext(ctx, "node", "--max-old-space-size="+nodeMemoryMB(), "--v8-pool-size=2", filepath.Join(runtimeDir, "agent-runtime.mjs"))
	configureRuntimeProcessGroup(cmd)
	cmd.Dir = runtimeDir
	cmd.WaitDelay = 7 * time.Second
	// 环境变量白名单。父进程创建并回收本轮目录，不使用服务端数据目录。
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"NODE_ENV=production",
		"UV_THREADPOOL_SIZE=2",
		"PI_OFFLINE=1",
		"YINGCE_AGENT_RUN_DIR=" + directory.path,
		"HOME=" + directory.path,
		"TMPDIR=" + directory.path,
	}
	if eventTimeout := strings.TrimSpace(os.Getenv("YINGCE_AGENT_EVENT_TIMEOUT_MS")); eventTimeout != "" {
		cmd.Env = append(cmd.Env, "YINGCE_AGENT_EVENT_TIMEOUT_MS="+eventTimeout)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("open Agent runtime input: %w", err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("open Agent runtime output: %w", err)
	}
	stderrLimit := &boundedStderrWriter{dst: os.Stderr, limit: 2 << 20}
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrLimit
	if err := cmd.Start(); err != nil {
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return fmt.Errorf("start Agent runtime: %w", err)
	}
	_ = stdoutW.Close()
	if err := directory.childStarted(cmd.Process.Pid); err != nil {
		_ = killRuntimeProcessGroup(cmd)
		_ = stdoutR.Close()
		_ = cmd.Wait()
		return fmt.Errorf("record Agent runtime owner: %w", err)
	}
	inputDone := make(chan error, 1)
	go func() {
		_, err := io.Copy(stdin, bytes.NewReader(payload))
		inputDone <- errors.Join(err, stdin.Close())
	}()
	exitErr := waitForOutput(ctx, cmd, stdoutR)
	inputErr := <-inputDone
	if exitErr != nil {
		return exitErr
	}
	if inputErr != nil {
		return fmt.Errorf("write Agent runtime input: %w", inputErr)
	}
	return nil
}

func waitForOutput(ctx context.Context, cmd *exec.Cmd, stdout *os.File) error {
	defer stdout.Close()
	pgid := 0
	if cmd != nil && cmd.Process != nil {
		pgid = cmd.Process.Pid
	}
	var reaped atomic.Bool
	readDone, waitDone := make(chan error, 1), make(chan error, 1)
	go func() { readDone <- ReadOutput(stdout) }()
	go func() {
		err := cmd.Wait()
		reaped.Store(true)
		waitDone <- err
	}()
	// Graceful cancellation relies on cmd.Cancel (SIGTERM) + cmd.WaitDelay; avoid signalling reused PIDs after reap.
	signalGroup := func(kill bool) {
		if pgid <= 0 || reaped.Load() {
			return
		}
		if kill {
			_ = killRuntimeProcessGroupByPID(pgid)
		} else {
			_ = terminateRuntimeProcessGroupByPID(pgid)
		}
	}
	// Process-group grace (5s) must fire strictly before cmd.WaitDelay (7s) so SIGKILL
	// targets -pgid before os/exec kills only the leader process.
	grace := 5 * time.Second
	if cmd.WaitDelay > 0 && cmd.WaitDelay <= grace {
		grace = cmd.WaitDelay / 2
	}
	stopCancelWatch := watchCancelProcessGroup(ctx, grace, &reaped, signalGroup)
	defer stopCancelWatch()
	var lineErr, waitErr error
	select {
	case lineErr = <-readDone:
		if lineErr != nil {
			signalGroup(true)
			waitErr = <-waitDone
		} else {
			waitErr = waitChildAfterEOF(waitDone, grace, func() { signalGroup(false) }, func() { signalGroup(true) })
		}
	case waitErr = <-waitDone:
		timer := time.NewTimer(grace)
		select {
		case lineErr = <-readDone:
			timer.Stop()
		case <-timer.C:
			// Never signal -pgid after cmd.Wait() has reaped the leader (PID reuse hazard).
			_ = stdout.Close()
			lineErr = <-readDone
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if lineErr != nil {
		if errors.Is(lineErr, io.ErrUnexpectedEOF) && waitErr != nil {
			return errors.Join(lineErr, waitErr)
		}
		return lineErr
	}
	if waitErr != nil {
		return fmt.Errorf("agent runtime exited: %w", waitErr)
	}
	return nil
}

func StartBridge(listenAddr, advertiseHost string, bridge Bridge) (*BridgeServer, error) {
	return StartBridgeContext(context.Background(), listenAddr, advertiseHost, bridge)
}

func StartBridgeContext(ctx context.Context, listenAddr, advertiseHost string, bridge Bridge) (*BridgeServer, error) {
	if bridge.Model == nil || bridge.Tool == nil || bridge.Event == nil {
		return nil, errors.New("agent bridge handlers are incomplete")
	}
	trimmedHost := strings.TrimSpace(advertiseHost)
	unbracketed := strings.TrimPrefix(strings.TrimSuffix(trimmedHost, "]"), "[")
	if ip := net.ParseIP(unbracketed); ip != nil {
		advertiseHost = ip.String()
	} else {
		advertiseHost = trimmedHost
		if advertiseHost == "" || strings.ContainsAny(advertiseHost, `:/\ `) {
			return nil, errors.New("agent bridge host must be a hostname or IP without a scheme or port")
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return nil, fmt.Errorf("create Agent bridge credential: %w", err)
	}
	token := hex.EncodeToString(tokenBytes)
	listener, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("listen for Agent bridge: %w", err)
	}
	tcpAddr, ok := listener.Addr().(*net.TCPAddr)
	if !ok || tcpAddr.Port == 0 {
		_ = listener.Close()
		return nil, errors.New("agent bridge did not receive a TCP port")
	}
	bridgeCtx, bridgeCancel := context.WithCancel(ctx)
	var (
		handlersMu     sync.Mutex
		bridgeClosing  bool
		activeHandlers sync.WaitGroup
	)
	wrap := func(handler func(context.Context, map[string]json.RawMessage) (any, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			handlersMu.Lock()
			if bridgeClosing {
				handlersMu.Unlock()
				http.Error(w, `{"error":"agent bridge closing"}`, http.StatusServiceUnavailable)
				return
			}
			activeHandlers.Add(1)
			handlersMu.Unlock()
			defer activeHandlers.Done()
			BridgeCall(w, r, token, handler)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /model", wrap(bridge.Model))
	mux.HandleFunc("POST /tool", wrap(bridge.Tool))
	mux.HandleFunc("POST /event", wrap(bridge.Event))
	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       2 * time.Minute,
		BaseContext:       func(net.Listener) context.Context { return bridgeCtx },
	}
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = server.Serve(listener)
	}()
	var closeOnce sync.Once
	return &BridgeServer{
		URL:   "http://" + net.JoinHostPort(advertiseHost, strconv.Itoa(tcpAddr.Port)),
		Token: token,
		Close: func() {
			closeOnce.Do(func() {
				handlersMu.Lock()
				bridgeClosing = true
				handlersMu.Unlock()

				bridgeCancel()
				shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), bridgeCloseGrace)
				err := server.Shutdown(shutdownCtx)
				shutdownCancel()
				if err != nil {
					_ = server.Close()
				}

				handlersDone := make(chan struct{})
				go func() {
					activeHandlers.Wait()
					close(handlersDone)
				}()
				drainTimer := time.NewTimer(bridgeCloseGrace)
				select {
				case <-handlersDone:
					drainTimer.Stop()
				case <-drainTimer.C:
					slog.Warn("Agent bridge handlers did not finish draining before timeout", "timeout", bridgeCloseGrace)
				}
				<-serveDone
			})
		},
	}, nil
}

func ReadOutput(stdout io.Reader) error {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), lineLimit)
	var lastError error
	var settled bool
	for scanner.Scan() {
		var event struct {
			Event   string `json:"event"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			lastError = fmt.Errorf("decode Agent runtime event: %w", err)
			continue
		}
		if event.Event == "runtime_error" || event.Event == "bridge_error" {
			lastError = errors.New(firstNonEmpty(event.Message, "Agent runtime failed"))
		}
		if event.Event == "settled" {
			settled = true
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read Agent runtime output: %w", err)
	}
	if lastError != nil {
		return lastError
	}
	if !settled {
		return fmt.Errorf("agent runtime closed before settled: %w", io.ErrUnexpectedEOF)
	}
	return nil
}

func BridgeCall(w http.ResponseWriter, r *http.Request, expectedToken string, handler func(context.Context, map[string]json.RawMessage) (any, error)) {
	actual := r.Header.Get("Authorization")
	expected := "Bearer " + expectedToken
	if subtle.ConstantTimeCompare([]byte(actual), []byte(expected)) != 1 {
		http.Error(w, `{"error":"unauthorized bridge"}`, http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, requestLimit+1))
	if err != nil || len(body) > requestLimit {
		http.Error(w, `{"error":"bridge payload too large or unreadable"}`, http.StatusRequestEntityTooLarge)
		return
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, `{"error":"invalid bridge payload"}`, http.StatusBadRequest)
		return
	}
	if err := r.Context().Err(); err != nil {
		http.Error(w, `{"error":"bridge context cancelled"}`, http.StatusServiceUnavailable)
		return
	}
	result, err := handler(r.Context(), payload)
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(bridgeErrorStatus(err))
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(result)
}

func bridgeErrorStatus(err error) int {
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout
	}
	if errors.Is(err, context.Canceled) {
		return http.StatusServiceUnavailable
	}
	var statusErr interface{ BridgeHTTPStatus() int }
	if errors.As(err, &statusErr) && statusErr.BridgeHTTPStatus() > 0 {
		return statusErr.BridgeHTTPStatus()
	}
	return http.StatusUnprocessableEntity
}

func RuntimeDir() (string, error) {
	candidates := []string{os.Getenv("CANVAS_PI_RUNTIME_DIR"), "/app/backend/agent-runtime/pi"}
	if _, source, _, ok := runtime.Caller(0); ok {
		candidates = append(candidates, filepath.Clean(filepath.Join(filepath.Dir(source), "../../../agent-runtime/pi")))
	}
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		if info, err := os.Stat(filepath.Join(candidate, "agent-runtime.mjs")); err == nil && !info.IsDir() {
			return candidate, nil
		}
	}
	return "", errors.New("agent runtime files are missing; set CANVAS_PI_RUNTIME_DIR")
}

const (
	defaultAgentProcessLimit = 8
	maxAgentProcessLimit     = 64
)

type agentProcessGate struct {
	mu      sync.Mutex
	limit   int
	hardCap int
	active  int
	waiting int
	queue   []chan struct{}
}

var processGate = newAgentProcessGate()

func newAgentProcessGate() *agentProcessGate {
	hardCap := maxAgentProcessLimit
	if raw := strings.TrimSpace(os.Getenv("YINGCE_AGENT_SESSION_CAP")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > maxAgentProcessLimit {
			slog.Warn("invalid Agent session cap; using conservative default", "cap", defaultAgentProcessLimit)
			hardCap = defaultAgentProcessLimit
		} else {
			hardCap = parsed
		}
	}
	limit := defaultAgentProcessLimit
	if raw := strings.TrimSpace(os.Getenv("CANVAS_AGENT_MAX_PROCESSES")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil {
			limit = clampAgentProcessLimit(parsed)
		}
	}
	return &agentProcessGate{limit: min(limit, hardCap), hardCap: hardCap}
}

func clampAgentProcessLimit(value int) int {
	if value < 1 {
		return defaultAgentProcessLimit
	}
	if value > maxAgentProcessLimit {
		return maxAgentProcessLimit
	}
	return value
}

// SetProcessLimit changes how many embedded Agent processes may run at once.
// Lowering the limit does not stop a process that has already started.
func SetProcessLimit(value int) (active int, limit int) {
	processGate.mu.Lock()
	defer processGate.mu.Unlock()
	processGate.limit = min(clampAgentProcessLimit(value), processGate.hardCap)
	processGate.admitLocked()
	return processGate.active, processGate.limit
}

func ProcessUsage() (active int, limit int) {
	processGate.mu.Lock()
	defer processGate.mu.Unlock()
	return processGate.active, processGate.limit
}

func ProcessHardCap() int {
	return processGate.hardCap
}

func acquireAgentProcess(ctx context.Context) (func(), error) {
	waitSeconds := boundedRuntimeEnvInt("YINGCE_AGENT_QUEUE_TIMEOUT_SECONDS", 60, 600)
	ctx, cancel := context.WithTimeout(ctx, time.Duration(waitSeconds)*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	gate := processGate
	gate.mu.Lock()
	if gate.active >= gate.limit && gate.waiting >= boundedRuntimeEnvInt("YINGCE_AGENT_MAX_QUEUE", 64, 1024) {
		gate.mu.Unlock()
		return nil, errors.New("agent process queue is full")
	}
	ready := make(chan struct{})
	gate.queue = append(gate.queue, ready)
	gate.waiting++
	gate.admitLocked()
	gate.mu.Unlock()
	select {
	case <-ready:
	case <-ctx.Done():
		gate.mu.Lock()
		for i, ch := range gate.queue {
			if ch == ready {
				gate.queue = append(gate.queue[:i], gate.queue[i+1:]...)
				gate.waiting--
				gate.mu.Unlock()
				return nil, ctx.Err()
			}
		}
		gate.mu.Unlock()
	}
	// 取消与放行可能同时到达，已分配的槽位必须交给下一位等待者。
	if err := ctx.Err(); err != nil {
		releaseAgentProcess()
		return nil, err
	}
	return sync.OnceFunc(releaseAgentProcess), nil
}

func (g *agentProcessGate) admitLocked() {
	for g.active < g.limit && len(g.queue) > 0 {
		next := g.queue[0]
		g.queue = g.queue[1:]
		g.active++
		g.waiting--
		close(next)
	}
}

func boundedRuntimeEnvInt(name string, fallback, maximum int) int {
	parsed, err := strconv.Atoi(strings.TrimSpace(os.Getenv(name)))
	if err != nil || parsed < 1 {
		return fallback
	}
	return min(parsed, maximum)
}

func releaseAgentProcess() {
	processGate.mu.Lock()
	if processGate.active > 0 {
		processGate.active--
	}
	processGate.admitLocked()
	processGate.mu.Unlock()
}

func nodeMemoryMB() string {
	raw := strings.TrimSpace(os.Getenv("YINGCE_AGENT_NODE_MEMORY_MB"))
	if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 128 && parsed <= 8192 {
		return strconv.Itoa(parsed)
	}
	return "512"
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
