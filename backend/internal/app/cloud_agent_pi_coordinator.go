// Agent 协调器：负责启动/恢复 Agent 运行时进程，并通过 /model、/tool、/event
// 三个本地桥接把模型调用、工具执行和事件持久化交回 Go 业务层治理。
//
// 同一协调器的其余部分：
//   - cloud_agent_pi_request.go 组装运行时请求
//   - cloud_agent_pi_model.go   /model 桥：模型调用走平台文本任务
//   - cloud_agent_pi_bridge.go  /tool、/event 桥与消息转换

package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
	"yingce/backend/internal/agent/yingceagent"
	"yingce/backend/internal/model"
	"yingce/backend/internal/platform"
	"yingce/backend/internal/repository"
)

const (
	cloudAgentCancelChannelPrefix = "canvas:cloud-agent:cancel:"
	cloudAgentCancelPattern       = cloudAgentCancelChannelPrefix + "*"
	taskCancelChannelPrefix       = "canvas:task:cancel:"
)

type cloudAgentCancelHub struct {
	prefix  string
	mu      sync.Mutex
	waiters map[string]map[uint64]context.CancelFunc
	nextSeq uint64
	closed  bool
	started bool
	cancel  context.CancelFunc
	pubsub  *redis.PubSub
	wg      sync.WaitGroup
}

func (h *cloudAgentCancelHub) channelPrefix() string {
	if h != nil && h.prefix != "" {
		return h.prefix
	}
	return cloudAgentCancelChannelPrefix
}

func (s *Service) ensureTaskCancelHub() *cloudAgentCancelHub {
	if s == nil || s.coordinator == nil || !s.coordinator.HasRedis() {
		return nil
	}
	s.taskCancelHubMu.Lock()
	defer s.taskCancelHubMu.Unlock()
	if s.taskCancelClosed {
		return nil
	}
	if s.taskCancelHub == nil {
		s.taskCancelHub = &cloudAgentCancelHub{
			prefix:  taskCancelChannelPrefix,
			waiters: map[string]map[uint64]context.CancelFunc{},
		}
	}
	s.taskCancelHub.ensureStarted(s.coordinator.Redis())
	return s.taskCancelHub
}

func (s *Service) closeTaskCancelHubContext(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.taskCancelHubMu.Lock()
	s.taskCancelClosed = true
	hub := s.taskCancelHub
	s.taskCancelHubMu.Unlock()
	return hub.closeContext(ctx)
}

func (s *Service) publishTaskCancel(taskID string) {
	if s == nil || taskID == "" || s.coordinator == nil || !s.coordinator.HasRedis() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), platform.CoordinationTimeout)
	defer cancel()
	if err := s.coordinator.Redis().Publish(ctx, taskCancelChannelPrefix+taskID, "cancel").Err(); err != nil {
		log.Printf("[Task] publish cancel signal failed task=%s: %v", taskID, err)
	}
}

func (s *Service) ensureCloudAgentCancelHub(coord *platform.Coordinator) *cloudAgentCancelHub {
	if s == nil || coord == nil || !coord.HasRedis() {
		return nil
	}
	s.piRunnerMu.Lock()
	closed := s.piRunnersClosed
	s.piRunnerMu.Unlock()
	if closed {
		return nil
	}
	s.cancelHubMu.Lock()
	defer s.cancelHubMu.Unlock()
	if s.cancelHub == nil {
		s.cancelHub = &cloudAgentCancelHub{
			waiters: map[string]map[uint64]context.CancelFunc{},
		}
	}
	s.cancelHub.ensureStarted(coord.Redis())
	return s.cancelHub
}

func (h *cloudAgentCancelHub) ensureStarted(client *redis.Client) {
	if h == nil || client == nil {
		return
	}
	h.mu.Lock()
	if h.closed || h.started {
		h.mu.Unlock()
		return
	}
	h.started = true
	runCtx, cancelRun := context.WithCancel(context.Background())
	h.cancel = cancelRun
	h.wg.Add(1)
	h.mu.Unlock()

	go h.run(runCtx, client)
}

func (h *cloudAgentCancelHub) register(runID string, cancel context.CancelFunc) func() {
	if h == nil || runID == "" || cancel == nil {
		return func() {}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return func() {}
	}
	h.nextSeq++
	seq := h.nextSeq
	bucket := h.waiters[runID]
	if bucket == nil {
		bucket = map[uint64]context.CancelFunc{}
		h.waiters[runID] = bucket
	}
	bucket[seq] = cancel
	var once sync.Once
	return func() {
		once.Do(func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			if entries := h.waiters[runID]; entries != nil {
				delete(entries, seq)
				if len(entries) == 0 {
					delete(h.waiters, runID)
				}
			}
		})
	}
}

