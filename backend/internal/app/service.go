package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	agentruntime "yingce/backend/internal/agent/runtime"
	"yingce/backend/internal/auth"
	"yingce/backend/internal/canvas"
	"yingce/backend/internal/inspirations"
	"yingce/backend/internal/kernel"
	"yingce/backend/internal/model"
	"yingce/backend/internal/payment"
	"yingce/backend/internal/platform"
	"yingce/backend/internal/poselibrary"
	"yingce/backend/internal/prompts"
	"yingce/backend/internal/providercatalog"
	"yingce/backend/internal/repository"
	"yingce/backend/internal/skills"
	"yingce/backend/internal/sms"
	"yingce/backend/internal/tools"
	"yingce/backend/internal/workbench"

	"golang.org/x/sync/singleflight"
)

type Service struct {
	repo                     *repository.Repository
	dataDir                  string
	cancelMu                 sync.Mutex
	registrationMu           sync.Mutex
	arkAssetGroupFlight      singleflight.Group
	emailCodeMu              sync.Mutex
	redeemBatchMu            sync.Mutex
	billingAutoRefund        billingAutoRefundScan
	storageMu                keyedMutex
	directUploadCompleteMu   keyedMutex
	paymentRetryMu           keyedMutex
	projectReconcileMu       sync.Mutex
	projectReconcileAt       map[string]time.Time
	skillUsageCacheOnce      sync.Once
	skillUsageReadCache      *platform.BoundedReadCache[string, *CloudAgentSkillUsage]
	pendingStorageMu         sync.Mutex
	detachedCleanupMu        sync.Mutex
	detachedCleanupAfterAt   time.Time
	detachedCleanupAfterID   string
	transcodeMu              sync.Mutex
	transcodeWg              sync.WaitGroup
	transcodeCancels         map[uint64]context.CancelFunc
	transcodeCancelSeq       uint64
	transcodeClosed          bool
	storageTestMu            sync.Mutex
	workerRuntimeMu          sync.Mutex
	agentSchedulerMu         sync.Mutex
	agentSchedulerWake       chan struct{}
	taskDispatcherWake       chan struct{}
	geminiCacheLockMu        sync.Mutex
	agentSchedulerCursor     string
	agentConflictStreak      map[string]int
	activeStorageTests       map[string]bool
	characterTaskMu          keyedMutex
	activeCancels            map[string]context.CancelFunc
	activeCancelTokens       map[string]uint64
	activeCancelSeq          uint64
	pendingStorage           map[string]int64
	storageStatusGroup       singleflight.Group
	storageStatusMu          sync.Mutex
	storageStatusCache       map[string]storageStatusEntry
	storageUsageCache        userStorageUsageCache
	coordinator              *platform.Coordinator
	platform                 *platform.Service
	taskBillingCoordinator   *taskBillingCoordinator
	taskTerminalCoordinator  *taskTerminalCoordinator
	taskRouteExecutor        *taskRouteExecutor
	taskWorkerCoordinator    *taskWorkerCoordinator
	taskLifecycleCoordinator *taskLifecycleCoordinator
	runtimeErr               error
	pluginRuntime            *pluginRuntime
	pluginRuntimeErr         error
	paymentRegistry          atomic.Pointer[payment.Registry]
	workerID                 string
	offloadLocalOwnerOnce    sync.Once
	offloadLocalOwner        string
	routeCatalogMu           sync.RWMutex
	routeCatalogRefreshMu    sync.Mutex
	routeCatalog             *routeCatalogSnapshot
	routeCatalogTTL          time.Duration
	routeCatalogMaxStale     time.Duration
	routeCatalogVersion      int64
	routeHealthMu            sync.Mutex
	routeHealthBlocked       map[string]time.Time
	workers                  *platform.Worker
	resourceThumbnails       resourceThumbnailWorker
	updateManager            UpdateManager
	readCachesOnce           sync.Once
	concurrencyReadCache     *platform.BoundedReadCache[string, platform.RuntimeTaskPolicy]
	textReplayReadCache      *platform.BoundedReadCache[textReplayCacheKey, *TextReplayResult]
	routeVersionReadCache    *platform.BoundedReadCache[string, int64]
	analyticsReadCache       *platform.BoundedReadCache[analyticsCacheKey, *AnalyticsOverview]
	taskCancelHubMu          sync.Mutex
	taskCancelHub            *cloudAgentCancelHub
	taskCancelClosed         bool
	geminiCacheLocks         map[string]*geminiCacheKeyLock
	routeCatalogRetryAt      time.Time
	routeCatalogRefreshError error
	skills                   *skills.Service
	tools                    *tools.Service
	prompts                  *prompts.Service
	auth                     *auth.Service
	sms                      *sms.Service
	canvas                   *canvas.Service
	canvasRealtime           *canvas.RealtimeHub
	workbench                *workbench.Service
	poseLibrary              *poselibrary.Service
	inspirationFeed          *inspirations.Service
	piRunnerMu               sync.Mutex
	piRunnerWg               sync.WaitGroup
	piRunners                map[string]context.CancelFunc
	// piRunnerRestarts 记录审批恢复时旧会话仍在收尾的运行，旧会话退出后再启动一次。
	piRunnerRestarts map[string]struct{}
	piRunnersClosed  bool
	cancelHubMu      sync.Mutex
	cancelHub        *cloudAgentCancelHub
	disablePiRuntime bool
	// legacyCloudAgentRootTask is enabled only by tests that exercise the pre-Pi
	// model-worker path. Runtime availability must not change root task semantics.
	legacyCloudAgentRootTask bool
	// cloudAgentModelRetryBase 是模型步骤重试的指数退避基数；零值为 1 秒，只有测试会调小。
	cloudAgentModelRetryBase time.Duration
	approvedMediaMu          sync.Mutex
	approvedMediaWg          sync.WaitGroup
	approvedMediaWaiters     map[string]context.CancelFunc
	approvedMediaClosed      bool
	approvalFollowUpMu       sync.Mutex
	approvalFollowUpWg       sync.WaitGroup
	approvalFollowUps        map[string]struct{} // 正在执行批准后收尾的审批（runID:approvalID），见 cloud_agent_approval_followup.go
	approvalFollowUpClosed   bool
	providerCatalogOnce      sync.Once
	providerCatalog          *providercatalog.Source
	userGroups               userGroupState
	modelAvailabilityMu      sync.RWMutex
	modelAvailabilityRefresh singleflight.Group
	modelAvailabilityCache   map[publicModelAvailabilityKey]*PublicModelAvailability
	modelAvailabilityAt      time.Time
	systemCatalogMu          sync.RWMutex
	systemCatalogGroup       singleflight.Group
	systemCatalogCache       *systemModelCatalogSnapshot
	adminSysPerfMu           sync.RWMutex
	adminSysPerfGroup        singleflight.Group
	adminSysPerfCache        *AdminSystemPerformance
	adminSysPerfAt           time.Time
	academyConfigMu          sync.RWMutex
	academyConfigGroup       singleflight.Group
	academyConfigCache       *AcademyConfig
	academyConfigCachedAt    time.Time
	homeCarouselMu           sync.RWMutex
	homeCarouselGroup        singleflight.Group
	homeCarouselCache        *HomeCarouselConfig
	homeCarouselCachedAt     time.Time
	learningSquareMu         sync.RWMutex
	learningSquareGroup      singleflight.Group
	learningSquareCache      *LearningSquareConfig
	learningSquareCachedAt   time.Time
	navigationMenuMu         sync.RWMutex
	navigationMenuGroup      singleflight.Group
	navigationMenuCache      []model.NavigationMenuItem
	navigationMenuCachedAt   time.Time
	communityFeedCacheMu     sync.Mutex
	communityFeedCache       *platform.BoundedReadCache[string, *PublicCommunityWorkPage]
	backupLocalOwnerMu       sync.Mutex
	backupLocalOwner         string
	backupLocalOwnerDir      string
	adminStorageStatsMu      sync.Mutex
	adminStorageStatsGroup   singleflight.Group
	adminStorageStatsCache   *AdminStorageStats
	adminStorageStatsAt      time.Time
	adminModelHealthMu       sync.RWMutex
	adminModelHealthRefresh  singleflight.Group
	adminModelHealthCache    *AdminChannelModelHealthReport
	// dramaTaskHook 只在测试中替换短剧调度的任务提交，生产路径始终走 CreateTask 准入。
	dramaTailFrameHook func(userID, resourceID string, contentDurationMs int64) (string, error)
	dramaTaskHook      func(userID string, req CreateTaskRequest, timeline *renderProject) (*model.Task, error)
	// dramaTails 跟踪调度循环之外的尾帧抽取；dramaBackgroundRunner 为空时用后台 worker，测试替换为同步执行。
	dramaTails            dramaTailWorker
	dramaBackgroundRunner func(fn func()) bool
	dramaWakeOnce         sync.Once
	dramaWakeCh           chan struct{}
	mediaStagingRefMu     sync.Mutex
	mediaStagingRefNames  map[string]bool
	mediaStagingRefAt     time.Time
}

