package yingceagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	agentruntime "yingce/backend/internal/agent/runtime"
)

const (
	maxRemoteRequestBytes = 32 << 20
	controlPlaneTimeout   = 15 * time.Second
)

func withControlPlaneTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		return context.WithTimeout(context.Background(), controlPlaneTimeout)
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= controlPlaneTimeout {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, controlPlaneTimeout)
}

type Status struct {
	OK         bool `json:"ok"`
	Active     int  `json:"active"`
	Limit      int  `json:"limit"`
	SessionCap int  `json:"sessionCap"`
	Queued     int  `json:"queued"`
}

func Inspect(ctx context.Context, endpoint string) (Status, error) {
	endpoint = strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if endpoint == "" {
		return Status{}, fmt.Errorf("YINGCE_AGENT_URL is empty")
	}
	reqCtx, cancel := withControlPlaneTimeout(ctx)
	defer cancel()
	request, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint+"/healthz", nil)
	if err != nil {
		return Status{}, err
	}
	response, err := remoteClient.Do(request)
	if err != nil {
		return Status{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return Status{}, fmt.Errorf("yingce-agent health returned HTTP %d", response.StatusCode)
	}
	var status Status
	if err := json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&status); err != nil {
		return Status{}, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	return status, nil
}

func SetLimit(ctx context.Context, endpoint, serviceToken string, limit int) error {
	endpoint = strings.TrimRight(strings.TrimSpace(endpoint), "/")
	serviceToken = strings.TrimSpace(serviceToken)
	if endpoint == "" {
		return fmt.Errorf("YINGCE_AGENT_URL is empty")
	}
	if len(serviceToken) < 32 {
		return fmt.Errorf("YINGCE_AGENT_TOKEN must contain at least 32 characters")
	}
	payload, err := json.Marshal(map[string]int{"maxSessions": limit})
	if err != nil {
		return err
	}
	reqCtx, cancel := withControlPlaneTimeout(ctx)
	defer cancel()
	request, err := http.NewRequestWithContext(reqCtx, http.MethodPut, endpoint+"/v1/limit", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+serviceToken)
	request.Header.Set("Content-Type", "application/json")
	response, err := remoteClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(response.Body, 1024))
		return fmt.Errorf("yingce-agent limit returned HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(detail)))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	return nil
}

// Run executes one Agent session on the independent yingce-agent service.
// The Go process keeps the bridge, billing, and tool execution. A configured
// remote endpoint never falls back to an embedded Node process: doing so can
// run the same step twice.
func Run(ctx context.Context, endpoint, serviceToken, bridgeHost string, request agentruntime.ProcessRequest, bridge agentruntime.Bridge) error {
	endpoint = strings.TrimRight(strings.TrimSpace(endpoint), "/")
	serviceToken = strings.TrimSpace(serviceToken)
	if endpoint == "" {
		return fmt.Errorf("YINGCE_AGENT_URL is empty")
	}
	if len(serviceToken) < 32 {
		return fmt.Errorf("YINGCE_AGENT_TOKEN must contain at least 32 characters")
	}
	advertiseHost, err := resolveBridgeHost(bridgeHost, endpoint)
	if err != nil {
		return err
	}
	listenAddr := strings.TrimSpace(os.Getenv("YINGCE_AGENT_BRIDGE_LISTEN_ADDR"))
	if listenAddr == "" {
		if ip := net.ParseIP(advertiseHost); ip != nil {
			listenAddr = net.JoinHostPort(ip.String(), "0")
		} else {
			listenAddr = "0.0.0.0:0"
		}
	}
	runCtx, cancelRun := context.WithTimeout(ctx, agentruntime.MaxAgentRunDuration()+time.Minute)
	defer cancelRun()
	server, err := agentruntime.StartBridgeContext(runCtx, listenAddr, advertiseHost, bridge)
	if err != nil {
		return err
	}
	defer server.Close()
	request.BridgeURL = server.URL
	request.BridgeToken = server.Token
	payload, err := json.Marshal(request)
	if err != nil {
		return fmt.Errorf("encode remote Agent request: %w", err)
	}
	if len(payload) > maxRemoteRequestBytes {
		return errors.New("agent runtime request exceeds 32 MiB")
	}
	httpRequest, err := http.NewRequestWithContext(runCtx, http.MethodPost, endpoint+"/v1/runs", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("create remote Agent request: %w", err)
	}
	httpRequest.Header.Set("Authorization", "Bearer "+serviceToken)
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Expect", "100-continue")
	if bridgeURL := strings.TrimSpace(request.BridgeURL); bridgeURL != "" {
		httpRequest.Header.Set("X-Yingce-Bridge-URL", bridgeURL)
	}
	response, err := remoteClient.Do(httpRequest)
	if err != nil {
		if ctx.Err() == nil && isRetryableTransportError(err) {
			return &TransientError{Err: fmt.Errorf("call yingce-agent: %w", err)}
		}
		return fmt.Errorf("call yingce-agent: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return remoteHTTPStatusError(response)
	}
	// 流式保活看门狗：yingce-agent 每 20s 发送 NDJSON 心跳；若超过空闲上限无任何数据则主动断开，
	// 并明确向上游返回 DeadlineExceeded（避免与用户主动取消的 context.Canceled 混淆导致运行卡死在 running）。
	idleReader := newIdleDeadlineReader(response.Body, remoteStreamIdleTimeout, cancelRun)
	defer idleReader.Stop()
	return wrapRemoteStreamError(ctx, idleReader, agentruntime.ReadOutput(idleReader))
}

func remoteHTTPStatusError(response *http.Response) error {
	detail, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
	err := fmt.Errorf("yingce-agent returned HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(detail)))
	switch response.StatusCode {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable:
		return &TransientError{
			Err:        err,
			StatusCode: response.StatusCode,
			RetryAfter: parseRetryAfterHeader(response.Header.Get("Retry-After")),
		}
	default:
		return err
	}
}

func wrapRemoteStreamError(ctx context.Context, idleReader *idleDeadlineReader, err error) error {
	if err == nil {
		return nil
	}
	if idleReader.TimedOut() && ctx.Err() == nil {
		return &TransientError{Err: fmt.Errorf("yingce-agent stream idle timeout (%s): %w", remoteStreamIdleTimeout, context.DeadlineExceeded)}
	}
	if errors.Is(err, io.ErrUnexpectedEOF) && ctx.Err() == nil {
		return &TransientError{Err: err}
	}
	return err
}

func isRetryableTransportError(err error) bool {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && (opErr.Op == "dial" || opErr.Op == "read") {
		return true
	}
	return false
}

// TransientError marks remote yingce-agent failures that are safe to retry with backoff.
type TransientError struct {
	Err        error
	StatusCode int
	RetryAfter time.Duration
}

func (e *TransientError) Error() string { return e.Err.Error() }
func (e *TransientError) Unwrap() error { return e.Err }
func (e *TransientError) Retryable() bool {
	return true
}

func parseRetryAfterHeader(raw string) time.Duration {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		if seconds > 60 {
			seconds = 60
		}
		return time.Duration(seconds) * time.Second
	}
	if when, err := http.ParseTime(value); err == nil {
		wait := time.Until(when)
		if wait > 0 {
			if wait > 60*time.Second {
				return 60 * time.Second
			}
			return wait
		}
	}
	return 0
}

var remoteStreamIdleTimeout = 2 * time.Minute

type idleDeadlineReader struct {
	r        io.Reader
	idle     time.Duration
	cancel   context.CancelFunc
	timer    *time.Timer
	timedOut atomic.Bool
}

func newIdleDeadlineReader(r io.Reader, idle time.Duration, cancel context.CancelFunc) *idleDeadlineReader {
	ir := &idleDeadlineReader{r: r, idle: idle, cancel: cancel}
	if idle > 0 && cancel != nil {
		ir.timer = time.AfterFunc(idle, func() {
			ir.timedOut.Store(true)
			cancel()
		})
	}
	return ir
}

func (ir *idleDeadlineReader) TimedOut() bool {
	return ir.timedOut.Load()
}

func (ir *idleDeadlineReader) Read(p []byte) (int, error) {
	n, err := ir.r.Read(p)
	if n > 0 && ir.timer != nil {
		ir.timer.Reset(ir.idle)
	}
	return n, err
}

func (ir *idleDeadlineReader) Stop() {
	if ir.timer != nil {
		ir.timer.Stop()
	}
}

var remoteClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
	Transport: &http.Transport{
		// Internal backend -> yingce-agent calls carry bearer tokens and must never
		// route through an outbound HTTP_PROXY.
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   64,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: remoteExpectContinueTimeout(),
		ResponseHeaderTimeout: remoteResponseHeaderTimeout(),
	},
}

