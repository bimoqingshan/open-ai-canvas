package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

func TestCompleteDirectS3ResourceUploadMissingSessionReturnsBadRequest(t *testing.T) {
	db := newSQLiteTestDB(t)
	if err := db.AutoMigrate(&model.DirectUploadSession{}, &model.Resource{}); err != nil {
		t.Fatal(err)
	}
	svc := &Service{repo: repository.New(db)}

	_, err := svc.CompleteDirectS3ResourceUpload(context.Background(), "user-1", "missing-resv", DirectS3CompleteInput{
		FileName:                "a.png",
		Kind:                    "image",
		RequirePersistedSession: true,
	})
	if err == nil {
		t.Fatal("expected error for missing direct upload session")
	}
	appErr, ok := err.(*AppError)
	if !ok || appErr.Status != http.StatusBadRequest {
		t.Fatalf("err = %#v, want AppError 400", err)
	}
}

func TestUnifiedFixedRequestImageBillingMultipliesByCount(t *testing.T) {
	db := newSQLiteTestDB(t)
	if err := db.AutoMigrate(
		&model.SystemSetting{},
		&model.User{},
		&model.UserGroup{},
		&model.UserGroupChannel{},
		&model.ModelChannel{},
		&model.ChannelModel{},
		&model.LogicalModel{},
		&model.LogicalModelRevision{},
		&model.LogicalModelRoute{},
		&model.BillingOrder{},
		&model.CreditAccount{},
		&model.CreditLedgerEntry{},
	); err != nil {
		t.Fatal(err)
	}
	svc := &Service{repo: repository.New(db)}
	for _, value := range []any{
		&model.SystemSetting{Key: "feature_credits", ValueJSON: "true"},
		&model.UserGroup{ID: "grp-default", Code: model.DefaultUserGroupCode, Name: "默认", RatioBasisPoints: 10000, AllChannels: true, PointsPerUSD: CreditScale, PointsPerCNY: CreditScale, ModelOverridesJSON: "[]"},
		&model.User{ID: "user-1", Username: "u1", Status: model.UserStatusActive, UserGroup: model.DefaultUserGroupCode},
		&model.CreditAccount{UserID: "user-1", AvailableMicrocredits: 100000},
		&model.ModelChannel{ID: "ch-1", Name: "c1", Enabled: true, Scope: "system"},
		&model.ChannelModel{ID: "cm-1", ChannelID: "ch-1", ModelKey: "img-m", Capability: "image", Enabled: true},
		&model.LogicalModel{
			ID:                    "lm-1",
			Code:                  "img-logical",
			Capability:            "image",
			Enabled:               true,
			PricePolicy:           "unified",
			BillingMode:           "fixed_request",
			UnitPriceMicrocredits: 250,
			ActiveRevisionID:      "rev-1",
		},
		&model.LogicalModelRevision{ID: "rev-1", LogicalModelID: "lm-1"},
		&model.LogicalModelRoute{ID: "route-1", LogicalModelRevisionID: "rev-1", ChannelModelID: "cm-1", Enabled: true},
	} {
		if err := db.Create(value).Error; err != nil {
			t.Fatal(err)
		}
	}
	task := &model.Task{
		ID:                     "task-img-count",
		UserID:                 "user-1",
		Type:                   "image",
		LogicalModelID:         "lm-1",
		LogicalModelRevisionID: "rev-1",
		RouteID:                "route-1",
		ChannelModelID:         "cm-1",
	}
	input := map[string]any{
		"mode": "image",
		"capabilityOptions": map[string]any{
			"count": 3,
		},
	}
	order, err := svc.newLogicalModelBillingOrder("user-1", "user-1", task, input)
	if err != nil {
		t.Fatalf("newLogicalModelBillingOrder err = %v", err)
	}
	if order.Quantity != 3 || order.AmountMicrocredits != 750 {
		t.Fatalf("order Quantity=%d AmountMicrocredits=%d, want 3 / 750", order.Quantity, order.AmountMicrocredits)
	}
}

