package app

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"yingce/backend/internal/platform"
)

func TestStartCloudAgentPiDoesNotRestartAnActiveRunner(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	s := &Service{piRunners: map[string]context.CancelFunc{"run-a": cancel}}
	s.startCloudAgentPi("user-a", "run-a")

	if err := ctx.Err(); err != nil {
		t.Fatalf("duplicate start cancelled the active Pi runner: %v", err)
	}
}

// 审批恢复时旧会话可能还在收尾：不能取消它，也不能丢弃恢复请求。
func TestResumeCloudAgentPiQueuesRestartWhileRunnerIsExiting(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	s := &Service{piRunners: map[string]context.CancelFunc{"run-a": cancel}}
	s.resumeCloudAgentPi("user-a", "run-a")

	if err := ctx.Err(); err != nil {
		t.Fatalf("resume cancelled the exiting Pi runner: %v", err)
	}
	if _, queued := s.piRunnerRestarts["run-a"]; !queued {
		t.Fatal("resume request was dropped while the previous runner was still exiting")
	}
}

func TestCloudAgentRunLeasePreventsDuplicateSessionAndReleases(t *testing.T) {
	coord := platform.NewCoordinatorWithRedis(nil, "replica-a")
	held, acquired, err := coord.AcquireLease(context.Background(), cloudAgentRunLeaseScope("run-leased"), 1, time.Minute)
	if err != nil || !acquired {
		t.Fatalf("setup lease acquire = (%v, %v), want acquired", acquired, err)
	}
	defer held.Release()

	// repo is intentionally nil: if runCloudAgentPiSession did not stop on the
	// held lease, loading the run from s.repo would panic or fail.
	s := &Service{coordinator: coord}
	if err := s.runCloudAgentPiSession(context.Background(), "user-a", "run-leased"); err != nil {
		t.Fatalf("session under held lease returned error: %v", err)
	}

	// Releasing the lease allows another replica/session to acquire it cleanly.
	held.Release()
	next, acquired, err := s.acquireCloudAgentRunLease(context.Background(), "run-leased")
	if err != nil || !acquired || next == nil {
		t.Fatalf("re-acquire after release = (%v, %v, %v), want acquired", next, acquired, err)
	}
	next.Release()
}

func TestCloudAgentRunLeaseHeartbeatRenewsAndCancelsOnLoss(t *testing.T) {
	coord := platform.NewCoordinatorWithRedis(nil, "replica-a")
	lease, acquired, err := coord.AcquireLease(context.Background(), cloudAgentRunLeaseScope("run-hb"), 1, 180*time.Millisecond)
	if err != nil || !acquired {
		t.Fatalf("acquire = (%v, %v)", acquired, err)
	}
	defer lease.Release()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var lost atomic.Bool
	lostCh := make(chan struct{}, 1)
	stop := startCloudAgentRunLeaseHeartbeat(ctx, "run-hb", lease, 180*time.Millisecond, 40*time.Millisecond, func() {
		lost.Store(true)
		cancel()
		select {
		case lostCh <- struct{}{}:
		default:
		}
	})
	defer stop()

	// Wait longer than the initial 180ms TTL: heartbeat renewals must keep the lease held.
	time.Sleep(260 * time.Millisecond)
	if lost.Load() {
		t.Fatal("lease heartbeat unexpectedly reported loss while active")
	}
	if _, otherAcquired, otherErr := coord.AcquireLease(context.Background(), cloudAgentRunLeaseScope("run-hb"), 1, time.Minute); otherErr != nil || otherAcquired {
		t.Fatalf("second replica acquired actively renewed lease: acquired=%v err=%v", otherAcquired, otherErr)
	}

	// Simulate lease loss (expired/evicted); heartbeat must detect and invoke onLost.
	lease.Release()
	select {
	case <-lostCh:
	case <-time.After(time.Second):
		t.Fatal("heartbeat did not detect released/lost lease")
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("session ctx not cancelled on lease loss: %v", ctx.Err())
	}
}