func (h *cloudAgentCancelHub) dispatch(channel string) {
	prefix := h.channelPrefix()
	if !strings.HasPrefix(channel, prefix) {
		return
	}
	runID := strings.TrimPrefix(channel, prefix)
	if runID == "" {
		return
	}
	h.mu.Lock()
	entries := h.waiters[runID]
	cancels := make([]context.CancelFunc, 0, len(entries))
	for _, cancel := range entries {
		cancels = append(cancels, cancel)
	}
	h.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func (h *cloudAgentCancelHub) setPubSub(ps *redis.PubSub) {
	h.mu.Lock()
	h.pubsub = ps
	closed := h.closed
	h.mu.Unlock()
	if closed && ps != nil {
		_ = ps.Close()
	}
}

func (h *cloudAgentCancelHub) run(ctx context.Context, client *redis.Client) {
	defer h.wg.Done()
	backoff := 100 * time.Millisecond
	for {
		if ctx.Err() != nil {
			return
		}
		ps := client.PSubscribe(ctx, h.channelPrefix()+"*")
		h.setPubSub(ps)
		if _, err := ps.Receive(ctx); err != nil {
			_ = ps.Close()
			h.setPubSub(nil)
			if ctx.Err() != nil {
				return
			}
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			backoff = min(backoff*2, 2*time.Second)
			continue
		}
		backoff = 100 * time.Millisecond
		for {
			msg, err := ps.ReceiveMessage(ctx)
			if err != nil {
				_ = ps.Close()
				h.setPubSub(nil)
				if ctx.Err() != nil {
					return
				}
				break
			}
			h.dispatch(msg.Channel)
		}
	}
}

func (h *cloudAgentCancelHub) closeContext(ctx context.Context) error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	clear(h.waiters)
	cancel := h.cancel
	ps := h.pubsub
	h.pubsub = nil
	h.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if ps != nil {
		_ = ps.Close()
	}
	done := make(chan struct{})
	go func() {
		h.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) closeCloudAgentCancelHubContext(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.cancelHubMu.Lock()
	hub := s.cancelHub
	s.cancelHubMu.Unlock()
	if hub == nil {
		return nil
	}
	return hub.closeContext(ctx)
}

const (
	cloudAgentRunLeaseTTL           = 90 * time.Second
	cloudAgentRunLeaseRenewInterval = 25 * time.Second
)

var (
	cloudAgentPiRetryBaseDelay = time.Second
	cloudAgentPiRetryMaxJitter = 500 * time.Millisecond
)

// isCloudAgentPiAdmissionTransient reports whether err is a remote yingce-agent
// 503 (draining / rolling restart) or 429 (admission backpressure) rejection.
// Keeping these durable runs active lets recoverCloudAgentPiRunners resume them
// across a rolling restart drain window (up to 120s) without prematurely marking
// them terminal "failed" after the short per-session retry loop.
func isCloudAgentPiAdmissionTransient(err error) bool {
	var transient *yingceagent.TransientError
	if !errors.As(err, &transient) {
		return false
	}
	return transient.StatusCode == http.StatusServiceUnavailable || transient.StatusCode == http.StatusTooManyRequests
}

func cloudAgentRunLeaseScope(runID string) string {
	return "cloud-agent:run:" + runID
}

func cloudAgentRunLeaseRedisKey(runID string) string {
	return "canvas:slots:" + cloudAgentRunLeaseScope(runID)
}

func (s *Service) cloudAgentLeaseCoordinator() *platform.Coordinator {
	if s == nil {
		return nil
	}
	s.workerRuntimeMu.Lock()
	coord := s.coordinator
	if coord == nil && s.platform != nil {
		coord = s.platform.Coordinator
	}
	s.workerRuntimeMu.Unlock()
	return coord
}

func (s *Service) acquireCloudAgentScopedLease(ctx context.Context, scope string) (*platform.SlotLease, bool, error) {
	coord := s.cloudAgentLeaseCoordinator()
	if coord == nil || scope == "" {
		return nil, true, nil
	}
	return coord.AcquireLease(ctx, scope, 1, cloudAgentRunLeaseTTL)
}

func (s *Service) acquireCloudAgentRunLease(ctx context.Context, runID string) (*platform.SlotLease, bool, error) {
	if runID == "" {
		return nil, true, nil
	}
	return s.acquireCloudAgentScopedLease(ctx, cloudAgentRunLeaseScope(runID))
}

func (s *Service) hasActiveCloudAgentScopedLease(ctx context.Context, scope string) bool {
	if s == nil || scope == "" {
		return false
	}
	coord := s.cloudAgentLeaseCoordinator()
	if coord == nil || !coord.HasRedis() {
		return false
	}
	leaseCtx, cancel := context.WithTimeout(ctx, runtimeCoordinationTimeout)
	defer cancel()
	active, err := coord.HasActiveSlot(leaseCtx, scope)
	// Redis 短暂故障时保守视为仍存活，避免多实例下重复拉起执行器。
	if err != nil || active {
		return true
	}
	return false
}

func (s *Service) hasActiveCloudAgentRunLease(ctx context.Context, runID string) bool {
	if s == nil || runID == "" {
		return false
	}
	if s.isCloudAgentPiRunnerActive(runID) {
		return true
	}
	return s.hasActiveCloudAgentScopedLease(ctx, cloudAgentRunLeaseScope(runID))
}

func (s *Service) hasAnyActiveCloudAgentLease(ctx context.Context, runID, mediaTaskID string) bool {
	if s.hasActiveCloudAgentRunLease(ctx, runID) {
		return true
	}
	if s.hasActiveCloudAgentScopedLease(ctx, "cloud-agent:batch:"+runID) {
		return true
	}
	if mediaTaskID != "" && s.hasActiveCloudAgentScopedLease(ctx, "cloud-agent:media:"+runID+":"+mediaTaskID) {
		return true
	}
	return false
}

func cloudAgentCancelChannel(runID string) string {
	return "canvas:cloud-agent:cancel:" + runID
}

func (s *Service) publishCloudAgentCancel(runID string) {
	if s == nil || runID == "" {
		return
	}
	coord := s.cloudAgentLeaseCoordinator()
	if coord == nil || !coord.HasRedis() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), runtimeCoordinationTimeout)
	defer cancel()
	if err := coord.Redis().Publish(ctx, cloudAgentCancelChannel(runID), "cancel").Err(); err != nil {
		log.Printf("[Agent] publish cancel signal failed run=%s: %v", runID, err)
	}
}

func startCloudAgentRunLeaseHeartbeat(ctx context.Context, runID string, lease *platform.SlotLease, ttl, interval time.Duration, onLost func()) func() {
	return startCloudAgentRunLeaseHeartbeatWithCheck(ctx, runID, lease, ttl, interval, onLost, nil)
}

func startCloudAgentRunLeaseHeartbeatWithCheck(ctx context.Context, runID string, lease *platform.SlotLease, ttl, interval time.Duration, onLost func(), onCheckCancelled func() bool) func() {
	return startSlotHeartbeat(ctx, runID, lease, ttl, interval, onLost, onCheckCancelled)
}