const taskWorkerConcurrency = 3
const taskLogPayloadLimit = 4000

type CreateTaskRequest struct {
	creationPrepare *creationTaskPreparation
	admission       *taskAdmission
	workbenchKind   string
	ownerKey        string
	// callerHoldsStorageMu 只给已经持有 Service.storageMu 的内部调用设置。
	// 文件容量检查不能再锁一次，否则审批改参数会自锁。
	callerHoldsStorageMu  bool
	ProjectID             string         `json:"projectId"`
	Type                  string         `json:"type"`
	Operation             string         `json:"operation"`
	Prompt                string         `json:"prompt"`
	Provider              string         `json:"provider"`
	Model                 string         `json:"model"`
	LogicalModelID        string         `json:"logicalModelId"`
	MaxChargeMicrocredits *int64         `json:"maxChargeMicrocredits,omitempty"`
	IdempotencyKey        string         `json:"idempotencyKey,omitempty"`
	Input                 map[string]any `json:"input"`
	TraceID               string         `json:"-"`
	RequestID             string         `json:"-"`
}

type TaskListOptions struct {
	Limit         int
	ProjectID     string
	ActiveOnly    bool
	WorkbenchKind string
	Cursor        string
}

type TaskSummaryPage struct {
	Tasks      []TaskSummary `json:"tasks"`
	NextCursor string        `json:"nextCursor,omitempty"`
}

