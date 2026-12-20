package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"yingce/backend/internal/model"

	"gorm.io/gorm"
)

func TestDeleteTeamAssetWithNoOwnedResourcesSkipsGlobalProtectedScans(t *testing.T) {
	svc, db, _ := newResourceDeletionTestService(t)
	if err := db.AutoMigrate(&model.OfficialAssetRecommendation{}, &model.DiscoverCanvas{}, &model.ArkPortraitAsset{}, &model.CommunityWork{}, &model.CreatorChallenge{}); err != nil {
		t.Fatal(err)
	}

	teamOwner := model.TeamContentKey("team-1")
	asset := model.Asset{
		ID:          "team-asset-no-res",
		UserID:      teamOwner,
		Kind:        "text",
		Title:       "纯文本团队素材",
		Status:      model.AssetVersionStatusArchived,
		PayloadJSON: `{"id":"team-asset-no-res","title":"纯文本团队素材"}`,
		CreatedAt:   time.Now(),
		UpdatedAt:   time.Now(),
	}
	if err := db.Create(&asset).Error; err != nil {
		t.Fatal(err)
	}
	// Seed a team canvas that references the workspace asset ID so DeleteUserAsset
	// exercises resource_delete.go's `len(ownedIDs) == 0 && team` branch and returns
	// team_asset_referenced before repository.DeleteAssetsAndResources.
	if err := db.Create(&model.CanvasProject{
		ID:          "team-canvas-1",
		UserID:      teamOwner,
		Title:       "团队画布",
		PayloadJSON: `{"nodes":[{"id":"n1","metadata":{"assetId":"team-asset-no-res"}}]}`,
		CreatedAt:   time.Now(),
		UpdatedAt:   time.Now(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	// Seed a malformed official recommendation row: if OfficialRecommendationResourceIDs
	// were called with empty ownedIDs, its full-table scan would unmarshal this and fail!
	if err := db.Create(&model.OfficialAssetRecommendation{
		ID:           "rec-bad",
		SubmitterID:  "other-user",
		AssetID:      "other-asset",
		Status:       model.OfficialAssetRecommendationPending,
		SnapshotJSON: "{malformed-json",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.DiscoverCanvas{
		ID:                      "disc-1",
		Title:                   "广场画布",
		CoverResourceID:         "some-res",
		SnapshotResourceIDsJSON: `["some-res"]`,
	}).Error; err != nil {
		t.Fatal(err)
	}

	var scannedGlobalTables []string
	if err := db.Callback().Query().After("gorm:query").Register("test:watch_global_tables_delete", func(tx *gorm.DB) {
		if tx.Statement == nil {
			return
		}
		sqlText := tx.Statement.SQL.String()
		for _, table := range []string{"official_asset_recommendations", "discover_canvases", "ark_portrait_assets"} {
			if strings.Contains(sqlText, table) {
				scannedGlobalTables = append(scannedGlobalTables, table)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}

	err := svc.DeleteUserAsset(teamOwner, asset.ID)
	if err == nil || !strings.Contains(err.Error(), "团队画布") {
		t.Fatalf("DeleteUserAsset error = %v, want team canvas reference rejection", err)
	}
	if len(scannedGlobalTables) > 0 {
		t.Fatalf("global protected tables were scanned when ownedIDs was empty: %v", scannedGlobalTables)
	}
}

func TestCleanupDetachedResourcesEmptyCandidatesSkipsGlobalLookupsAndResetsCursor(t *testing.T) {
	svc, db, _ := newResourceDeletionTestService(t)
	if err := db.AutoMigrate(&model.OfficialAssetRecommendation{}, &model.DiscoverCanvas{}, &model.ArkPortraitAsset{}); err != nil {
		t.Fatal(err)
	}

	// Malformed recommendation row would fail any full-table scan.
	if err := db.Create(&model.OfficialAssetRecommendation{
		ID:           "rec-bad",
		SubmitterID:  "user-1",
		AssetID:      "asset-1",
		Status:       model.OfficialAssetRecommendationPending,
		SnapshotJSON: "{malformed-json",
	}).Error; err != nil {
		t.Fatal(err)
	}

	var scannedGlobalTables []string
	if err := db.Callback().Query().After("gorm:query").Register("test:watch_global_tables_worker", func(tx *gorm.DB) {
		if tx.Statement == nil {
			return
		}
		sqlText := tx.Statement.SQL.String()
		for _, table := range []string{"official_asset_recommendations", "discover_canvases", "ark_portrait_assets"} {
			if strings.Contains(sqlText, table) {
				scannedGlobalTables = append(scannedGlobalTables, table)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}

	svc.detachedCleanupAfterAt = time.Now().Add(-time.Hour)
	svc.detachedCleanupAfterID = "prev-cursor-id"
	svc.cleanupDetachedResourcesContext(context.Background())

	if len(scannedGlobalTables) > 0 {
		t.Fatalf("global protected tables were scanned with empty candidates: %v", scannedGlobalTables)
	}
	if !svc.detachedCleanupAfterAt.IsZero() || svc.detachedCleanupAfterID != "" {
		t.Fatalf("cursor was not reset after empty batch: afterAt=%v afterID=%q", svc.detachedCleanupAfterAt, svc.detachedCleanupAfterID)
	}
}

func TestFindDetachedCandidatesProtectsLinghuaWithoutDuplicateQuery(t *testing.T) {
	svc, db, _ := newResourceDeletionTestService(t)
	if err := db.AutoMigrate(&model.CommunityWork{}, &model.CreatorChallenge{}); err != nil {
		t.Fatal(err)
	}

	resProtected := model.Resource{
		ID: "res-community", UserID: "user-1", Kind: "video", Status: model.ResourceStatusReady,
		Provider: "local", ObjectKey: "res-community.mp4", MimeType: "video/mp4",
	}
	resDetached := model.Resource{
		ID: "res-detached", UserID: "user-1", Kind: "image", Status: model.ResourceStatusReady,
		Provider: "local", ObjectKey: "res-detached.png", MimeType: "image/png",
	}
	for _, r := range []model.Resource{resProtected, resDetached} {
		if err := db.Create(&r).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.CommunityWork{
		ID: "work-1", UserID: "user-1", Title: "作品", Status: model.CommunityWorkApproved,
		VideoResourceID: resProtected.ID,
	}).Error; err != nil {
		t.Fatal(err)
	}

	var communityQueries int
	if err := db.Callback().Query().After("gorm:query").Register("test:count_community_works", func(tx *gorm.DB) {
		if tx.Statement != nil && strings.Contains(tx.Statement.SQL.String(), "community_works") {
			communityQueries++
		}
	}); err != nil {
		t.Fatal(err)
	}

	detached, err := svc.findDetachedCandidatesWithGlobalProtected("user-1", []model.Resource{resProtected, resDetached}, map[string]struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	if len(detached) != 1 || detached[0].ID != resDetached.ID {
		t.Fatalf("detached = %+v, want only %s", detached, resDetached.ID)
	}
	if communityQueries != 1 {
		t.Fatalf("community_works queried %d times, want 1 (no redundant duplicate call)", communityQueries)
	}
}