func startSlotHeartbeat(ctx context.Context, runID string, lease *platform.SlotLease, ttl, interval time.Duration, onLost func(), onCheckCancelled func() bool) func() {
	if lease == nil || interval <= 0 {
		return func() {}
	}
	heartbeatCtx, cancelHeartbeat := context.WithCancel(ctx)
	exited := make(chan struct{})
	graceWindow := ttl - min(15*time.Second, ttl/3)
	if graceWindow <= 0 {
		graceWindow = ttl / 2
	}
	go func() {
		defer close(exited)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		lastRenewedAt := time.Now()
		for {
			select {
			case <-heartbeatCtx.Done():
				return
			case <-ticker.C:
				if onCheckCancelled != nil && onCheckCancelled() {
					return
				}
				renewCtx, cancelRenew := context.WithTimeout(heartbeatCtx, runtimeCoordinationTimeout)
				err := lease.Renew(renewCtx)
				cancelRenew()
				if err == nil {
					lastRenewedAt = time.Now()
					continue
				}
				if heartbeatCtx.Err() != nil {
					return
				}
				// 租约明确失效（已被淘汰或过期）或距上次续租已临近 TTL 边界时主动退让，
				// 防止网络分区后与接管实例同时调用模型造成双计费。
				if errors.Is(err, platform.ErrLeaseLost) || time.Since(lastRenewedAt) >= graceWindow {
					log.Printf("lease lost id=%s: %v", runID, err)
					if onLost != nil {
						onLost()
					}
					return
				}
				log.Printf("lease renew transient failure id=%s: %v", runID, err)
			}
		}
	}()
	var stopOnce sync.Once
	return func() {
		stopOnce.Do(func() {
			cancelHeartbeat()
			<-exited
		})
	}
}

// startCloudAgentPi 是唯一的生产入口
func (s *Service) startCloudAgentPi(userID, runID string) {
	if s == nil || s.disablePiRuntime || runID == "" {
		return
	}

	s.piRunnerMu.Lock()
	if s.piRunners == nil {
		s.piRunners = make(map[string]context.CancelFunc)
	}
	if s.piRunnersClosed {
		s.piRunnerMu.Unlock()
		return
	}

	// Recovery scans run periodically, and create/idempotency paths may also
	// request a start. A duplicate request must not cancel and restart the live
	// Pi session: both processes would then write the same run checkpoint and
	// session file concurrently.
	if _, exists := s.piRunners[runID]; exists {
		s.piRunnerMu.Unlock()
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.piRunners[runID] = cancel
	s.piRunnerWg.Add(1)
	s.piRunnerMu.Unlock()

	go func() {
		defer func() {
			s.piRunnerMu.Lock()
			delete(s.piRunners, runID)
			_, restart := s.piRunnerRestarts[runID]
			delete(s.piRunnerRestarts, runID)
			s.piRunnerMu.Unlock()
			// 先登记新会话再 Done，关闭流程等待时不会漏掉刚恢复的会话。
			if restart {
				s.startCloudAgentPi(userID, runID)
			}
			s.piRunnerWg.Done()
		}()
		defer func() {
			if rec := recover(); rec != nil {
				s.handleCloudAgentGoroutinePanic("cloud_agent_pi_session", userID, runID, rec)
			}
		}()

		if err := s.runCloudAgentPiSession(ctx, userID, runID); err != nil && !errors.Is(err, context.Canceled) {
			if isCloudAgentPiAdmissionTransient(err) {
				log.Printf("[Agent] session deferred during remote drain/backpressure run=%s: %v", runID, err)
				return
			}
			log.Printf("[Agent] session failed run=%s: %v", runID, err)
			s.failPiRunner(runID, userID, errors.New(cloudAgentUserFailureMessage(runID, err)))
		}
	}()
}

// resumeCloudAgentPi 用于审批后恢复运行。审批暂停的会话在中止后仍要刷新事件和
// 会话快照，用户很快批准时它可能还没退出；这时不能像普通重复启动那样丢弃，
// 而是登记一次重启，等旧会话退出后用已保存的恢复提示词继续。
func (s *Service) resumeCloudAgentPi(userID, runID string) {
	if s == nil || s.disablePiRuntime || runID == "" {
		return
	}
	s.piRunnerMu.Lock()
	if _, exists := s.piRunners[runID]; exists && !s.piRunnersClosed {
		if s.piRunnerRestarts == nil {
			s.piRunnerRestarts = make(map[string]struct{})
		}
		s.piRunnerRestarts[runID] = struct{}{}
		s.piRunnerMu.Unlock()
		return
	}
	s.piRunnerMu.Unlock()
	s.startCloudAgentPi(userID, runID)
}

// StopCloudAgentRunners cancels every active Pi session and approved media
// waiter, stops new ones from starting, and waits until they exit or ctx
// expires.
func (s *Service) StopCloudAgentRunners(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// 先排空审批后收尾，防止收尾阶段重新拉起新的 Pi 会话或媒体等待。
	followUpErr := waitCloseStep(ctx, s.closeCloudAgentApprovalFollowUps)
	return errors.Join(
		followUpErr,
		s.closeCloudAgentPiRunnersContext(ctx),
		s.closeApprovedCloudAgentMediaWaitersContext(ctx),
		s.closeCloudAgentCancelHubContext(ctx),
	)
}

// closeCloudAgentPiRunners cancels and joins every Pi session before the
// service's database and other dependencies are closed. Without the join, a
// test or graceful shutdown can close the repository while a child runtime is
// still persisting its final checkpoint.
func (s *Service) closeCloudAgentPiRunners() {
	_ = s.closeCloudAgentPiRunnersContext(context.Background())
}

func (s *Service) closeCloudAgentPiRunnersContext(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	s.piRunnerMu.Lock()
	s.piRunnersClosed = true
	clear(s.piRunnerRestarts)
	cancels := make([]context.CancelFunc, 0, len(s.piRunners))
	for _, cancel := range s.piRunners {
		cancels = append(cancels, cancel)
	}
	s.piRunnerMu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}
	done := make(chan struct{})
	go func() {
		s.piRunnerWg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) startApprovedCloudAgentMediaWaiter(userID, runID, mediaTaskID string) {
	if s == nil || runID == "" || mediaTaskID == "" {
		return
	}
	key := runID + ":" + mediaTaskID
	ctx, cancel := context.WithCancel(context.Background())

	s.approvedMediaMu.Lock()
	if s.approvedMediaClosed {
		s.approvedMediaMu.Unlock()
		cancel()
		return
	}
	if s.approvedMediaWaiters == nil {
		s.approvedMediaWaiters = make(map[string]context.CancelFunc)
	}
	if _, exists := s.approvedMediaWaiters[key]; exists {
		s.approvedMediaMu.Unlock()
		cancel()
		return
	}
	s.approvedMediaWaiters[key] = cancel
	s.approvedMediaWg.Add(1)
	s.approvedMediaMu.Unlock()

	go func() {
		defer func() {
			cancel()
			s.approvedMediaMu.Lock()
			delete(s.approvedMediaWaiters, key)
			s.approvedMediaMu.Unlock()
			s.approvedMediaWg.Done()
		}()
		defer func() {
			if rec := recover(); rec != nil {
				s.handleCloudAgentGoroutinePanic("cloud_agent_approved_media_waiter", userID, runID, rec)
			}
		}()

		if err := s.finishApprovedCloudAgentMedia(ctx, userID, runID, mediaTaskID); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("[Agent] approved media resume failed run=%s: %v", runID, err)
			s.failPiRunner(runID, userID, errors.New(cloudAgentUserFailureMessage(runID, err)))
		}
	}()
}