func TestTeamReferenceVideoBillingUsesTeamResourceOwner(t *testing.T) {
	db := newSQLiteTestDB(t)
	if err := db.AutoMigrate(&model.Resource{}, &model.CreditAccount{}, &model.BillingOrder{}, &model.CreditLedgerEntry{}, &model.ModelChannel{}, &model.ChannelModel{}); err != nil {
		t.Fatal(err)
	}
	svc := &Service{repo: repository.New(db)}
	teamOwner := "team:team-42"
	res := model.Resource{
		ID:         "res-vid-1",
		UserID:     teamOwner,
		Kind:       "video",
		Status:     model.ResourceStatusReady,
		DurationMs: 6000,
	}
	if err := db.Create(&res).Error; err != nil {
		t.Fatal(err)
	}
	input := map[string]any{
		"mode": "video",
		"referenceVideos": []any{
			map[string]any{"storageKey": "resource:res-vid-1"},
		},
		"config": map[string]any{
			"duration": 5,
		},
	}
	personalEst := svc.estimateTaskBilling("user-personal", input, "video")
	teamEst := svc.estimateTaskBilling(teamOwner, input, "video")
	if _, personalErr := personalEst.ReferenceVideos.Measure(); personalErr == nil || personalErr.Error() != "第 1 个参考视频不存在或尚未就绪，无法测量时长" {
		t.Fatalf("personal Measure() err = %v, want missing resource error", personalErr)
	}
	// teamEst finds the Ready resource owned by team:team-42 before attempting media probing.
	if _, teamErr := teamEst.ReferenceVideos.Measure(); teamErr != nil && teamErr.Error() == "第 1 个参考视频不存在或尚未就绪，无法测量时长" {
		t.Fatalf("team Measure() still failed with missing resource for team owner: %v", teamErr)
	}
}

func TestCancelledMediaBatchWithInFlightTasksSkipsCheckpoint(t *testing.T) {
	db := newSQLiteTestDB(t)
	if err := db.AutoMigrate(&model.CloudAgentExecution{}, &model.CloudAgentEventRecord{}); err != nil {
		t.Fatal(err)
	}
	svc := &Service{repo: repository.New(db)}

	batch := &cloudAgentMediaBatch{
		ID:    "batch-1",
		Phase: cloudAgentMediaBatchPhaseRunning,
		Items: []cloudAgentMediaBatchItem{
			{NodeID: "n1", Status: cloudAgentMediaBatchItemSubmitted, TaskIDs: []string{"t1"}},
		},
	}
	state := &cloudAgentRuntime{MediaBatch: batch}
	stateBytes, _ := json.Marshal(state)
	run := &model.CloudAgentExecution{
		ID:        "run-1",
		UserID:    "user-1",
		Revision:  1,
		StateJSON: string(stateBytes),
	}
	if err := db.Create(run).Error; err != nil {
		t.Fatal(err)
	}

	done, err := svc.closeCloudAgentMediaBatchAfterStop(context.Background(), run, state)
	if err != nil {
		t.Fatalf("closeCloudAgentMediaBatchAfterStop err = %v", err)
	}
	if done {
		t.Fatal("expected done=false while batch still has in-flight items")
	}
	var refreshed model.CloudAgentExecution
	if err := db.First(&refreshed, "id = ?", run.ID).Error; err != nil {
		t.Fatal(err)
	}
	if refreshed.Revision != 1 {
		t.Fatalf("Revision incremented to %d; expected no redundant checkpoint writes", refreshed.Revision)
	}
}

