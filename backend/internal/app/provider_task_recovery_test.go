package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/platform"
	"yingce/backend/internal/protocol"
	"yingce/backend/internal/repository"
)

func TestVideoResultParserRequiresSameCompletedTask(t *testing.T) {
	adapter := loadOfficialProtocolAdapterForTest(t, "seedance-videos-compatible.yingce-plugin")
	poll := protocol.PollContext{TaskID: "original"}
	for _, test := range []struct {
		name, response, reparsedID string
		reparsedStatus             protocol.Status
		wantReparse, wantError     bool
	}{
		{name: "existing video", response: `{"id":"original","status":"completed","video_url":"https://media.example/original.mp4"}`},
		{name: "still processing", response: `{"id":"original","status":"processing"}`},
		{name: "upstream failed", response: `{"id":"original","status":"failed"}`},
		{name: "original ID mismatch", response: `{"id":"other","status":"completed"}`, wantError: true},
		{name: "new ID mismatch", response: `{"id":"original","status":"completed"}`, reparsedID: "other", reparsedStatus: protocol.StatusSucceeded, wantReparse: true, wantError: true},
		{name: "new parser reports failure", response: `{"id":"original","status":"completed"}`, reparsedID: "original", reparsedStatus: protocol.StatusFailed, wantReparse: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			called := false
			state, err := parseProtocolPoll(t.Context(), poll, []byte(test.response), adapter, func(context.Context, protocol.PollContext, []byte) (protocol.PollResult, error) {
				called = true
				return protocol.PollResult{TaskID: test.reparsedID, Status: test.reparsedStatus, Result: &protocol.Result{Videos: []protocol.MediaReference{{URL: "https://media.example/reparsed.mp4"}}}}, nil
			})
			if called != test.wantReparse || (err != nil) != test.wantError || (called && protocolResultHasOutput("video", state.Result)) {
				t.Fatalf("reparsed=%t, state=%+v, err=%v", called, state, err)
			}
		})
	}
}

