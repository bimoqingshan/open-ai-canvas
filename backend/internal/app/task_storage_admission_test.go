package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
)

func TestTaskTypeProducesStoredFile(t *testing.T) {
	for _, taskType := range []string{"canvas_image", "canvas_video", "canvas_audio", "video_generate", voiceTaskType, model.TaskTypeTimelineRender} {
		if !taskTypeProducesStoredFile(taskType) {
			t.Fatalf("taskTypeProducesStoredFile(%q) = false", taskType)
		}
	}
	for _, taskType := range []string{"text", "canvas_text", model.TaskTypeTimelineTranscription} {
		if taskTypeProducesStoredFile(taskType) {
			t.Fatalf("taskTypeProducesStoredFile(%q) = true", taskType)
		}
	}
}

func fillTaskFileStorage(t *testing.T, db *gorm.DB, owner string) {
	t.Helper()
	id := newID()
	if err := db.Create(&model.Resource{ID: id, UserID: owner, Status: model.ResourceStatusReady, Provider: "local", ObjectKey: id, Size: gigabytes(defaultRuntimePolicy().Resource.StoredFileGB)}).Error; err != nil {
		t.Fatal(err)
	}
}

func queuedImageTaskForStorageTest(t *testing.T, team bool) (*Service, *gorm.DB, *model.Task) {
	t.Helper()
	var s *Service
	var db *gorm.DB
	if team {
		s, db = newTeamTextTestService(t)
	} else {
		s, db, _, _ = creationTestService(t)
		s.activeCancels = make(map[string]context.CancelFunc)
	}
	profile := DefaultModelCapabilityConfigForModel(string(model.ChannelInterfaceOpenAIImage), "image-test")
	for _, item := range []any{
		&model.ChannelModel{ID: "image-cm", ChannelID: "channel", ModelKey: "image-test", Capability: "image", Protocol: model.ChannelInterfaceOpenAIImage, CapabilityConfigJSON: mustEncodeModelCapabilityConfig(t, profile), BillingMode: "fixed_request", UnitPriceMicrocredits: 100, PriceConfigured: true, Enabled: true},
		&model.ChannelModelPriceTier{ID: "image-tier", ChannelModelID: "image-cm", SelectorKey: "{}", SelectorJSON: "{}", BillingMode: "fixed_request", UnitPriceMicrocredits: 100, PriceConfigured: true, Enabled: true},
	} {
		if err := db.Create(item).Error; err != nil {
			t.Fatal(err)
		}
	}
	req := CreateTaskRequest{
		Type: "canvas_image", Operation: "image", Prompt: "生成测试图片",
		Input: map[string]any{
			"mode": "image", "prompt": "生成测试图片",
			"config": map[string]any{"channelId": "channel", "model": "image-test", "size": "1024x1024", "imageResolution": "1k"},
		},
	}
	if team {
		limit := int64(100)
		req.IdempotencyKey, req.MaxChargeMicrocredits = newID(), &limit
		result, err := s.TeamWorkspaceTask("worker", "team", req, false)
		if err != nil {
			t.Fatal(err)
		}
		return s, db, result.(*model.Task)
	}
	task, err := s.CreateTask("user", req)
	if err != nil {
		t.Fatal(err)
	}
	return s, db, task
}

func processQueuedStorageTask(t *testing.T, s *Service, task *model.Task) (calls int, err error) {
	t.Helper()
	claimed, err := s.repo.ClaimNextTask("worker", time.Minute)
	if err != nil || claimed == nil || claimed.ID != task.ID {
		t.Fatalf("claim: %+v, %v", claimed, err)
	}
	probe := &queuedChannelExecutionProbe{Service: s}
	s.taskRouteExecutor = &taskRouteExecutor{port: probe}
	err = s.taskWorker().processClaimedTask(claimed, nil)
	return probe.calls, err
}