func TestDeleteAssetsAndResourcesProtectsLinghuaAndDiscoverInTx(t *testing.T) {
	db := newSQLiteTestDB(t)
	if err := db.AutoMigrate(
		&model.Asset{},
		&model.AssetVersion{},
		&model.AssetRepresentation{},
		&model.ShotAssetReference{},
		&model.CharacterVoiceBinding{},
		&model.ProjectAssetLink{},
		&model.ProjectAssetCandidate{},
		&model.Resource{},
		&model.ResourceDeletionJob{},
		&model.ArkPrivateAssetBinding{},
		&model.CanvasSnapshotResource{},
		&model.OfficialAssetRecommendation{},
		&model.OfficialAsset{},
		&model.DiscoverCanvas{},
		&model.CommunityWork{},
		&model.CreatorChallenge{},
		&model.ApiCallLog{},
	); err != nil {
		t.Fatal(err)
	}
	repo := repository.New(db)
	if err := db.Create(&model.Resource{ID: "res-comm", UserID: "u1", Kind: "video", Status: model.ResourceStatusReady}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Resource{ID: "res-cov", UserID: "u1", Kind: "image", Status: model.ResourceStatusReady}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Asset{ID: "asset-comm", UserID: "u1", Kind: "video", Title: "w", PayloadJSON: `{"data":{"storageKey":"resource:res-comm"}}`}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.CommunityWork{ID: "work-1", UserID: "u1", Title: "w", CategoryID: "short", VideoResourceID: "res-comm", CoverResourceID: "res-cov", Status: "pending"}).Error; err != nil {
		t.Fatal(err)
	}

	err := repo.DeleteAssetsAndResources("u1", []string{"asset-comm"}, []string{"res-comm"}, nil, true)
	if err != repository.ErrLinghuaResourceReferenced {
		t.Fatalf("DeleteAssetsAndResources err = %v, want ErrLinghuaResourceReferenced", err)
	}
}

func TestCachedStructuredStorageUsageTxDoesNotPopulateSharedCache(t *testing.T) {
	db := newSQLiteTestDB(t)
	if err := db.AutoMigrate(&model.Asset{}, &model.CanvasProject{}); err != nil {
		t.Fatal(err)
	}
	svc := &Service{repo: repository.New(db)}
	policy := RuntimeResourcePolicy{AssetCount: 100, CanvasCount: 100, StructuredDataMB: 100}
	if _, err := svc.cachedStructuredStorageUsageTx(svc.repo, "u-tx", 0, policy); err != nil {
		t.Fatal(err)
	}
	if _, cached := svc.storageUsageCache.getStructured("u-tx", time.Now()); cached {
		t.Fatal("cachedStructuredStorageUsageTx unexpectedly populated shared cache")
	}
}