func (s *Service) closeApprovedCloudAgentMediaWaiters() {
	_ = s.closeApprovedCloudAgentMediaWaitersContext(context.Background())
}

func (s *Service) closeApprovedCloudAgentMediaWaitersContext(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.approvedMediaMu.Lock()
	s.approvedMediaClosed = true
	cancels := make([]context.CancelFunc, 0, len(s.approvedMediaWaiters))
	for _, cancel := range s.approvedMediaWaiters {
		cancels = append(cancels, cancel)
	}
	s.approvedMediaMu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}
	done := make(chan struct{})
	go func() {
		s.approvedMediaWg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) handleCloudAgentGoroutinePanic(scope, userID, runID string, recovered any) {
	slog.Error("cloud agent worker panic recovered", "scope", scope, "runId", runID, "panic", recovered, "stack", string(debug.Stack()))
	if runID != "" && userID != "" {
		s.failPiRunner(runID, userID, errors.New("Agent 执行遇到内部异常，请重试"))
	}
}

func (s *Service) failPiRunner(runID, userID string, cause error) {
	if s == nil || s.repo == nil {
		return
	}
	var lastErr error
	var lastRevision int64
	for attempt := 0; attempt < 8; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 20 * time.Millisecond)
		}
		run, err := s.repo.CloudAgent(userID, runID)
		if err != nil {
			return
		}
		if cloudAgentRunTerminal(run.Status) {
			return
		}
		lastRevision = run.Revision
		err = s.repo.MutateCloudAgent(userID, runID, run.Revision, func(current *model.CloudAgentExecution, _ *repository.Repository) error {
			if cloudAgentRunTerminal(current.Status) {
				return nil
			}
			current.Status = "failed"
			current.CleanupPending = true
			current.FailureMessage = cause.Error()
			state, decodeErr := cloudAgentDecode(current)
			if decodeErr == nil {
				state.LastError = cause.Error()
				cloudAgentDropInterjections(runID, "本轮已结束："+truncateRunes(cause.Error(), 120), &state)
				payload := map[string]any{"text": cause.Error()}
				if agentModelErrorReason(cause) == agentModelFailureSubmission {
					payload["reason"], payload["taskId"] = string(agentModelFailureSubmission), state.ActiveTaskID
				}
				state.event(runID, "run_failed", payload)
				return cloudAgentSave(current, &state)
			}
			return nil
		})
		if agentStorageCapacityError(err) {
			err = s.repo.MarkCloudAgentFailed(userID, runID, run.Revision, cause.Error())
		}
		if !errors.Is(err, repository.ErrCreationConflict) {
			if err != nil {
				log.Printf("[Agent] failure checkpoint unavailable run=%s: %v", runID, err)
			}
			return
		}
		lastErr = err
	}
	if errors.Is(lastErr, repository.ErrCreationConflict) {
		if latest, readErr := s.repo.CloudAgentStateRow(userID, runID); readErr == nil && !cloudAgentRunTerminal(latest.Status) {
			lastRevision = latest.Revision
		}
		if markErr := s.repo.MarkCloudAgentFailed(userID, runID, lastRevision, cause.Error()); markErr != nil {
			log.Printf("[Agent] failure checkpoint CAS exhausted run=%s: %v", runID, markErr)
		}
	}
}

func (s *Service) stopCloudAgentPi(runID string) {
	s.piRunnerMu.Lock()
	cancel := s.piRunners[runID]
	s.piRunnerMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *Service) isCloudAgentPiRunnerActive(runID string) bool {
	s.piRunnerMu.Lock()
	_, exists := s.piRunners[runID]
	s.piRunnerMu.Unlock()
	return exists
}

func (s *Service) isCloudAgentRunTrackedInMemory(runID, mediaTaskID string) bool {
	if s.isCloudAgentPiRunnerActive(runID) {
		return true
	}
	s.approvedMediaMu.Lock()
	defer s.approvedMediaMu.Unlock()
	if _, exists := s.approvedMediaWaiters["batch:"+runID]; exists {
		return true
	}
	if mediaTaskID != "" {
		if _, exists := s.approvedMediaWaiters[runID+":"+mediaTaskID]; exists {
			return true
		}
	}
	return false
}