func TestWorkerRechecksStorageBeforeFirstDispatch(t *testing.T) {
	for _, tc := range []struct {
		name, owner     string
		personalBalance int64
		team            bool
	}{
		{name: "personal", owner: "user", personalBalance: 10000},
		{name: "team", owner: model.TeamContentKey("team"), team: true, personalBalance: 1234},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, db, task := queuedImageTaskForStorageTest(t, tc.team)
			order, err := s.repo.BillingOrder(task.BillingOrderID)
			if err != nil || order.Status != model.BillingStatusReserved || order.ReservedAmountMicrocredits == 0 {
				t.Fatalf("expected reserved order, got %+v, %v", order, err)
			}
			fillTaskFileStorage(t, db, tc.owner)
			calls, err := processQueuedStorageTask(t, s, task)
			if err == nil || !strings.Contains(err.Error(), "账号文件容量已达到") || calls != 0 {
				t.Fatalf("expected rejection before dispatch, calls=%d, err=%v", calls, err)
			}
			stored, err := s.repo.Task(task.ID)
			if err != nil || stored.Status != model.TaskStatusFailed || !strings.Contains(stored.Error, "账号文件容量已达到") || stored.LeaseOwner != "" {
				t.Fatalf("task: %+v, %v", stored, err)
			}
			attempts, err := s.repo.RouteAttempts(task.ID, task.RouteRun)
			if err != nil || len(attempts) != 0 {
				t.Fatalf("route attempts=%d, %v", len(attempts), err)
			}
			order, err = s.repo.BillingOrder(task.BillingOrderID)
			if err != nil || order.Status != model.BillingStatusRefunded {
				t.Fatalf("expected refunded order, got %+v, %v", order, err)
			}
			if tc.team {
				member, err := s.repo.CreditAccountByID(model.TeamMemberCreditAccountID("worker-member"))
				if err != nil || member.AvailableMicrocredits != 2000 || member.ReservedMicrocredits != 0 {
					t.Fatalf("team member account: %+v, %v", member, err)
				}
			}
			personal, err := s.repo.CreditAccount(order.UserID)
			if err != nil || personal.ReservedMicrocredits != 0 || personal.AvailableMicrocredits != tc.personalBalance {
				t.Fatalf("personal account: %+v, %v", personal, err)
			}
		})
	}
}