func TestVideoRecoveryReadsUpdatedResultFromOriginalPoll(t *testing.T) {
	allowLoopbackProviderTest(t)
	t.Setenv("REDIS_URL", "")
	t.Setenv("CANVAS_OFFICIAL_PLUGIN_DIR", t.TempDir())
	svc, db := newMediaRecoveryTestService(t)
	var err error
	svc.coordinator, err = platform.NewCoordinator("sqlite")
	if err != nil {
		t.Fatal(err)
	}
	svc.pluginRuntime, err = newPluginRuntime(svc.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	var polls, downloads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		switch {
		case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/v1/original/"):
			polls.Add(1)
			writer.Header().Set("Content-Type", "application/json")
			id := strings.TrimPrefix(req.URL.Path, "/v1/original/")
			fmt.Fprintf(writer, `{"id":%q,"status":"completed","metadata":{"url":"http://%s/clip.mp4"}}`, id, req.Host)
		case req.Method == http.MethodGet && req.URL.Path == "/clip.mp4":
			downloads.Add(1)
			writer.Header().Set("Content-Type", "video/mp4")
			_, _ = writer.Write([]byte("\x00\x00\x00\x14ftypisom\x00\x00\x00\x00isom"))
		default:
			t.Errorf("unexpected request: %s %s", req.Method, req.URL.Path)
			http.NotFound(writer, req)
		}
	}))
	defer server.Close()
	admin := &model.User{ID: "admin", Role: model.UserRoleAdmin}
	userID := testGroupUserID(svc)
	channel := model.ModelChannel{ID: "test-channel", Scope: model.ChannelScopeSystem, Enabled: true, BaseURL: server.URL}
	if err := db.Create(&channel).Error; err != nil {
		t.Fatal(err)
	}
	const provider = "recovery-video"
	install := func(version, path, videoField string) PluginView {
		t.Helper()
		manifest := fmt.Sprintf(`{"apiVersion":"yingce.plugin/v2","id":"recovery-plugin","version":%q,"name":"Video","author":"Test","documentation":"# Video","contributes":{"providers":[{"id":"recovery-video","label":"Video","capabilities":["video"],"scopes":["admin.system-channel","canvas"],"create":{"method":"POST","path":"/create"},"poll":{"method":"GET","path":%q},"response":{"taskIdPaths":["id"],"statusPaths":["status"],"videos":{"$ref":%q}}}]}}`, version, path, videoField)
		installed, err := svc.InstallPlugin(testPluginPackage(t, []byte(manifest)), "video.yingce-plugin")
		if err != nil {
			t.Fatal(err)
		}
		return installed
	}
	old := install("2.0.1", "/original/{{taskId}}", "response.video_url")
	modelRequest := ChannelModelRequest{ModelKey: "video", Protocol: provider, ProtocolRelease: old.SHA256, Capability: "video", CapabilityConfig: DefaultModelCapabilityConfigForModel(provider, "video"), PriceTiers: []ChannelModelPriceTierRequest{{BillingMode: "fixed_request", PriceConfigured: true}}}
	sku, err := svc.SaveAdminChannelModel(admin, channel.ID, "", modelRequest)
	if err != nil {
		t.Fatal(err)
	}
	var logIDs, taskIDs []string
	for _, providerID := range []string{"user-job", "admin-job"} {
		task, err := svc.CreateTask(userID, CreateTaskRequest{Type: "canvas_video", Prompt: providerID, Input: map[string]any{"mode": "video", "config": map[string]any{"channelId": channel.ID, "model": sku.ModelKey}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Model(task).Updates(map[string]any{"status": model.TaskStatusFailed, "provider_request_id": providerID, "error": "声明式协议已完成但没有返回结果"}).Error; err != nil {
			t.Fatal(err)
		}
		log := model.ApiCallLog{ID: newID(), TaskID: task.ID, ChannelID: channel.ID, UserID: userID, Capability: "video", RequestKind: "create", Method: "POST", ProviderRequestID: providerID}
		if err := db.Create(&log).Error; err != nil {
			t.Fatal(err)
		}
		logIDs, taskIDs = append(logIDs, log.ID), append(taskIDs, task.ID)
	}
	updated := install("2.0.2", "/changed/{{taskId}}", "response.metadata.url")
	modelRequest.ProtocolRelease, modelRequest.ExpectedUpdatedAt, modelRequest.ExpectedPriceVersion = updated.SHA256, sku.UpdatedAt, sku.PriceVersion
	if _, err := svc.SaveAdminChannelModel(admin, channel.ID, sku.ID, modelRequest); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.QueryFailedVideoTask(t.Context(), "different-owner", taskIDs[0]); err == nil {
		t.Fatal("another owner recovered the task")
	}
	for range 2 {
		result, err := svc.QueryFailedVideoTask(t.Context(), userID, taskIDs[0])
		if err != nil || !result.Recovered || !result.BillingSettled {
			t.Fatalf("user recovery: %+v, %v", result, err)
		}
	}
	duplicate := model.ApiCallLog{ID: newID(), TaskID: taskIDs[1], ChannelID: channel.ID, UserID: userID, Capability: "video", RequestKind: "create", Method: "INTERNAL", ProviderRequestID: "admin-job"}
	if err := db.Create(&duplicate).Error; err != nil {
		t.Fatal(err)
	}
	logIDs = append(logIDs, duplicate.ID)
	batch, err := svc.AdminBatchQueryFailedVideoTasks(t.Context(), admin, logIDs)
	if err != nil || batch.Success != len(taskIDs) || batch.Skipped != 1 {
		t.Fatalf("batch recovery: %+v, %v", batch, err)
	}
	for _, id := range taskIDs {
		stored, err := svc.repo.Task(id)
		if err != nil {
			t.Fatal(err)
		}
		var output struct{ Video struct{ ResourceID string } }
		if err := json.Unmarshal([]byte(stored.ResultJSON), &output); err != nil || output.Video.ResourceID == "" || stored.Status != model.TaskStatusSucceeded || !strings.Contains(stored.ProtocolBindingJSON, old.SHA256) {
			t.Fatalf("expected a stored video on the original task %s: %v", id, err)
		}
	}
	if polls.Load() != 2 || downloads.Load() != 2 {
		t.Fatalf("%d polls, %d downloads for two distinct jobs", polls.Load(), downloads.Load())
	}
}

func TestProviderTaskRecoveryContextSurvivesClientCancellation(t *testing.T) {
	type contextKey string
	parent, cancelParent := context.WithCancel(context.WithValue(context.Background(), contextKey("trace"), "trace-1"))
	cancelParent()

	recovery, cancelRecovery := providerTaskRecoveryContext(parent)
	defer cancelRecovery()
	if recovery.Err() != nil {
		t.Fatalf("recovery context inherited cancellation: %v", recovery.Err())
	}
	if recovery.Value(contextKey("trace")) != "trace-1" {
		t.Fatal("recovery context did not preserve request values")
	}
	if _, ok := recovery.Deadline(); !ok {
		t.Fatal("recovery context has no bounded deadline")
	}
}

func TestSettleRecoveredBillingIsIdempotent(t *testing.T) {
	tests := []struct {
		name        string
		status      model.BillingStatus
		wantSettle  int
		wantRestore int
	}{
		{name: "settled", status: model.BillingStatusSettled},
		{name: "running", status: model.BillingStatusRunning, wantSettle: 1},
		{name: "refunded", status: model.BillingStatusRefunded, wantRestore: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &taskBillingRepositoryStub{order: &model.BillingOrder{Status: tt.status}}
			svc := &Service{taskBillingCoordinator: newTaskBillingCoordinator(repo)}
			if err := svc.settleRecoveredBilling(&model.Task{BillingOrderID: "order-1"}, "provider-1"); err != nil {
				t.Fatalf("settleRecoveredBilling() error = %v", err)
			}
			if got := len(repo.settleCalls); got != tt.wantSettle {
				t.Fatalf("settle calls = %d, want %d", got, tt.wantSettle)
			}
			if got := len(repo.restoreCalls); got != tt.wantRestore {
				t.Fatalf("restore calls = %d, want %d", got, tt.wantRestore)
			}
		})
	}
}

func TestDownloadRemoteResourceEnforcesVideoImportBounds(t *testing.T) {
	allowLoopbackProviderTest(t)
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("ALL_PROXY", "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/large" {
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write([]byte("12345"))
			return
		}
		w.Header().Set("Content-Type", "video/mp4; charset=binary")
		_, _ = w.Write([]byte("video"))
	}))
	defer server.Close()

	payload, err := downloadRemoteResource(server.URL+"/video.mp4", 16)
	if err != nil {
		t.Fatalf("downloadRemoteResource() error = %v", err)
	}
	if payload.mimeType != "video/mp4" || string(payload.data) != "video" {
		t.Fatalf("payload = %#v, want video/mp4 body", payload)
	}
	if _, err := downloadRemoteResource(server.URL+"/large", 5); err == nil || !strings.Contains(err.Error(), "远程资源必须小于") {
		t.Fatalf("oversized download error = %v", err)
	}
	if _, err := downloadRemoteResource("file:///tmp/video.mp4", 16); err == nil {
		t.Fatal("downloadRemoteResource() accepted a non-http URL")
	}
}