var lastExpiredResourceLeaseSweepUnix atomic.Int64

func (s *Service) recoverCloudAgentPiRunners() {
	if s == nil || s.repo == nil {
		return
	}
	now := time.Now().UTC()
	last := lastExpiredResourceLeaseSweepUnix.Load()
	if now.Unix()-last >= 60 && lastExpiredResourceLeaseSweepUnix.CompareAndSwap(last, now.Unix()) {
		if err := s.repo.ReleaseExpiredCloudAgentResourceLeases(now); err != nil {
			log.Printf("[Agent] expired resource lease cleanup failed: %v", err)
		}
	}

	obsNow := time.Now()
	if expiredHeaders, expErr := s.repo.ExpiredPageObservationCloudAgentHeaders(obsNow, 50); expErr != nil {
		log.Printf("[Agent] expired page observation scan failed: %v", expErr)
	} else {
		for _, header := range expiredHeaders {
			run, fullErr := s.repo.CloudAgent(header.UserID, header.ID)
			if fullErr != nil {
				if !errors.Is(fullErr, gorm.ErrRecordNotFound) {
					log.Printf("[Agent] recovery load expired waiting_user run=%s failed: %v", header.ID, fullErr)
				}
				continue
			}
			fullState, fullDecodeErr := cloudAgentDecode(run)
			if fullDecodeErr != nil {
				if failErr := s.repo.MarkCloudAgentFailed(run.UserID, run.ID, run.Revision); failErr != nil && !errors.Is(failErr, repository.ErrCreationConflict) {
					log.Printf("[Agent] mark corrupted waiting_user run=%s failed: %v", run.ID, failErr)
				}
				continue
			}
			if cloudAgentPageObservationExpired(run, &fullState, obsNow) {
				if expireErr := s.expireCloudAgentPageObservation(run, &fullState); expireErr != nil && !errors.Is(expireErr, repository.ErrCreationConflict) {
					log.Printf("[Agent] page observation timeout run=%s: %v", run.ID, expireErr)
				}
				continue
			}
			if run.Status == "waiting_user" && run.PageObservationExpiresAt != nil {
				// 兼容迁移回填或陈旧索引列：按真实 PendingPageObservation 重算并写回/清空 page_observation_expires_at，避免每 3s 热循环。
				if syncErr := s.repo.MutateCloudAgent(run.UserID, run.ID, run.Revision, func(current *model.CloudAgentExecution, _ *repository.Repository) error {
					if current.Status != "waiting_user" {
						return nil
					}
					return cloudAgentSave(current, &fullState)
				}); syncErr != nil && !errors.Is(syncErr, repository.ErrCreationConflict) {
					log.Printf("[Agent] sync page observation deadline run=%s: %v", run.ID, syncErr)
				}
			}
		}
	}

	cursor := ""
	for {
		headers, err := s.repo.ActiveCloudAgentHeadersAfter(cursor, 50)
		if err != nil {
			log.Printf("[Agent] recovery scan failed: %v", err)
			return
		}

		mediaTaskIDs := make([]string, 0, len(headers))
		for _, header := range headers {
			if cloudAgentRunTerminal(header.Status) && header.CleanupPending && header.MediaTaskID != "" {
				mediaTaskIDs = append(mediaTaskIDs, header.MediaTaskID)
			}
		}
		mediaTaskStatuses := make(map[string]model.TaskStatus, len(mediaTaskIDs))
		if len(mediaTaskIDs) > 0 {
			if tasks, taskErr := s.repo.TasksByIDs(mediaTaskIDs); taskErr == nil {
				for _, task := range tasks {
					mediaTaskStatuses[task.ID] = task.Status
				}
			}
		}

		for _, header := range headers {
			cursor = header.ID
			if cloudAgentRunTerminal(header.Status) {
				// Cleanup is resumable after HTTP cancellation times out or a worker
				// exits. The terminal branch never starts a model/session again.
				if header.CleanupPending && !s.isCloudAgentRunTrackedInMemory(header.ID, header.MediaTaskID) && !s.hasAnyActiveCloudAgentLease(context.Background(), header.ID, header.MediaTaskID) {
					if header.MediaTaskID != "" {
						if status, ok := mediaTaskStatuses[header.MediaTaskID]; ok && (status == model.TaskStatusQueued || status == model.TaskStatusRunning) {
							continue
						}
					}
					s.startCloudAgentPi(header.UserID, header.ID)
				}
				continue
			}
			// 跳过等待状态
			if header.Status == "waiting_approval" {
				continue
			}
			// Fast path: runs already owned by an active Pi runner, media waiter,
			// media batch runner, or another replica's distributed lease need no
			// DB hydration on every 3s recovery tick.
			if s.isCloudAgentRunTrackedInMemory(header.ID, header.MediaTaskID) || s.hasAnyActiveCloudAgentLease(context.Background(), header.ID, header.MediaTaskID) {
				continue
			}
			if header.MediaTaskID != "" {
				s.startApprovedCloudAgentMediaWaiter(header.UserID, header.ID, header.MediaTaskID)
				continue
			}
			// Slow path: hydrate only runs that genuinely need recovery after restart.
			run, loadErr := s.repo.CloudAgent(header.UserID, header.ID)
			if loadErr != nil {
				if !errors.Is(loadErr, gorm.ErrRecordNotFound) {
					log.Printf("[Agent] recovery load run=%s failed: %v", header.ID, loadErr)
				}
				continue
			}
			// 批准后的媒体任务仍在生成。进程重启后内存 waiter 已经消失，这里按
			// 持久化的任务 ID 重建；不能同时再启动一轮模型步骤。
			state, decodeErr := cloudAgentDecode(run)
			if decodeErr == nil && state.MediaTaskID != "" {
				s.startApprovedCloudAgentMediaWaiter(run.UserID, run.ID, state.MediaTaskID)
				continue
			}
			// 批次执行器同理：按持久化的批次状态重新挂上，不另起模型步骤。
			if decodeErr == nil && cloudAgentMediaBatchActive(&state) {
				s.startCloudAgentMediaBatchRunner(run.UserID, run.ID)
				continue
			}
			// 长时间无任何存活任务与事件进展的孤立运行直接按卡死收尾，避免恢复循环无限空转。
			if s.terminateStuckCloudAgent(run) {
				continue
			}
			s.startCloudAgentPi(run.UserID, run.ID)
		}

		if len(headers) < 50 {
			return
		}
	}
}