func TestHasActiveCloudAgentRunLeaseChecksRedisZCountAndFailsClosed(t *testing.T) {
	// Minimal RESP server that answers ZCOUNT with a controllable response.
	var mode atomic.Int32 // 1 = count 1, 0 = count 0, -1 = redis error
	mode.Store(1)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				for {
					line, readErr := r.ReadString('\n')
					if readErr != nil {
						return
					}
					if !strings.HasPrefix(line, "*") {
						return
					}
					argc, convErr := strconv.Atoi(strings.TrimSpace(line[1:]))
					if convErr != nil {
						return
					}
					args := make([]string, 0, argc)
					for i := 0; i < argc; i++ {
						lenLine, err := r.ReadString('\n')
						if err != nil || !strings.HasPrefix(lenLine, "$") {
							return
						}
						n, err := strconv.Atoi(strings.TrimSpace(lenLine[1:]))
						if err != nil {
							return
						}
						buf := make([]byte, n+2)
						if _, err := io.ReadFull(r, buf); err != nil {
							return
						}
						args = append(args, string(buf[:n]))
					}
					cmd := ""
					if len(args) > 0 {
						cmd = strings.ToUpper(args[0])
					}
					switch cmd {
					case "HELLO":
						_, _ = c.Write([]byte("-ERR unknown command 'HELLO'\r\n"))
					case "CLIENT":
						_, _ = c.Write([]byte("+OK\r\n"))
					case "ZCOUNT", "EVALSHA", "EVAL":
						switch mode.Load() {
						case 1:
							_, _ = c.Write([]byte(":1\r\n"))
						case 0:
							_, _ = c.Write([]byte(":0\r\n"))
						default:
							_, _ = c.Write([]byte("-ERR redis unavailable\r\n"))
						}
					default:
						_, _ = c.Write([]byte("+OK\r\n"))
					}
				}
			}(conn)
		}
	}()

	client := redis.NewClient(&redis.Options{
		Addr:                  ln.Addr().String(),
		MaxRetries:            -1,
		ContextTimeoutEnabled: true,
		Protocol:              2,
	})
	defer client.Close()

	s := &Service{coordinator: platform.NewCoordinatorWithRedis(client, "replica-b")}
	if !s.hasActiveCloudAgentRunLease(context.Background(), "run-1") {
		t.Fatal("expected ZCOUNT=1 to report active distributed lease")
	}
	mode.Store(0)
	if s.hasActiveCloudAgentRunLease(context.Background(), "run-1") {
		t.Fatal("expected ZCOUNT=0 to report no active distributed lease")
	}
	mode.Store(-1)
	if !s.hasActiveCloudAgentRunLease(context.Background(), "run-1") {
		t.Fatal("expected Redis error to fail closed and treat lease as active")
	}
}