func TestAdminVideoRecoveryRequiresAdmin(t *testing.T) {
	service := &Service{}
	methods := map[string]func(*model.User) error{
		"query": func(actor *model.User) error {
			_, err := service.AdminQueryFailedVideoTask(context.Background(), actor, "log-1", "provider-1")
			return err
		},
		"url": func(actor *model.User) error {
			_, err := service.AdminRecoverVideoByURL(context.Background(), actor, "log-1", "https://example.com/video.mp4", "provider-1")
			return err
		},
		"batch": func(actor *model.User) error {
			_, err := service.AdminBatchQueryFailedVideoTasks(context.Background(), actor, []string{"log-1"})
			return err
		},
	}
	actors := map[string]*model.User{
		"anonymous":     nil,
		"ordinary user": {Role: model.UserRoleUser},
	}
	for actorName, actor := range actors {
		for methodName, invoke := range methods {
			t.Run(actorName+"/"+methodName, func(t *testing.T) {
				if err := invoke(actor); err == nil {
					t.Fatalf("recovery method %q accepted %s actor", methodName, actorName)
				}
			})
		}
	}
}

func TestRetryableProtocolMediaDownload(t *testing.T) {
	for _, err := range []error{
		errors.New("net/http: TLS handshake timeout"),
		errors.New("read: connection reset by peer"),
		errors.New("unexpected EOF"),
	} {
		if !retryableProtocolMediaDownload(err) {
			t.Fatalf("retryableProtocolMediaDownload(%v) = false", err)
		}
	}
	for _, err := range []error{context.Canceled, context.DeadlineExceeded, errors.New("HTTP 404")} {
		if retryableProtocolMediaDownload(err) {
			t.Fatalf("retryableProtocolMediaDownload(%v) = true", err)
		}
	}
}