func resolveBridgeHost(bridgeHost, endpoint string) (string, error) {
	trimmed := strings.TrimSpace(bridgeHost)
	if !strings.EqualFold(trimmed, "auto") {
		return trimmed, nil
	}
	if parsed, err := url.Parse(endpoint); err == nil && parsed.Hostname() != "" {
		port := parsed.Port()
		if port == "" {
			if strings.EqualFold(parsed.Scheme, "https") {
				port = "443"
			} else {
				port = "80"
			}
		}
		target := net.JoinHostPort(parsed.Hostname(), port)
		if conn, dialErr := net.DialTimeout("udp", target, 2*time.Second); dialErr == nil {
			localAddr, ok := conn.LocalAddr().(*net.UDPAddr)
			_ = conn.Close()
			if ok && localAddr.IP != nil && !localAddr.IP.IsUnspecified() {
				return localAddr.IP.String(), nil
			}
		}
	}
	if hostname, err := os.Hostname(); err == nil && strings.TrimSpace(hostname) != "" {
		return strings.TrimSpace(hostname), nil
	}
	return "", errors.New("unable to resolve agent bridge host automatically")
}

func remoteExpectContinueTimeout() time.Duration {
	const minTimeout = 65 * time.Second
	raw := strings.TrimSpace(os.Getenv("YINGCE_AGENT_QUEUE_TIMEOUT_SECONDS"))
	if raw == "" {
		return minTimeout
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds <= 0 {
		return minTimeout
	}
	candidate := time.Duration(seconds)*time.Second + 10*time.Second
	if candidate < minTimeout {
		return minTimeout
	}
	return candidate
}

func remoteResponseHeaderTimeout() time.Duration {
	const minBodyWindow = 2 * time.Minute
	bodyWindow := minBodyWindow
	if raw := strings.TrimSpace(os.Getenv("YINGCE_AGENT_BODY_TIMEOUT_SECONDS")); raw != "" {
		if seconds, err := strconv.Atoi(raw); err == nil && seconds > 0 {
			if seconds < 30 {
				seconds = 30
			} else if seconds > 300 {
				seconds = 300
			}
			candidate := time.Duration(seconds)*time.Second + 30*time.Second
			if candidate > bodyWindow {
				bodyWindow = candidate
			}
		}
	}
	return remoteExpectContinueTimeout() + bodyWindow
}