func TestWorkerPreservesSubmittedMediaWhenStorageFull(t *testing.T) {
	for _, tc := range []struct {
		name, requestID, pollStage, dispatch string
	}{
		{name: "provider request", requestID: "upstream-request"},
		{name: "accepted stage", pollStage: "accepted"},
		{name: "poll stage", pollStage: "poll"},
		{name: "accepted attempt", dispatch: "accepted"},
		{name: "unknown attempt with recoverable id", dispatch: "submission_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, db, task := queuedImageTaskForStorageTest(t, false)
			if err := db.Model(task).Updates(map[string]any{"provider_request_id": tc.requestID, "poll_stage": tc.pollStage}).Error; err != nil {
				t.Fatal(err)
			}
			if tc.dispatch != "" {
				attempt := &model.RouteAttempt{ID: newID(), TaskID: task.ID, RouteRun: task.RouteRun, DispatchState: tc.dispatch, ProviderRequestID: "accepted-request", Status: "selected", AttemptNumber: 1}
				if err := db.Create(attempt).Error; err != nil {
					t.Fatal(err)
				}
			}
			fillTaskFileStorage(t, db, task.UserID)
			calls, err := processQueuedStorageTask(t, s, task)
			if calls != 1 || err == nil || !strings.Contains(err.Error(), "execution probe reached") {
				t.Fatalf("submitted path blocked: calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestWorkerPreservesBillingReviewWhenStorageFull(t *testing.T) {
	for _, tc := range []struct {
		name, dispatch string
	}{
		{name: "legacy task without submission record"},
		{name: "submission without recoverable id", dispatch: "submission_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, db, task := queuedImageTaskForStorageTest(t, false)
			if err := db.Model(task).Update("attempts", 1).Error; err != nil {
				t.Fatal(err)
			}
			if tc.dispatch != "" {
				attempt := &model.RouteAttempt{ID: newID(), TaskID: task.ID, RouteRun: task.RouteRun, DispatchState: tc.dispatch, Status: "dispatching", AttemptNumber: 1}
				if err := db.Create(attempt).Error; err != nil {
					t.Fatal(err)
				}
			}
			fillTaskFileStorage(t, db, task.UserID)
			calls, err := processQueuedStorageTask(t, s, task)
			if err == nil || calls != 0 || (tc.dispatch != "" && !isRouteDispatchUncertain(err)) {
				t.Fatalf("task must not be submitted again, calls=%d err=%v", calls, err)
			}
			order, err := s.repo.BillingOrder(task.BillingOrderID)
			if err != nil || order.Status != model.BillingStatusUncertain {
				t.Fatalf("expected billing review, got %+v, %v", order, err)
			}
			account, err := s.repo.CreditAccount(task.UserID)
			if err != nil || account.ReservedMicrocredits != 100 {
				t.Fatalf("unresolved reservation must not be refunded: %+v, %v", account, err)
			}
		})
	}
}

func TestValidateStoredFileCapacityRejectsFullAccount(t *testing.T) {
	limit := gigabytes(defaultRuntimePolicy().Resource.StoredFileGB)
	for _, test := range []struct {
		name    string
		stored  int64
		pending int64
	}{
		{name: "stored files fill capacity", stored: limit},
		{name: "pending upload fills capacity", stored: limit - 1, pending: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := validateStoredFileCapacity(test.stored, test.pending, limit)
			if err == nil || !strings.Contains(err.Error(), "账号文件容量已达到") {
				t.Fatalf("validateStoredFileCapacity() error = %v", err)
			}
		})
	}
}

func TestValidateStoredFileCapacityAllowsRemainingSpace(t *testing.T) {
	limit := gigabytes(defaultRuntimePolicy().Resource.StoredFileGB)
	if err := validateStoredFileCapacity(limit-2, 1, limit); err != nil {
		t.Fatalf("validateStoredFileCapacity() error = %v", err)
	}
}

func TestRequireStoredFileCapacityForTaskChecksDailyUploadHeadroom(t *testing.T) {
	policy := defaultRuntimePolicy()
	dailyLimit := megabytes(policy.Resource.DailyUploadMB)
	generatedFileBytes := megabytes(policy.Resource.GeneratedFileMB)
	userID := "usr-admission-daily"
	day := time.Now().UTC().Format("2006-01-02")

	for _, test := range []struct {
		name    string
		used    int64
		wantErr bool
	}{
		{name: "exactly one maximum file remains", used: dailyLimit - generatedFileBytes, wantErr: true},
		{name: "one byte above maximum file remains", used: dailyLimit - generatedFileBytes - 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			svc, db := newTimelineTaskTestService(t)
			if err := db.Create(&model.UserDailyUploadUsage{ID: userID + ":" + day, UserID: userID, Day: day, Bytes: test.used}).Error; err != nil {
				t.Fatalf("seed daily upload usage: %v", err)
			}
			err := svc.requireStoredFileCapacityForTask(userID, "canvas_image", policy)
			if test.wantErr && (err == nil || !strings.Contains(err.Error(), "最大生成文件")) {
				t.Fatalf("requireStoredFileCapacityForTask() error = %v, want daily headroom rejection", err)
			}
			if !test.wantErr && err != nil {
				t.Fatalf("requireStoredFileCapacityForTask() error = %v, want nil", err)
			}
		})
	}
}

func TestRequireStoredFileCapacityForTaskReleasesExpiredUploadQuota(t *testing.T) {
	svc, db := newTimelineTaskTestService(t)
	policy := defaultRuntimePolicy()
	used := megabytes(policy.Resource.DailyUploadMB) - megabytes(policy.Resource.GeneratedFileMB)
	now := time.Now().UTC()
	day := now.Format("2006-01-02")
	const userID = "usr-upload-admission"
	if err := db.Create(&model.UserDailyUploadUsage{ID: userID + ":" + day, UserID: userID, Day: day, Bytes: used}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&[]model.UploadReservation{
		{ID: "expired", UserID: userID, Day: day, Size: 7, ExpiresAt: now.Add(-time.Minute).In(time.FixedZone("UTC+14", 14*3600))},
		{ID: "active", UserID: userID, Day: day, Size: 9, ExpiresAt: now.Add(time.Hour)},
		{ID: "other", UserID: "another-user", Day: day, Size: 12, ExpiresAt: now.Add(-time.Minute)},
	}).Error; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := svc.requireStoredFileCapacityForTask(userID, "canvas_image", policy); err != nil {
			t.Fatalf("admit after releasing expired reservation: %v", err)
		}
		if got, err := svc.repo.DailyUploadBytes(userID, day); err != nil || got != used-7 {
			t.Fatalf("daily usage=%d want %d err=%v", got, used-7, err)
		}
		if pending, err := svc.repo.UserPendingUploadReservationBytes(userID); err != nil || pending != 9 {
			t.Fatalf("active reservation bytes=%d want 9 err=%v", pending, err)
		}
	}
	var count int64
	if err := db.Model(&model.UploadReservation{}).Where("id IN ?", []string{"active", "other"}).Count(&count).Error; err != nil || count != 2 {
		t.Fatalf("other reservations=%d want 2 err=%v", count, err)
	}
}