func TestMarkBillingUncertainHandlesRefundedAndRejectsSettled(t *testing.T) {
	svc, db := newMediaRecoveryTestService(t)
	now := time.Now()
	if err := db.Create(&model.User{ID: "u-billing", Username: "u-billing"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.CreditAccount{UserID: "u-billing", AvailableMicrocredits: 500_000, ReservedMicrocredits: 0}).Error; err != nil {
		t.Fatal(err)
	}
	refunded := model.BillingOrder{
		ID: "ord-ref", UserID: "u-billing", IdempotencyKey: "k-ref",
		Status: model.BillingStatusRefunded, AmountMicrocredits: 100_000,
		ReservedAmountMicrocredits: 100_000, RefundedAmountMicrocredits: 100_000, RefundedAt: &now,
	}
	settled := model.BillingOrder{
		ID: "ord-set", UserID: "u-billing", IdempotencyKey: "k-set",
		Status: model.BillingStatusSettled, AmountMicrocredits: 100_000,
	}
	if err := db.Create([]model.BillingOrder{refunded, settled}).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.MarkBillingUncertain("ord-ref", "恢复补扣失败"); err != nil {
		t.Fatalf("MarkBillingUncertain(refunded) = %v, want nil", err)
	}
	got, err := svc.repo.BillingOrder("ord-ref")
	if err != nil || got.Status != model.BillingStatusUncertain || got.RefundedAt == nil {
		t.Fatalf("order after MarkBillingUncertain = %+v, err=%v", got, err)
	}
	if err := svc.repo.MarkBillingUncertain("ord-set", "should conflict"); !errors.Is(err, repository.ErrBillingStateConflict) {
		t.Fatalf("MarkBillingUncertain(settled) = %v, want ErrBillingStateConflict", err)
	}
	// Confirming refund on an already-refunded uncertain order must not double-refund credits.
	if err := svc.repo.RefundBillingOrder("ord-ref", "管理员确认免除"); err != nil {
		t.Fatalf("RefundBillingOrder(already-refunded uncertain) = %v", err)
	}
	acc, err := svc.repo.CreditAccount("u-billing")
	if err != nil || acc.AvailableMicrocredits != 500_000 || acc.ReservedMicrocredits != 0 {
		t.Fatalf("account changed on waive-refund: %+v, err=%v", acc, err)
	}
}

func TestAdminRecoverVideoByURLLogsLeaseReleaseFailure(t *testing.T) {
	allowLoopbackProviderTest(t)
	svc, db := newMediaRecoveryTestService(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("not a video"))
	}))
	defer server.Close()

	admin := &model.User{ID: "admin", Role: model.UserRoleAdmin, Status: model.UserStatusActive}
	task := model.Task{ID: "failed-video", UserID: "video-owner", Type: "canvas_video", Status: model.TaskStatusFailed}
	apiLog := model.ApiCallLog{ID: "video-log", UserID: task.UserID, TaskID: task.ID, Capability: "video"}
	for _, rec := range []any{admin, &task, &apiLog} {
		if err := db.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Exec(`CREATE TRIGGER fail_recovery_release BEFORE UPDATE OF lease_owner ON tasks
		WHEN OLD.lease_owner LIKE 'manual-recovery:%' AND NEW.lease_owner = ''
		BEGIN SELECT RAISE(ABORT, 'release failed'); END`).Error; err != nil {
		t.Fatal(err)
	}

	_, err := svc.AdminRecoverVideoByURL(context.Background(), admin, apiLog.ID, server.URL, "")
	if err == nil || !strings.Contains(err.Error(), "不是视频文件") {
		t.Fatalf("expected the original video error, got %v", err)
	}
	var entry model.TaskLog
	if err := db.Where("task_id = ? AND user_id = ? AND level = ? AND message = ?", task.ID, task.UserID, "error", "人工转存租约释放失败").First(&entry).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(entry.Payload, "release failed") {
		t.Fatalf("missing release failure in task log: %q", entry.Payload)
	}
}