// runCloudAgentPiSession 核心会话管理
func (s *Service) runCloudAgentPiSession(ctx context.Context, userID, runID string) error {
	lease, acquired, err := s.acquireCloudAgentRunLease(ctx, runID)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Redis 短暂不可用时不能强行并发运行，也不能把可能正由其他实例执行的运行标为失败。
		log.Printf("[Agent] acquire run lease unavailable run=%s: %v", runID, err)
		return nil
	}
	if !acquired {
		return nil
	}
	sessionCtx, cancelSession := context.WithCancel(ctx)
	defer cancelSession()
	if hub := s.ensureCloudAgentCancelHub(s.cloudAgentLeaseCoordinator()); hub != nil {
		unregisterCancel := hub.register(runID, cancelSession)
		defer unregisterCancel()
	}
	var leaseLost atomic.Bool
	if lease != nil {
		stopHeartbeat := startCloudAgentRunLeaseHeartbeatWithCheck(sessionCtx, runID, lease, cloudAgentRunLeaseTTL, cloudAgentRunLeaseRenewInterval, func() {
			leaseLost.Store(true)
			cancelSession()
		}, func() bool {
			if s.repo == nil {
				return false
			}
			status, statusErr := s.repo.CloudAgentStatus(runID)
			if statusErr == nil && cloudAgentRunTerminal(status) {
				cancelSession()
				return true
			}
			return false
		})
		defer func() {
			stopHeartbeat()
			lease.Release()
		}()
	}

	// Terminal cleanup must also work when the runtime/input cannot be decoded.
	run, err := s.repo.CloudAgent(userID, runID)
	if err != nil {
		return fmt.Errorf("load run: %w", err)
	}
	if cloudAgentRunTerminal(run.Status) {
		return s.finishCloudAgentCleanup(sessionCtx, run)
	}
	task, state, err := s.cloudAgentTask(userID, runID)
	if err != nil {
		return fmt.Errorf("load task: %w", err)
	}

	runtimeState, err := cloudAgentDecode(run)
	if err != nil {
		return fmt.Errorf("decode state: %w", err)
	}

	if err := s.RequireSkillAccess(userID); err != nil {
		return err
	}

	// 已批准的调用还没执行：只能由审批收尾执行一次，执行后它会带着结果恢复运行。
	// 这里开一轮模型会用原始提示词重跑用户请求，并和收尾争写检查点（见
	// cloud_agent_approval_followup.go）。决定请求还在处理时只退出，否则接手收尾。
	if cloudAgentApprovedCallPending(run, &runtimeState, "") {
		s.startCloudAgentApprovalFollowUp(userID, runID, runtimeState.Approval.ID)
		return nil
	}
	if run.Status == "waiting_user" || runtimeState.PendingPageObservation != nil {
		return nil
	}

	// 2. 解析输入
	input := map[string]any{}
	if err := json.Unmarshal([]byte(task.InputJSON), &input); err != nil {
		return fmt.Errorf("parse input: %w", err)
	}

	canonical := stateCanonicalFromInput(input)
	if len(canonical.Messages) == 0 {
		return fmt.Errorf("no initial messages")
	}

	// 3. 确定模型
	modelID := firstNonEmpty(state.Request.ChannelModelKey, state.Request.Model)
	if modelID == "" {
		return fmt.Errorf("no model specified")
	}

	// 4. 准备会话文件
	loadSessionState := func(reloadRun bool) (string, bool, error) {
		if reloadRun {
			freshRun, runErr := s.repo.CloudAgent(userID, runID)
			if runErr != nil {
				return "", false, fmt.Errorf("load run: %w", runErr)
			}
			if cloudAgentRunTerminal(freshRun.Status) {
				return "", true, s.finishCloudAgentCleanup(sessionCtx, freshRun)
			}
			freshState, decErr := cloudAgentDecode(freshRun)
			if decErr != nil {
				return "", false, fmt.Errorf("decode state: %w", decErr)
			}
			run = freshRun
			runtimeState = freshState
			if cloudAgentApprovedCallPending(run, &runtimeState, "") {
				s.startCloudAgentApprovalFollowUp(userID, runID, runtimeState.Approval.ID)
				return "", true, nil
			}
			if run.Status == "waiting_user" || runtimeState.PendingPageObservation != nil {
				return "", true, nil
			}
		}
		sessionJSONL, _ := input["piSessionJSONL"].(string)
		// ownSession 表示快照是本轮自己落库的，而不是续轮沿用的上一轮会话。
		ownSession := false
		if saved, sessionErr := s.repo.CloudAgentPiSession(userID, runID); sessionErr == nil && saved != nil && saved.SessionJSONL != "" {
			sessionJSONL = saved.SessionJSONL
			ownSession = true
		} else if sessionErr != nil && !errors.Is(sessionErr, gorm.ErrRecordNotFound) {
			return "", false, fmt.Errorf("load session: %w", sessionErr)
		}
		// 崩溃恢复：最后答案已写进会话快照、运行却没来得及标记完成。这一回合已经结束，
		// 直接收尾；再启动运行时会对同一提示词再调用一次模型、多扣一次费。
		// 例外：完成闸写下的插话续跑与待办催办提示词（completeCloudAgentPiRun）晚于快照里的
		// 最终回答，必须真正跑出去——清空收尾会让已标记送达的插话或催办永远到不了模型。
		if ownSession && cloudAgentPiTurnSettled(sessionJSONL, &runtimeState) {
			if !cloudAgentPiResumePromptDeliversInterjection(&runtimeState) &&
				!cloudAgentPiResumePromptNudgesPlan(&runtimeState) &&
				!cloudAgentPiResumePromptNudgesRequiredAction(&runtimeState) {
				if runtimeState.PiResumePrompt != "" {
					if err := s.saveCloudAgentPiResumePrompt(userID, runID, ""); err != nil {
						return "", false, err
					}
				}
				return "", true, s.completeCloudAgentPiRun(userID, runID)
			}
		}
		return sessionJSONL, false, nil
	}

	buildAttemptRequest := func(reloadRun bool) (cloudAgentPiProcessRequest, bool, error) {
		sessionJSONL, done, loadErr := loadSessionState(reloadRun)
		if done || loadErr != nil {
			return cloudAgentPiProcessRequest{}, done, loadErr
		}
		// 5. 构建完整的 Pi 请求（核心重构）
		req, buildErr := s.buildEnhancedPiRequest(sessionCtx, EnhancedPiRequestParams{
			UserID:       userID,
			RunID:        runID,
			CanvasID:     state.Request.CanvasID,
			Prompt:       state.Request.Prompt,
			SystemPrompt: canonical.SystemPrompt,
			ModelID:      modelID,
			RuntimeState: &runtimeState,
			Canonical:    &canonical,
			SessionJSONL: sessionJSONL,
		})
		if buildErr != nil {
			return cloudAgentPiProcessRequest{}, false, fmt.Errorf("build request: %w", buildErr)
		}
		// 6. 如果是恢复会话，使用恢复提示词
		if len(sessionJSONL) > 0 {
			req.Prompt = firstNonEmpty(runtimeState.PiResumePrompt, state.Request.Prompt)
		}
		return req, false, nil
	}

	request, done, err := buildAttemptRequest(false)
	if done || err != nil {
		return err
	}

	// 7. 运行 Pi 会话（对远端 yingce-agent 瞬态 429/502/503/断流做最多 3 次带抖动重试，绝不回退内嵌 Node）
	var pausedForApproval atomic.Bool
	bridge := cloudAgentPiBridge{
		Model: func(callCtx context.Context, payload map[string]json.RawMessage) (any, error) {
			result, err := s.cloudAgentPiModel(callCtx, userID, runID, payload)
			// A model request can encounter durable approval state before the runtime
			// receives a /tool pause. Keep the admission guard and pause this session.
			if errors.Is(err, errCloudAgentAwaitingApproval) {
				pausedForApproval.Store(true)
				return map[string]any{"pause": true, "reason": "awaiting_approval"}, nil
			}
			return result, err
		},
		Tool: func(callCtx context.Context, payload map[string]json.RawMessage) (any, error) {
			result, err := s.cloudAgentPiTool(callCtx, userID, runID, payload)
			if paused, ok := result.(map[string]any); ok && paused["pause"] == true {
				pausedForApproval.Store(true)
			}
			return result, err
		},
		Event: func(callCtx context.Context, payload map[string]json.RawMessage) (any, error) {
			return s.cloudAgentPiEvent(callCtx, userID, runID, payload)
		},
	}
	for attempt := 0; attempt <= 3; attempt++ {
		if attempt > 0 {
			freshRequest, attemptDone, rebuildErr := buildAttemptRequest(true)
			if attemptDone || rebuildErr != nil {
				return rebuildErr
			}
			request = freshRequest
		}
		err = runCloudAgentPi(sessionCtx, request, bridge)
		if err == nil || leaseLost.Load() || pausedForApproval.Load() || ctx.Err() != nil {
			break
		}
		var transient *yingceagent.TransientError
		if !errors.As(err, &transient) || attempt == 3 {
			break
		}
		if s.cloudAgentRunPausedForInput(userID, runID) {
			break
		}
		wait := transient.RetryAfter
		if wait <= 0 {
			wait = time.Duration(1<<attempt) * cloudAgentPiRetryBaseDelay
		}
		if cloudAgentPiRetryMaxJitter > 0 {
			wait += time.Duration(rand.Int64N(int64(cloudAgentPiRetryMaxJitter)))
		}
		log.Printf("[Agent] transient remote failure run=%s attempt=%d/%d retry_in=%s: %v", runID, attempt+1, 3, wait, err)
		timer := time.NewTimer(wait)
		select {
		case <-sessionCtx.Done():
			timer.Stop()
			err = sessionCtx.Err()
			attempt = 3
		case <-timer.C:
		}
	}
	if err != nil {
		if leaseLost.Load() {
			return context.Canceled
		}
		// The runtime can abort a prompt before the in-process pause flag is set
		// (for example when the SDK races into a second model request). The durable
		// run state is authoritative: an approval/user wait owns the next action
		// and must never be converted into a terminal runtime failure.
		paused := pausedForApproval.Load() || s.cloudAgentRunPausedForInput(userID, runID)
		if paused {
			log.Printf("[Agent] session error after durable pause ignored run=%s: %v", runID, err)
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}

	if leaseLost.Load() {
		return context.Canceled
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	// The same durable check covers a clean runtime exit after an asynchronous
	// abort, when the local atomic flag was not observed by this coordinator.
	if pausedForApproval.Load() || s.cloudAgentRunPausedForInput(userID, runID) {
		return nil
	}

	// 8. 清理恢复提示词
	if runtimeState.PiResumePrompt != "" {
		if err := s.saveCloudAgentPiResumePrompt(userID, runID, ""); err != nil {
			return err
		}
	}

	// 9. 完成运行
	return s.completeCloudAgentPiRun(userID, runID)
}

func (s *Service) cloudAgentRunPausedForInput(userID, runID string) bool {
	if s == nil || s.repo == nil || userID == "" || runID == "" {
		return false
	}
	run, err := s.repo.CloudAgent(userID, runID)
	if err != nil {
		return false
	}
	return run.Status == "waiting_approval" || run.Status == "waiting_user"
}

// cloudAgentPiTurnSettled 判断本轮是否已在会话里完整结束：本轮已有成功的助手回复，
// 没有挂着的任务或审批，且会话最后一条消息是不带工具调用的正常结束回复。
// 只能用于本轮自己落库的快照：运行时的事件按顺序提交，助手回复计数增长之前，
// 含本轮用户提示的快照已经落库，所以最后一条完成回复一定属于本轮。
// 续轮沿用的上一轮会话最后一条也是完成回复，不能据此收尾。
func cloudAgentPiTurnSettled(sessionJSONL string, state *cloudAgentRuntime) bool {
	if sessionJSONL == "" || state == nil || state.PiAssistantResponses == 0 {
		return false
	}
	if state.ActiveTaskID != "" || state.MediaTaskID != "" || state.Approval != nil || cloudAgentMediaBatchActive(state) {
		return false
	}
	lines := strings.Split(strings.TrimRight(sessionJSONL, "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		var entry struct {
			Type    string `json:"type"`
			Message struct {
				Role       string `json:"role"`
				StopReason string `json:"stopReason"`
				Content    []struct {
					Type string `json:"type"`
				} `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal([]byte(lines[i]), &entry); err != nil {
			return false
		}
		if entry.Type != "message" {
			continue
		}
		if entry.Message.Role != "assistant" || entry.Message.StopReason != "stop" {
			return false
		}
		for _, block := range entry.Message.Content {
			if block.Type == "toolCall" {
				return false
			}
		}
		return true
	}
	return false
}

// completeCloudAgentPiRun 完成运行
func (s *Service) completeCloudAgentPiRun(userID, runID string) error {
	for attempt := 0; attempt < 4; attempt++ {
		run, err := s.repo.CloudAgent(userID, runID)
		if err != nil {
			return err
		}

		// 检查终止状态
		if cloudAgentRunTerminal(run.Status) || run.Status == "waiting_approval" || run.Status == "waiting_user" {
			return nil
		}

		state, err := cloudAgentDecode(run)
		if err != nil {
			return err
		}

		// 检查是否有未完成的任务
		if state.ActiveTaskID != "" || state.MediaTaskID != "" || state.Approval != nil || cloudAgentMediaBatchActive(&state) {
			return nil
		}

		// 验证：必须有真实的助手响应（防止伪装完成）
		if state.PiAssistantResponses == 0 {
			return fmt.Errorf("no assistant response, refusing to mark as completed")
		}

		// 原子更新状态与成功记忆候选。
		resumed := false
		err = s.repo.MutateCloudAgent(userID, runID, run.Revision, func(current *model.CloudAgentExecution, txRepo *repository.Repository) error {
			if cloudAgentRunTerminal(current.Status) || current.Status == "waiting_approval" || current.Status == "waiting_user" {
				return nil
			}

			// 运行自然结束但队列里还有插话：它们没赶上最后一次 /model 出队，模型是
			// 在看不到它们的情况下给出的回答。预算还开得起下一步时，把插话作为续跑
			// 提示词再走一步（运行时按恢复提示词拉起新会话）；开不起时如实退回。
			// 续跑消耗的仍是本轮剩余预算，不是替用户自动开新一轮。
			if len(state.PendingInterjections) > 0 {
				if limits, limitsErr := s.cloudAgentStepLimits(); limitsErr == nil {
					state.StepLimits = limits
				}
				if !cloudAgentStepBudgetExhausted(&state) {
					state.PiResumePrompt = cloudAgentPiInterjectionResumePrompt(runID, &state)
					resumed = true
					return cloudAgentSave(current, &state)
				}
				cloudAgentDropInterjections(runID, "本轮已达到模型调用上限", &state)
			}

			// 模型只回正文就停下、清单仍有未完成项（例如回复“准备提交生成…”却没发出调用）：
			// 与旧执行循环相同，用 pending_plan 催办一次，由模型执行、更新清单或说明阻塞。
			if pending := cloudAgentPendingPlanItems(state.Plan); len(pending) > 0 && !state.ActionNudged && !cloudAgentStepBudgetExhausted(&state) {
				state.ActionNudged = true
				state.PiResumePrompt = cloudAgentPiPlanNudgePrompt(&state, pending[0])
				resumed = true
				return cloudAgentSave(current, &state)
			}

			if state.Request.ActionContract.RequiredTool != "" && !cloudAgentActionContractSatisfied(&state) && !state.RequiredActionNudged && !cloudAgentStepBudgetExhausted(&state) {
				state.RequiredActionNudged = true
				state.PiResumePrompt = cloudAgentPiRequiredActionNudge(&state)
				resumed = true
				return cloudAgentSave(current, &state)
			}
			if state.Request.ActionContract.RequiredTool != "" && !cloudAgentActionContractSatisfied(&state) {
				current.Status = "failed"
				current.FailureMessage = "用户要求的实际操作尚未完成，Agent 未获得真实成功回执"
				state.event(runID, "run_failed", map[string]any{"text": current.FailureMessage, "reason": "required_action_not_completed"})
				return cloudAgentSave(current, &state)
			}

			current.Status = "completed"
			state.event(runID, "run_completed", map[string]any{
				"text":      "Agent 已完成",
				"timestamp": time.Now().Unix(),
			})

			return cloudAgentSave(current, &state)
		})

		if !errors.Is(err, repository.ErrCreationConflict) {
			if resumed && err == nil {
				s.resumeCloudAgentPi(userID, runID)
				return nil
			}
			return err
		}
	}

	return repository.ErrCreationConflict
}