func TestDeleteDetachedResourcesBlocksProjectAndWorkbenchToolReferences(t *testing.T) {
	svc, db, _, _ := newAdminStorageDeleteTestService(t)
	now := time.Now()
	user := model.User{ID: "user-ref-1", Username: "refuser", Role: model.UserRoleUser, Status: model.UserStatusActive}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	resProject := model.Resource{
		ID:        "res-project-cover",
		UserID:    user.ID,
		Kind:      "image",
		Status:    model.ResourceStatusReady,
		Provider:  "local",
		ObjectKey: "users/user-ref-1/image/project-cover.png",
		CreatedAt: now,
		UpdatedAt: now,
	}
	resWorkbench := model.Resource{
		ID:        "res-workbench-icon",
		UserID:    user.ID,
		Kind:      "image",
		Status:    model.ResourceStatusReady,
		Provider:  "local",
		ObjectKey: "users/user-ref-1/image/workbench-icon.png",
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := db.Create([]model.Resource{resProject, resWorkbench}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Project{
		ID:              "proj-1",
		UserID:          user.ID,
		Name:            "Cover Project",
		CoverResourceID: resProject.ID,
		Status:          model.ProjectStatusActive,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.WorkbenchTool{
		ID:             "tool-1",
		Kind:           "image",
		CategoryID:     "cat-1",
		Name:           "Tool",
		IconResourceID: resWorkbench.ID,
		Enabled:        true,
		CapabilityJSON: "{}",
	}).Error; err != nil {
		t.Fatal(err)
	}

	detached, err := svc.findDetachedCandidates(user.ID, []model.Resource{resProject, resWorkbench})
	if err != nil {
		t.Fatal(err)
	}
	if len(detached) != 0 {
		t.Fatalf("findDetachedCandidates returned %d referenced resources, want 0", len(detached))
	}
	for _, res := range []model.Resource{resProject, resWorkbench} {
		if err := svc.repo.DeleteDetachedResources([]model.Resource{res}, nil); !errors.Is(err, repository.ErrResourceCleanupStillReferenced) {
			t.Fatalf("DeleteDetachedResources(%s) = %v, want ErrResourceCleanupStillReferenced", res.ID, err)
		}
	}
}

func TestTextStreamAllowsWhitespaceFlushAndSplitsUTF8Chunks(t *testing.T) {
	svc, db, _, _ := newAdminStorageDeleteTestService(t)
	user := model.User{ID: "user-stream-1", Username: "streamuser", Role: model.UserRoleUser, Status: model.UserStatusActive}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	task := model.Task{
		ID:        "task-text-stream-1",
		UserID:    user.ID,
		Type:      "canvas_text",
		Operation: "text",
		Status:    model.TaskStatusRunning,
		InputJSON: `{"replay":true}`,
	}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}

	if _, err := svc.AppendTaskTextDelta(user.ID, task.ID, "   \n  "); err == nil {
		t.Fatal("AppendTaskTextDelta accepted whitespace-only HTTP delta")
	}
	if _, err := svc.appendTaskTextDelta(user.ID, task.ID, "   \n  ", true); err != nil {
		t.Fatalf("internal appendTaskTextDelta rejected whitespace flush: %v", err)
	}

	bigChinese := strings.Repeat("灵", 30000) // 90,000 UTF-8 bytes (> 64 KiB)
	chunks := splitTextStreamChunks(bigChinese, textReplayMaxEventBytes)
	if len(chunks) < 2 {
		t.Fatalf("splitTextStreamChunks returned %d chunks, want >= 2", len(chunks))
	}
	var rebuilt strings.Builder
	for i, chunk := range chunks {
		if len(chunk) > textReplayMaxEventBytes {
			t.Fatalf("chunk %d length = %d > %d", i, len(chunk), textReplayMaxEventBytes)
		}
		if !utf8.ValidString(chunk) {
			t.Fatalf("chunk %d is not valid UTF-8", i)
		}
		rebuilt.WriteString(chunk)
	}
	if rebuilt.String() != bigChinese {
		t.Fatal("rebuilt text mismatch after splitting chunks")
	}
}

func TestReclaimStaleArkPrivateAssetBinding(t *testing.T) {
	svc, db, _, _ := newAdminStorageDeleteTestService(t)
	staleUpdated := time.Now().Add(-10 * time.Minute)
	binding := model.ArkPrivateAssetBinding{
		ID:          "ark-bind-1",
		UserID:      "user-1",
		ResourceID:  "res-1",
		ProjectName: "default",
		Status:      arkPrivateAssetStatusNew,
		ArkAssetID:  "",
		Error:       "previous transient error",
		CreatedAt:   staleUpdated,
		UpdatedAt:   staleUpdated,
	}
	if err := db.Create(&binding).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.ArkPrivateAssetBinding{}).Where("id = ?", binding.ID).UpdateColumn("updated_at", staleUpdated).Error; err != nil {
		t.Fatal(err)
	}

	staleBefore := time.Now().Add(-arkPrivateAssetCreatingStaleAfter)
	reclaimed, err := svc.repo.ReclaimStaleArkPrivateAssetBinding(binding.ID, staleBefore)
	if err != nil {
		t.Fatal(err)
	}
	if !reclaimed {
		t.Fatal("first ReclaimStaleArkPrivateAssetBinding returned false, want true")
	}
	reclaimedAgain, err := svc.repo.ReclaimStaleArkPrivateAssetBinding(binding.ID, staleBefore)
	if err != nil {
		t.Fatal(err)
	}
	if reclaimedAgain {
		t.Fatal("second ReclaimStaleArkPrivateAssetBinding returned true, want false")
	}
}