func TestAdminRecoverVideoByURLBlocksMediaDeliveryWhenBillingRestoreFails(t *testing.T) {
	allowLoopbackProviderTest(t)
	svc, db := newMediaRecoveryTestService(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = w.Write([]byte("\x00\x00\x00\x14ftypisom\x00\x00\x00\x00isom"))
	}))
	defer server.Close()

	admin := &model.User{ID: "admin-rec", Role: model.UserRoleAdmin, Status: model.UserStatusActive}
	user := &model.User{ID: "poor-user", Username: "poor-user", Role: model.UserRoleUser, Status: model.UserStatusActive}
	if err := db.Create([]*model.User{admin, user}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.CreditAccount{UserID: user.ID, AvailableMicrocredits: 0, ReservedMicrocredits: 0}).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	order := model.BillingOrder{
		ID: "ord-poor", UserID: user.ID, TeamID: "team-1", TaskID: "task-poor", IdempotencyKey: "k-poor",
		Capability: "video", BillingMode: "fixed_request", Status: model.BillingStatusRefunded,
		AmountMicrocredits: 200_000, ReservedAmountMicrocredits: 200_000,
		RefundedAmountMicrocredits: 200_000, RefundedAt: &now,
	}
	task := model.Task{
		ID: "task-poor", UserID: user.ID, Type: "canvas_video", Status: model.TaskStatusFailed,
		BillingOrderID: order.ID, ProviderRequestID: "prov-poor",
	}
	apiLog := model.ApiCallLog{
		ID: "log-poor", UserID: user.ID, TaskID: task.ID, Capability: "video",
		ProviderRequestID: "prov-poor", RequestKind: "create", Method: "POST",
	}
	for _, rec := range []any{&order, &task, &apiLog} {
		if err := db.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
	}

	if _, err := svc.AdminRecoverVideoByURL(context.Background(), admin, apiLog.ID, server.URL+"/clip.mp4", "prov-poor"); err == nil {
		t.Fatal("expected billing restoration failure for refunded team order")
	}
	storedTask, err := svc.repo.Task(task.ID)
	if err != nil || storedTask.Status != model.TaskStatusFailed {
		t.Fatalf("task status = %v, want failed (must not expose succeeded task when billing failed)", storedTask.Status)
	}
	var resCount int64
	if err := db.Model(&model.Resource{}).Where("user_id = ?", user.ID).Count(&resCount).Error; err != nil {
		t.Fatal(err)
	}
	if resCount != 0 {
		t.Fatalf("persisted %d resources despite billing failure, want 0", resCount)
	}
	storedOrder, err := svc.repo.BillingOrder(order.ID)
	if err != nil || storedOrder.Status != model.BillingStatusUncertain {
		t.Fatalf("order status = %v, want uncertain", storedOrder.Status)
	}
}