func TestRequireStoredFileCapacityForTaskChecksAssetQuota(t *testing.T) {
	for _, test := range []struct {
		name      string
		configure func(*RuntimePolicySetting)
		payload   string
		wantErr   string
	}{
		{name: "asset count full", configure: func(policy *RuntimePolicySetting) { policy.Resource.AssetCount = 1 }, wantErr: "账号素材数量已达到"},
		{name: "structured storage full", configure: func(policy *RuntimePolicySetting) { policy.Resource.StructuredDataMB = 1 }, payload: strings.Repeat("x", int(megabytes(1))+1), wantErr: "账号画布和素材数据已达到"},
	} {
		t.Run(test.name, func(t *testing.T) {
			svc, db := newTimelineTaskTestService(t)
			policy := defaultRuntimePolicy()
			test.configure(&policy)
			if err := db.Create(&model.Asset{ID: "asset-admission-test", UserID: "usr-admission-asset", PayloadJSON: test.payload}).Error; err != nil {
				t.Fatalf("seed asset: %v", err)
			}
			err := svc.requireStoredFileCapacityForTask("usr-admission-asset", "canvas_image", policy)
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("requireStoredFileCapacityForTask() error = %v, want %q", err, test.wantErr)
			}
		})
	}
}

func TestRequireStoredFileCapacityForTaskSkipsFileQuotasForText(t *testing.T) {
	svc, db := newTimelineTaskTestService(t)
	policy := defaultRuntimePolicy()
	policy.Resource.AssetCount = 1
	userID := "usr-admission-text"
	day := time.Now().UTC().Format("2006-01-02")
	if err := db.Create(&model.Asset{ID: "asset-admission-text", UserID: userID}).Error; err != nil {
		t.Fatalf("seed asset: %v", err)
	}
	if err := db.Create(&model.UserDailyUploadUsage{ID: userID + ":" + day, UserID: userID, Day: day, Bytes: megabytes(policy.Resource.DailyUploadMB)}).Error; err != nil {
		t.Fatalf("seed daily upload usage: %v", err)
	}
	if err := db.Create(&model.Resource{ID: "resource-admission-text", UserID: userID, Status: model.ResourceStatusReady, Provider: "local", ObjectKey: "admission-text.bin", Size: gigabytes(policy.Resource.StoredFileGB)}).Error; err != nil {
		t.Fatalf("seed stored resource: %v", err)
	}
	if err := svc.requireStoredFileCapacityForTask(userID, "text", policy); err != nil {
		t.Fatalf("requireStoredFileCapacityForTask(text) error = %v, want nil", err)
	}
}