type taskPageCursor struct {
	CreatedAt time.Time `json:"createdAt"`
	ID        string    `json:"id"`
}

func decodeTaskPageCursor(raw string) (*taskPageCursor, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	if len(trimmed) > 512 {
		return nil, BadAuthRequest("任务分页游标无效")
	}
	data, err := base64.RawURLEncoding.DecodeString(trimmed)
	if err != nil {
		return nil, BadAuthRequest("任务分页游标无效")
	}
	var cursor taskPageCursor
	if json.Unmarshal(data, &cursor) != nil || cursor.CreatedAt.IsZero() || strings.TrimSpace(cursor.ID) == "" {
		return nil, BadAuthRequest("任务分页游标无效")
	}
	return &cursor, nil
}

func encodeTaskPageCursor(task model.Task) string {
	data, _ := json.Marshal(taskPageCursor{CreatedAt: task.CreatedAt, ID: task.ID})
	return base64.RawURLEncoding.EncodeToString(data)
}

func (s *Service) DataDir() string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(s.dataDir)
}

func (s *Service) LockChunkMerge(ctx context.Context, uploadID string, cancel context.CancelFunc) (func(), error) {
	if s.coordinator == nil || !s.coordinator.HasRedis() {
		return s.AcquireChunkUploadCompleteLock(ctx, uploadID)
	}
	const ttl = 2 * time.Minute
	lease, err := s.coordinator.AcquireLeaseWithWait(ctx, "chunk-upload-complete:"+uploadID, 1, ttl)
	if err != nil {
		return nil, err
	}
	stop := startSlotHeartbeat(ctx, uploadID, lease, ttl, ttl/3, cancel, nil)
	return func() { stop(); lease.Release() }, nil
}