func TestAdminBatchQueryFailedVideoTasksCapsIDsAndHonorsCancel(t *testing.T) {
	svc := &Service{}
	admin := &model.User{ID: "admin-1", Role: model.UserRoleAdmin, Status: model.UserStatusActive}
	tooMany := make([]string, maxAdminBatchRecoveryIDs+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("log-%d", i)
	}
	if _, err := svc.AdminBatchQueryFailedVideoTasks(context.Background(), admin, tooMany); err == nil {
		t.Fatal("expected error for batch size > maxAdminBatchRecoveryIDs")
	}

	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := svc.AdminBatchQueryFailedVideoTasks(cancelledCtx, admin, []string{"log-a", "log-b"})
	if err != nil {
		t.Fatalf("unexpected error on cancelled batch: %v", err)
	}
	for _, item := range res.Items {
		if !strings.Contains(item.Error, "canceled") {
			t.Fatalf("expected context canceled error on %+v", item)
		}
	}
}

func TestAdminRecoverVideoByURLDoesNotSettleBillingWhenQuotaRejected(t *testing.T) {
	svc, db := newMediaRecoveryTestService(t)
	user := &model.User{ID: "quota-user", Username: "quota-user", Role: model.UserRoleUser, Status: model.UserStatusActive}
	if err := db.Create(user).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.CreditAccount{UserID: user.ID, AvailableMicrocredits: 0, ReservedMicrocredits: 200_000}).Error; err != nil {
		t.Fatal(err)
	}
	order := model.BillingOrder{
		ID: "ord-quota", UserID: user.ID, TaskID: "task-quota", IdempotencyKey: "k-quota",
		Capability: "video", BillingMode: "fixed_request", Status: model.BillingStatusReserved,
		AmountMicrocredits: 200_000, ReservedAmountMicrocredits: 200_000,
	}
	task := model.Task{
		ID: "task-quota", UserID: user.ID, Type: "canvas_video", Status: model.TaskStatusFailed,
		BillingOrderID: order.ID, ProviderRequestID: "prov-quota",
	}
	for _, rec := range []any{&order, &task} {
		if err := db.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
	}

	resultJSON := []byte(`{"mode":"video","video":{"url":"/api/resources/res-1/file"}}`)
	err := svc.saveTaskCompletionWithinStorageQuotaWithHook(&task, resultJSON, nil, false, func(txRepo *repository.Repository) error {
		if err := svc.settleRecoveredBillingTx(txRepo, &task, "prov-quota", false, 0); err != nil {
			return err
		}
		return errors.New("simulated post-settlement tx failure")
	})
	if err == nil {
		t.Fatal("expected transactional failure")
	}
	storedOrder, err := svc.repo.BillingOrder(order.ID)
	if err != nil || storedOrder.Status != model.BillingStatusReserved {
		t.Fatalf("order status = %v, want reserved (billing settlement must roll back with completion tx)", storedOrder.Status)
	}
	storedTask, err := svc.repo.Task(task.ID)
	if err != nil || storedTask.Status != model.TaskStatusFailed {
		t.Fatalf("task status = %v, want failed", storedTask.Status)
	}
}

func TestBillingOrderMatchesTaskOwnerForTeamTasks(t *testing.T) {
	teamTask := &model.Task{ID: "task-team-1", UserID: model.TeamContentKey("team-1")}
	teamOrder := &model.BillingOrder{ID: "ord-1", TaskID: "task-team-1", TeamID: "team-1", UserID: "member-1"}
	wrongTeamOrder := &model.BillingOrder{ID: "ord-2", TaskID: "task-team-1", TeamID: "team-2", UserID: "member-1"}
	personalTask := &model.Task{ID: "task-user-1", UserID: "user-1"}
	personalOrder := &model.BillingOrder{ID: "ord-3", TaskID: "task-user-1", UserID: "user-1"}

	if !billingOrderMatchesTaskOwner(teamTask, teamOrder) {
		t.Fatal("expected team task to match team member billing order")
	}
	if billingOrderMatchesTaskOwner(teamTask, wrongTeamOrder) {
		t.Fatal("expected mismatched team ID to be rejected")
	}
	if !billingOrderMatchesTaskOwner(personalTask, personalOrder) {
		t.Fatal("expected personal task to match personal order")
	}
	personalOrder.TeamID = "team-1"
	if billingOrderMatchesTaskOwner(personalTask, personalOrder) {
		t.Fatal("a team order must not be used to recover a personal task by the same payer")
	}
}