func TestCloudAgentCancelHubMultiplexesSinglePSubscribeConnection(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var psubscribeCalls atomic.Int32
	var connMu sync.Mutex
	var subConns []net.Conn
	subReady := make(chan struct{}, 2)

	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				for {
					line, readErr := r.ReadString('\n')
					if readErr != nil || !strings.HasPrefix(line, "*") {
						return
					}
					argc, convErr := strconv.Atoi(strings.TrimSpace(line[1:]))
					if convErr != nil {
						return
					}
					args := make([]string, 0, argc)
					for i := 0; i < argc; i++ {
						lenLine, err := r.ReadString('\n')
						if err != nil || !strings.HasPrefix(lenLine, "$") {
							return
						}
						n, err := strconv.Atoi(strings.TrimSpace(lenLine[1:]))
						if err != nil {
							return
						}
						buf := make([]byte, n+2)
						if _, err := io.ReadFull(r, buf); err != nil {
							return
						}
						args = append(args, string(buf[:n]))
					}
					if len(args) == 0 {
						continue
					}
					switch strings.ToUpper(args[0]) {
					case "HELLO":
						_, _ = c.Write([]byte("-ERR unknown command 'HELLO'\r\n"))
					case "CLIENT":
						_, _ = c.Write([]byte("+OK\r\n"))
					case "PSUBSCRIBE":
						psubscribeCalls.Add(1)
						connMu.Lock()
						subConns = append(subConns, c)
						connMu.Unlock()
						pat := cloudAgentCancelPattern
						if len(args) > 1 {
							pat = args[1]
						}
						_, _ = c.Write([]byte(fmt.Sprintf("*3\r\n$10\r\npsubscribe\r\n$%d\r\n%s\r\n:1\r\n", len(pat), pat)))
						select {
						case subReady <- struct{}{}:
						default:
						}
					default:
						_, _ = c.Write([]byte("+OK\r\n"))
					}
				}
			}(conn)
		}
	}()

	client := redis.NewClient(&redis.Options{
		Addr:                  ln.Addr().String(),
		MaxRetries:            -1,
		ContextTimeoutEnabled: true,
		Protocol:              2,
	})
	defer client.Close()

	s := &Service{
		coordinator: platform.NewCoordinatorWithRedis(client, "replica-cancel"),
		piRunners:   map[string]context.CancelFunc{},
	}
	hub := s.ensureCloudAgentCancelHub(s.coordinator)
	if hub == nil {
		t.Fatal("expected cancel hub")
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()

	unreg1 := hub.register("run-1", cancel1)
	defer unreg1()
	unreg2 := hub.register("run-2", cancel2)
	defer unreg2()

	select {
	case <-subReady:
	case <-time.After(2 * time.Second):
		t.Fatal("PSUBSCRIBE was not established")
	}
	if calls := psubscribeCalls.Load(); calls != 1 {
		t.Fatalf("psubscribeCalls = %d, want single shared subscription", calls)
	}

	connMu.Lock()
	targetConn := subConns[0]
	connMu.Unlock()
	chan1 := cloudAgentCancelChannel("run-1")
	msg := fmt.Sprintf("*4\r\n$8\r\npmessage\r\n$%d\r\n%s\r\n$%d\r\n%s\r\n$6\r\ncancel\r\n",
		len(cloudAgentCancelPattern), cloudAgentCancelPattern, len(chan1), chan1)
	if _, err := targetConn.Write([]byte(msg)); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for ctx1.Err() == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if ctx1.Err() == nil {
		t.Fatal("run-1 context was not cancelled by pmessage")
	}
	if ctx2.Err() != nil {
		t.Fatalf("run-2 context was unexpectedly cancelled: %v", ctx2.Err())
	}

	stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer stopCancel()
	if err := s.StopCloudAgentRunners(stopCtx); err != nil {
		t.Fatalf("StopCloudAgentRunners: %v", err)
	}
}

func TestStopCloudAgentRunnersAndCloseContextRespectDeadline(t *testing.T) {
	t.Run("cancels active runners and prevents restarts", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		s := &Service{piRunners: map[string]context.CancelFunc{"run-1": cancel}}
		s.piRunnerWg.Add(1)
		go func() {
			defer s.piRunnerWg.Done()
			<-ctx.Done()
		}()

		stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Second)
		defer stopCancel()
		if err := s.StopCloudAgentRunners(stopCtx); err != nil {
			t.Fatalf("StopCloudAgentRunners = %v, want nil", err)
		}
		if !s.piRunnersClosed {
			t.Fatal("piRunnersClosed was not set")
		}
		// Subsequent start attempts after shutdown must be ignored.
		s.startCloudAgentPi("user-a", "run-2")
		if s.isCloudAgentPiRunnerActive("run-2") {
			t.Fatal("startCloudAgentPi admitted a runner after StopCloudAgentRunners")
		}
	})

	t.Run("bounded context does not block unboundedly on wedged runner", func(t *testing.T) {
		unblock := make(chan struct{})
		s := &Service{piRunners: map[string]context.CancelFunc{"run-stuck": func() {}}}
		s.piRunnerWg.Add(1)
		go func() {
			defer s.piRunnerWg.Done()
			<-unblock
		}()
		t.Cleanup(func() {
			close(unblock)
			s.piRunnerWg.Wait()
		})

		stopCtx, stopCancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer stopCancel()
		if err := s.StopCloudAgentRunners(stopCtx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("StopCloudAgentRunners = %v, want context.DeadlineExceeded", err)
		}

		closeCtx, closeCancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer closeCancel()
		if err := s.CloseContext(closeCtx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("CloseContext = %v, want context.DeadlineExceeded", err)
		}
	})
}

