package app

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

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