func TestVideoPollTransientFailureLimitAndBackoff(t *testing.T) {
	var waits []time.Duration
	policy := fastVideoPollPolicy()
	policy.InitialDelay = 10 * time.Millisecond
	policy.Interval = 10 * time.Millisecond
	policy.MaxTransientFailures = 3
	policy.Sleep = func(_ context.Context, delay time.Duration) error {
		waits = append(waits, delay)
		return nil
	}
	attempts := 0
	_, err := runVideoPollLoop(context.Background(), "provider-task-transient", policy, func(context.Context) (videoPollOutcome, error) {
		attempts++
		return videoPollOutcome{}, providerHTTPError{StatusCode: http.StatusBadGateway, Status: "502 Bad Gateway"}
	})
	var httpErr providerHTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusBadGateway {
		t.Fatalf("err = %#v, want 502 provider error", err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
	if len(waits) != 3 || waits[1] != 10*time.Millisecond || waits[2] < 20*time.Millisecond {
		t.Fatalf("waits = %v, want exact first retry interval then backoff >= 20ms", waits)
	}
}

func TestUpdateTaskProviderCancellationWithLeaseRejectsStaleOwner(t *testing.T) {
	svc, db, _, _ := newAdminStorageDeleteTestService(t)
	now := time.Now()
	task := model.Task{
		ID:                        "task-cancel-lease-1",
		UserID:                    "user-1",
		Type:                      "canvas_video",
		Operation:                 "video",
		Status:                    model.TaskStatusCancelled,
		ProviderRequestID:         "prov-req-1",
		ProviderCancelStatus:      model.ProviderCancelStatusRequested,
		ProviderCancelAttempts:    1,
		ProviderCancelRequestedAt: &now,
		ProviderCancelNextCheckAt: &now,
	}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	claimed, err := svc.repo.ClaimNextTaskProviderCancellation("provider-cancel:worker-a", time.Minute)
	if err != nil || claimed == nil {
		t.Fatalf("ClaimNextTaskProviderCancellation = %+v, %v", claimed, err)
	}
	if err := svc.repo.UpdateTaskProviderCancellationWithLease(task.ID, "provider-cancel:stale-worker", model.ProviderCancelStatusRequested, model.ProviderCancelStatusConfirmed, "", nil, &now); !errors.Is(err, repository.ErrTaskProviderCancellationConflict) {
		t.Fatalf("stale owner update err = %v, want ErrTaskProviderCancellationConflict", err)
	}
	if err := svc.repo.UpdateTaskProviderCancellationWithLease(task.ID, claimed.LeaseOwner, model.ProviderCancelStatusRequested, model.ProviderCancelStatusConfirmed, "", nil, &now); err != nil {
		t.Fatalf("active owner update err = %v", err)
	}
}

func TestNavigationMenuRejectsProtocolRelativeImageURL(t *testing.T) {
	_, err := normalizeNavigationMenuItem(NavigationMenuItemInput{
		ID:         "contact-us",
		Title:      "联系我们",
		Path:       "/linghua/contact",
		GroupTitle: "支持",
		Icon:       "phone",
		Enabled:    true,
		ContactCards: []model.NavigationContactCard{
			{Title: "客服", Description: "扫码", ImageURL: "//evil.example/a.png"},
		},
	})
	if err == nil {
		t.Fatal("normalizeNavigationMenuItem accepted protocol-relative // image URL")
	}
}

func TestHomeCarouselRejectsInvalidBannerAndSupportRefs(t *testing.T) {
	svc, _, _, admin := newAdminStorageDeleteTestService(t)
	baseSlide := HomeCarouselSlide{
		ID:            "slide-1",
		Enabled:       true,
		Title:         "Hero",
		PosterURL:     "/home-banner/hero.png",
		DetailContent: json.RawMessage(`[]`),
	}
	if _, err := svc.UpdateAdminHomeCarousel(admin, HomeCarouselConfig{
		IntervalMS: 5000,
		Slides:     []HomeCarouselSlide{baseSlide},
		RegionRefs: HomeCarouselRegionRefs{Primary: []string{"slide-1"}, Banner: []string{"missing-banner"}},
	}); err == nil {
		t.Fatal("UpdateAdminHomeCarousel accepted unknown banner slide ref")
	}
	if _, err := svc.UpdateAdminHomeCarousel(admin, HomeCarouselConfig{
		IntervalMS: 5000,
		Slides:     []HomeCarouselSlide{baseSlide},
		RegionRefs: HomeCarouselRegionRefs{Primary: []string{"slide-1"}, Support: []string{"missing-support"}},
	}); err == nil {
		t.Fatal("UpdateAdminHomeCarousel accepted unknown support slide ref")
	}
}