func TestStartCloudAgentPiDefers503And429AcrossDrainWindowAndFails502(t *testing.T) {
	prevBase, prevJitter := cloudAgentPiRetryBaseDelay, cloudAgentPiRetryMaxJitter
	cloudAgentPiRetryBaseDelay = 2 * time.Millisecond
	cloudAgentPiRetryMaxJitter = 0
	t.Cleanup(func() {
		cloudAgentPiRetryBaseDelay = prevBase
		cloudAgentPiRetryMaxJitter = prevJitter
	})

	for _, status := range []int{http.StatusServiceUnavailable, http.StatusTooManyRequests} {
		t.Run(fmt.Sprintf("HTTP_%d_defers_for_recovery", status), func(t *testing.T) {
			s, _, root := approvalPauseRoot(t)
			var calls atomic.Int32
			var ready atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if !ready.Load() {
					w.WriteHeader(status)
					_, _ = fmt.Fprintf(w, `{"error":"draining"}`)
					return
				}
				w.Header().Set("Content-Type", "application/x-ndjson")
				_, _ = fmt.Fprintln(w, `{"event":"settled"}`)
			}))
			defer server.Close()
			t.Setenv("YINGCE_AGENT_URL", server.URL)
			t.Setenv("YINGCE_AGENT_TOKEN", strings.Repeat("t", 32))
			t.Setenv("YINGCE_AGENT_BRIDGE_HOST", "127.0.0.1")

			s.disablePiRuntime = false
			s.startCloudAgentPi("user", root.ID)

			// Wait for the initial session's 4 attempts (0..3) to exhaust and defer cleanly.
			deadline := time.Now().Add(5 * time.Second)
			for (calls.Load() < 4 || s.isCloudAgentPiRunnerActive(root.ID)) && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if calls.Load() != 4 {
				t.Fatalf("calls = %d, want 4 (1 initial + 3 retries)", calls.Load())
			}
			if s.isCloudAgentPiRunnerActive(root.ID) {
				t.Fatal("in-memory runner entry was not cleared after deferring")
			}

			// Durable run must NOT be marked terminal failed while draining / backpressured.
			runAfterDrain, _ := agentInterjectionState(t, s, root.ID)
			if runAfterDrain.Status == "failed" || runAfterDrain.FailureMessage != "" {
				t.Fatalf("run prematurely failed during HTTP %d: status=%q failure=%q", status, runAfterDrain.Status, runAfterDrain.FailureMessage)
			}

			// Once yingce-agent becomes ready, recoverCloudAgentPiRunners picks the run back up.
			ready.Store(true)
			s.recoverCloudAgentPiRunners()
			deadline = time.Now().Add(5 * time.Second)
			for calls.Load() < 5 && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if calls.Load() < 5 {
				t.Fatalf("recoverCloudAgentPiRunners did not resume deferred run; calls=%d", calls.Load())
			}
		})
	}

	t.Run("HTTP_502_still_fails_after_retries", func(t *testing.T) {
		s, _, root := approvalPauseRoot(t)
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusBadGateway)
			_, _ = fmt.Fprint(w, `{"error":"bad gateway"}`)
		}))
		defer server.Close()
		t.Setenv("YINGCE_AGENT_URL", server.URL)
		t.Setenv("YINGCE_AGENT_TOKEN", strings.Repeat("t", 32))
		t.Setenv("YINGCE_AGENT_BRIDGE_HOST", "127.0.0.1")

		s.disablePiRuntime = false
		s.startCloudAgentPi("user", root.ID)

		deadline := time.Now().Add(5 * time.Second)
		for (calls.Load() < 4 || s.isCloudAgentPiRunnerActive(root.ID)) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if calls.Load() != 4 {
			t.Fatalf("calls = %d, want 4", calls.Load())
		}
		runAfter502, _ := agentInterjectionState(t, s, root.ID)
		if runAfter502.Status != "failed" {
			t.Fatalf("status = %q, want failed after 502 retries exhausted", runAfter502.Status)
		}
	})
}