func (s *Service) AcquireChunkUploadCompleteLock(ctx context.Context, uploadID string) (func(), error) {
	if s == nil {
		return func() {}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if s.coordinator != nil && s.coordinator.HasRedis() {
		return s.coordinator.AcquireWithWait(ctx, "chunk-upload-complete:"+uploadID, 1, 2*time.Minute)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.directUploadCompleteMu.Lock("chunk-upload:" + uploadID), nil
}

func New(repo *repository.Repository, dataDir string) *Service {
	return newService(repo, dataDir)
}

func newService(repo *repository.Repository, dataDir string) *Service {
	coordinator, err := platform.NewCoordinator(repo.Dialect())
	canvasRealtime := canvas.NewRealtimeHub(coordinator.Redis())
	repo = repo.WithCanvasChangeNotifier(canvasRealtime.Changed)
	pluginRuntime, pluginRuntimeErr := newPluginRuntime(dataDir)
	paymentRegistry, _ := payment.NewRegistry()
	if pluginRuntime != nil {
		if dynamic := pluginRuntime.paymentRegistrySnapshot(); dynamic != nil {
			paymentRegistry = dynamic
		}
	}
	service := &Service{repo: repo, dataDir: dataDir, activeStorageTests: make(map[string]bool), activeCancels: make(map[string]context.CancelFunc), agentConflictStreak: make(map[string]int), agentSchedulerWake: make(chan struct{}, 1), taskDispatcherWake: make(chan struct{}, 1), piRunners: make(map[string]context.CancelFunc), coordinator: coordinator, runtimeErr: err, pluginRuntime: pluginRuntime, pluginRuntimeErr: pluginRuntimeErr, workerID: newID(), routeCatalogTTL: 30 * time.Second, routeCatalogMaxStale: 5 * time.Minute, routeHealthBlocked: make(map[string]time.Time), geminiCacheLocks: make(map[string]*geminiCacheKeyLock)}
	service.paymentRegistry.Store(paymentRegistry)
	service.taskBillingCoordinator = newTaskBillingCoordinator(service.repo)
	service.taskTerminalCoordinator = newTaskTerminalCoordinator(service)
	service.taskRouteExecutor = newTaskRouteExecutor(service)
	service.taskWorkerCoordinator = newTaskWorkerCoordinator(service)
	service.taskLifecycleCoordinator = newTaskLifecycleCoordinator(service)
	service.skills = skills.New(service.repo, service.dataDir, service.runWorkerLoop)
	service.tools = tools.New(service.repo)
	service.prompts = prompts.New(service.repo, promptAdminGate{svc: service})
	service.auth = auth.New(service.repo, authHost{svc: service}, nil)
	service.sms = service.newSMSDomain()
	service.auth.SetSMSDelivery(service.sms)
	service.canvas = canvas.New(service.repo, canvasHost{svc: service})
	service.canvasRealtime = canvasRealtime
	service.workbench = workbench.New(service.repo, workbenchAdminGate{svc: service}, workbenchAdminGate{svc: service})
	service.poseLibrary = poselibrary.New(service.repo, service.dataDir, poseLibraryAdminGate{svc: service})
	service.inspirationFeed = inspirations.New(service.repo, inspirationFeedAdminGate{svc: service}, service.inspirationFeedLock, service.runWorkerLoop)
	service.platform = platform.New(service.repo, coordinator, platformHost{svc: service})
	return service
}

func (s *Service) taskBilling() *taskBillingCoordinator {
	if s.taskBillingCoordinator != nil {
		return s.taskBillingCoordinator
	}
	// 部分单元测试直接构造 Service 字面量；延迟创建保持这些测试和内部工具兼容。
	return newTaskBillingCoordinator(s.repo)
}

func (s *Service) StartWorker() {
	runtime := s.backgroundWorkers()
	ctx, started := runtime.Start()
	if !started {
		return
	}
	s.taskWorker().start(ctx)
	s.startResourceDeletionWorker(ctx)
	s.runWorkerTask(func() { s.cleanupExpiredMediaStagingFiles() })
	s.startResourceOffloadWorker()
	s.startResourceThumbnailWorker()
	s.startSkillSyncWorker(ctx)
	s.startEcommerceSkillSyncWorker(ctx)
	s.startPaymentWorker(ctx)
	s.startBillingAutoRefundWorker()
	s.startArkPortraitWorker()
	s.startDramaScheduler()
	s.startInspirationFeedWorker()
	s.startConsumptionReportWorker()
	s.startFeishuFeedbackWorker()
	s.startDatabaseBackupWorker()
	s.startAgentMemoryCompactScheduler()
	s.startAuthSessionCleanupWorker()
	s.runWorkerTask(s.syncAgentSessionLimit)
	s.runWorkerLoop(func(ctx context.Context) {
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for {
			s.recoverCloudAgentPiRunners()
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
}

func (s *Service) syncAgentSessionLimit() {
	policy, err := s.RuntimePolicy()
	if err != nil {
		slog.Warn("agent session limit load failed", "error", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.applyAgentSessionLimit(ctx, policy.Task.AgentMaxSessions); err != nil {
		slog.Warn("agent session limit apply failed", "error", err)
	}
}

func (s *Service) startAuthSessionCleanupWorker() {
	s.runWorkerLoop(func(ctx context.Context) {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			s.cleanupExpiredAuthSessions(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
}

func (s *Service) cleanupExpiredAuthSessions(ctx context.Context) {
	if s.repo == nil {
		return
	}
	if s.coordinator != nil {
		lease, acquired, err := s.coordinator.AcquireLease(ctx, "maintenance:auth-session-cleanup", 1, 2*time.Minute)
		if err != nil || !acquired {
			return
		}
		defer lease.Release()
	}
	if err := s.repo.DeleteExpiredAuthSessions(); err != nil && ctx.Err() == nil {
		slog.Warn("expired auth session cleanup failed", "error", err)
	}
}

func (s *Service) BeginDrain() { s.backgroundWorkers().BeginDrain() }

func (s *Service) DrainSignal() <-chan struct{} { return s.backgroundWorkers().DrainSignal() }

func (s *Service) StopWorker(ctx context.Context) error {
	err := s.backgroundWorkers().Stop(ctx)
	agentruntime.StopRunDirectorySweepers()
	return err
}

func (s *Service) IsDraining() bool { return s.backgroundWorkers().IsDraining() }

func (s *Service) ActiveWorkerTasks() int64 { return s.backgroundWorkers().ActiveTaskCount() }

func (s *Service) backgroundWorkers() *platform.Worker {
	s.workerRuntimeMu.Lock()
	defer s.workerRuntimeMu.Unlock()
	if s.workers == nil {
		s.workers = &platform.Worker{}
	}
	return s.workers
}

func (s *Service) runWorkerLoop(fn func(context.Context)) bool {
	return s.backgroundWorkers().GoLoop(fn)
}

func (s *Service) runWorkerTask(fn func()) bool {
	return s.backgroundWorkers().GoTask(fn)
}

func (s *Service) runWorkerTaskContext(fn func(context.Context)) bool {
	return s.backgroundWorkers().GoTaskContext(fn)
}

func channelModelNames(channel model.ModelChannel) []string {
	models := []string{}
	_ = json.Unmarshal([]byte(channel.ModelsJSON), &models)
	return uniqueNonEmpty(models)
}

func (s *Service) Tasks(userID string, limit int) ([]TaskSummary, error) {
	return s.TasksWithOptions(userID, TaskListOptions{Limit: limit})
}

func (s *Service) TasksWithOptions(userID string, options TaskListOptions) ([]TaskSummary, error) {
	tasks, err := s.repo.TasksWithWorkbenchKind(userID, options.Limit, options.ProjectID, options.ActiveOnly, options.WorkbenchKind)
	if err != nil {
		return nil, err
	}
	return s.hydrateTaskSummaries(userID, tasks)
}

func (s *Service) TasksPageWithOptions(userID string, options TaskListOptions) (*TaskSummaryPage, error) {
	cursor, err := decodeTaskPageCursor(options.Cursor)
	if err != nil {
		return nil, err
	}
	var beforeCreatedAt *time.Time
	beforeID := ""
	if cursor != nil {
		t := cursor.CreatedAt
		beforeCreatedAt = &t
		beforeID = cursor.ID
	}
	tasks, hasMore, err := s.repo.TasksPage(userID, options.Limit, options.ProjectID, options.ActiveOnly, options.WorkbenchKind, beforeCreatedAt, beforeID)
	if err != nil {
		return nil, err
	}
	summaries, err := s.hydrateTaskSummaries(userID, tasks)
	if err != nil {
		return nil, err
	}
	if summaries == nil {
		summaries = []TaskSummary{}
	}
	nextCursor := ""
	if hasMore && len(tasks) > 0 {
		nextCursor = encodeTaskPageCursor(tasks[len(tasks)-1])
	}
	return &TaskSummaryPage{Tasks: summaries, NextCursor: nextCursor}, nil
}

func (s *Service) hydrateTaskSummaries(userID string, tasks []model.Task) ([]TaskSummary, error) {
	orderIDs := make([]string, 0, len(tasks))
	for _, task := range tasks {
		if task.BillingOrderID != "" {
			orderIDs = append(orderIDs, task.BillingOrderID)
		}
	}
	ordersByID, err := s.repo.BillingOrdersByIDs(orderIDs)
	if err != nil {
		return nil, err
	}
	teamID, isTeam := model.TeamIDFromContentKey(userID)
	orders := make(map[string]model.BillingOrder, len(tasks))
	for _, task := range tasks {
		if task.BillingOrderID == "" {
			continue
		}
		order, exists := ordersByID[task.BillingOrderID]
		if !exists {
			continue
		}
		if order.UserID == userID || (isTeam && order.TeamID == teamID) {
			orders[task.ID] = order
		}
	}
	// Active task lists are the primary source for the canvas cancel affordance.
	// The worker may have already logged an upstream request while the task row
	// is waiting for its next lease update, so hydrate the list read model from
	// the API log in one query instead of briefly exposing a stale cancel button.
	taskIDs := make([]string, 0, len(tasks))
	for index := range tasks {
		if strings.TrimSpace(tasks[index].ProviderRequestID) != "" {
			continue
		}
		if order, ok := orders[tasks[index].ID]; ok && strings.TrimSpace(order.ProviderRequestID) != "" {
			tasks[index].ProviderRequestID = strings.TrimSpace(order.ProviderRequestID)
			continue
		}
		if tasks[index].Status == model.TaskStatusSucceeded || tasks[index].Status == model.TaskStatusFailed || tasks[index].Status == model.TaskStatusCancelled {
			continue
		}
		taskIDs = append(taskIDs, tasks[index].ID)
	}
	if len(taskIDs) > 0 {
		providerRequestIDs, err := s.repo.LatestProviderRequestIDsForTasks(taskIDs)
		if err != nil {
			return nil, err
		}
		for index := range tasks {
			if strings.TrimSpace(tasks[index].ProviderRequestID) != "" {
				continue
			}
			tasks[index].ProviderRequestID = providerRequestIDs[tasks[index].ID]
		}
	}
	return taskSummariesForOutputWithBilling(tasks, orders), nil
}

func (s *Service) Task(userID string, id string) (*model.Task, error) {
	task, err := s.repo.TaskForUser(userID, id)
	if err != nil {
		return nil, err
	}
	s.hydrateTaskProviderRequestID(task)
	return taskForOutput(*task), nil
}

func (s *Service) hydrateTaskProviderRequestID(task *model.Task) {
	if task == nil || task.ProviderRequestID != "" {
		return
	}
	if task.BillingOrderID != "" {
		if order, err := s.repo.BillingOrder(task.BillingOrderID); err == nil {
			task.ProviderRequestID = strings.TrimSpace(order.ProviderRequestID)
		}
	}
	if task.ProviderRequestID == "" {
		if providerRequestID, err := s.repo.LatestProviderRequestIDForTask(task.ID); err == nil {
			task.ProviderRequestID = providerRequestID
		}
	}
}

// 上游请求日志会在任务执行期间更新 provider 状态，终态保存前必须重新合并，避免旧任务对象覆盖可恢复 ID。
func (s *Service) refreshTaskProviderState(task *model.Task) error {
	if task == nil || task.ID == "" {
		return errors.New("任务状态无效")
	}
	latest, err := s.repo.Task(task.ID)
	if err != nil {
		return fmt.Errorf("刷新任务上游状态失败：%w", err)
	}
	if latest.ProviderRequestID != "" {
		task.ProviderRequestID = latest.ProviderRequestID
	}
	task.PollStage = latest.PollStage
	task.NextPollAt = latest.NextPollAt
	task.ProviderCancelStatus = latest.ProviderCancelStatus
	task.ProviderCancelError = latest.ProviderCancelError
	task.ProviderCancelAttempts = latest.ProviderCancelAttempts
	task.ProviderCancelRequestedAt = latest.ProviderCancelRequestedAt
	task.ProviderCancelledAt = latest.ProviderCancelledAt
	task.ProviderCancelNextCheckAt = latest.ProviderCancelNextCheckAt
	return nil
}

func (s *Service) RetryTask(userID string, id string) (*model.Task, error) {
	return s.taskLifecycle().retryTask(userID, id)
}

func (s *Service) CancelTask(ctx context.Context, userID string, id string) (*model.Task, error) {
	return s.taskLifecycle().cancelTask(ctx, userID, id)
}

func (s *Service) TaskLogs(userID string, id string) ([]model.TaskLog, error) {
	return s.repo.TaskLogs(userID, id)
}

func (s *Service) ProcessNextTask() error {
	return s.taskWorker().processNextTask()
}

func shotIDs(prefix string, count int) []string {
	ids := make([]string, 0, count)
	for index := 0; index < count; index++ {
		ids = append(ids, fmt.Sprintf("%s-shot-%d", prefix, index+1))
	}
	return ids
}

func stringSlice(value any) []string {
	items, ok := value.([]interface{})
	if !ok {
		text := stringValue(value)
		if text == "" {
			return nil
		}
		return []string{text}
	}
	result := make([]string, 0, len(items))
	for _, item := range items {
		if text := strings.TrimSpace(fmt.Sprint(item)); text != "" {
			result = append(result, text)
		}
	}
	return result
}

func stringValue(value any) string {
	text := strings.TrimSpace(fmt.Sprint(value))
	if text == "<nil>" {
		return ""
	}
	return text
}

func (s *Service) log(userID string, taskID string, level string, message string, payload string) error {
	traceID := ""
	requestID := ""
	if taskID != "" {
		if tid, rid, err := s.repo.TaskTraceIdentity(taskID); err == nil {
			traceID = tid
			requestID = rid
		}
	}
	return s.repo.Create(&model.TaskLog{ID: newID(), UserID: userID, TaskID: taskID, TraceID: traceID, RequestID: requestID, Level: level, Message: message, Payload: truncateTaskLogPayload(payload)})
}

func truncateTaskLogPayload(payload string) string {
	if len(payload) <= taskLogPayloadLimit {
		return payload
	}
	end := taskLogPayloadLimit
	for end > 0 && !utf8.ValidString(payload[:end]) {
		end--
	}
	return payload[:end] + fmt.Sprintf("\n...（日志内容已截断，原始长度 %d 字符）", len(payload))
}

func (s *Service) registerActiveTask(id string, cancel context.CancelFunc) func() {
	s.cancelMu.Lock()
	if s.activeCancels == nil {
		s.activeCancels = make(map[string]context.CancelFunc)
	}
	if s.activeCancelTokens == nil {
		s.activeCancelTokens = make(map[string]uint64)
	}
	s.activeCancelSeq++
	token := s.activeCancelSeq
	s.activeCancels[id] = cancel
	s.activeCancelTokens[id] = token
	s.cancelMu.Unlock()
	var unregisterHub func()
	if hub := s.ensureTaskCancelHub(); hub != nil {
		unregisterHub = hub.register(id, cancel)
	}
	return func() {
		if unregisterHub != nil {
			unregisterHub()
		}
		s.cancelMu.Lock()
		defer s.cancelMu.Unlock()
		if s.activeCancelTokens[id] == token {
			delete(s.activeCancels, id)
			delete(s.activeCancelTokens, id)
		}
	}
}

func (s *Service) unregisterActiveTask(id string) {
	s.cancelMu.Lock()
	defer s.cancelMu.Unlock()
	delete(s.activeCancels, id)
	delete(s.activeCancelTokens, id)
}

func (s *Service) cancelActiveTask(id string) {
	s.cancelMu.Lock()
	cancel := s.activeCancels[id]
	s.cancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.publishTaskCancel(id)
}

func (s *Service) CancelAllActiveTasks() {
	if s == nil {
		return
	}
	s.cancelMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(s.activeCancels))
	for _, cancel := range s.activeCancels {
		if cancel != nil {
			cancels = append(cancels, cancel)
		}
	}
	s.cancelMu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func nodeOp(id string, nodeType string, title string, x int, y int, workflowKind string, content string) map[string]any {
	return nodeOpWithMetadata(id, nodeType, title, x, y, map[string]any{"content": content, "workflowKind": workflowKind, "status": "idle"})
}

func nodeOpWithMetadata(id string, nodeType string, title string, x int, y int, metadata map[string]any) map[string]any {
	return map[string]any{
		"type":     "add_node",
		"id":       id,
		"nodeType": nodeType,
		"title":    title,
		"position": map[string]int{"x": x, "y": y},
		"metadata": metadata,
	}
}

func connectOp(from string, to string) map[string]any {
	return map[string]any{"type": "connect_nodes", "fromNodeId": from, "toNodeId": to}
}

func ptr[T any](value T) *T {
	return kernel.Ptr(value)
}

func shortTitle(value string, max int) string {
	title := strings.TrimSpace(value)
	if title == "" {
		title = "影视分镜"
	}
	if len([]rune(title)) > max {
		return string([]rune(title)[:max]) + "..."
	}
	return title
}

func defaultString(value string, fallback string) string {
	return kernel.DefaultString(value, fallback)
}

func newID() string {
	return kernel.NewID()
}
