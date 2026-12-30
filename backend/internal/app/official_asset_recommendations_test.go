package app

import (
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"
	"yingce/backend/internal/database"
	"yingce/backend/internal/model"
)

func TestOfficialAssetRecommendationRejectsStaleWrites(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		svc, db, _ := newResourceDeletionTestService(t)
		testOfficialRecommendationStaleWrites(t, svc, db)
	})
	t.Run("postgres", func(t *testing.T) {
		svc, db := newProjectNameConflictPostgresService(t)
		conn, err := db.DB()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if err := database.MigrateSchema(db); err != nil {
			t.Fatal(err)
		}
		testOfficialRecommendationStaleWrites(t, svc, db)
	})
}

func testOfficialRecommendationStaleWrites(t *testing.T, svc *Service, db *gorm.DB) {
	t.Helper()
	owner := &model.User{ID: "submitter", Username: "submitter", Role: model.UserRoleUser, Status: model.UserStatusActive}
	admin := &model.User{ID: "reviewer", Username: "reviewer", Role: model.UserRoleAdmin, Status: model.UserStatusActive}
	resource := &model.Resource{ID: "res-recommend", UserID: owner.ID, Kind: "image", Status: model.ResourceStatusReady, Provider: "local", ObjectKey: "shared.png", Size: 128}
	asset := &model.Asset{ID: "asset-1", UserID: owner.ID, Kind: "image", Title: "封面", Status: model.AssetVersionStatusConfirmed, PayloadJSON: `{"data":{"storageKey":"resource:res-recommend"}}`}
	for _, row := range []any{owner, admin, resource, asset} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	rec, err := svc.CreateOfficialAssetRecommendation(owner, asset.ID, "", officialRecommendationConsentVersion)
	if err != nil {
		t.Fatal(err)
	}
	// 在服务读完记录后、写入前提交另一份审核，稳定覆盖同状态修改与重新提交的竞争。
	var competing model.OfficialAssetRecommendationStatus
	if err := db.Callback().Query().After("gorm:query").Register("test:competing_reviewer", func(tx *gorm.DB) {
		row, ok := tx.Statement.Dest.(*model.OfficialAssetRecommendation)
		if !ok || row.ID != rec.ID || competing == "" {
			return
		}
		status := competing
		competing = ""
		if err := db.Model(&model.OfficialAssetRecommendation{}).Where("id = ?", row.ID).
			Updates(map[string]any{"status": status, "reviewer_note": "最新意见", "updated_at": row.UpdatedAt.Add(time.Microsecond)}).Error; err != nil {
			t.Fatal(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		action string
		status model.OfficialAssetRecommendationStatus
	}{
		{"approve", model.OfficialAssetRecommendationChangesRequested},
		{"reject", model.OfficialAssetRecommendationPending},
		{"changes_requested", model.OfficialAssetRecommendationChangesRequested},
		{"resubmit", model.OfficialAssetRecommendationChangesRequested},
	} {
		competing = tc.status
		if tc.action == "resubmit" {
			_, err = svc.ResubmitOfficialAssetRecommendation(owner, rec.ID, "更新说明", officialRecommendationConsentVersion)
		} else {
			_, err = svc.ReviewOfficialAssetRecommendation(admin, rec.ID, tc.action, "过期意见", nil)
		}
		var conflict *AppError
		if !errors.As(err, &conflict) || conflict.Status != 409 {
			t.Fatalf("%s should conflict: %v", tc.action, err)
		}
		current, err := svc.repo.OfficialAssetRecommendationByID(rec.ID)
		if err != nil || current.Status != tc.status || current.ReviewerNote != "最新意见" {
			t.Fatalf("competing review changed: %+v, %v", current, err)
		}
	}
	for _, row := range []any{&model.OfficialAsset{}, &model.OfficialAssetResource{}} {
		var count int64
		if err := db.Model(row).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("stale approval left %d %T rows: %v", count, row, err)
		}
	}
	if _, err := svc.ResubmitOfficialAssetRecommendation(owner, rec.ID, "更新说明", officialRecommendationConsentVersion); err != nil {
		t.Fatal(err)
	}
	approved, err := svc.ReviewOfficialAssetRecommendation(admin, rec.ID, "approve", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.First(&model.OfficialAssetResource{}, "official_asset_id = ? AND resource_id = ?", approved.OfficialAssetID, resource.ID).Error; err != nil {
		t.Fatal(err)
	}
}

func TestRecommendationRequiresConsent(t *testing.T) {
	svc := &Service{}
	user := &model.User{}
	if _, err := svc.CreateOfficialAssetRecommendation(user, "asset", "", ""); err == nil {
		t.Fatal("recommendation without consent must fail")
	}
	if _, err := svc.ResubmitOfficialAssetRecommendation(user, "id", "", "unknown"); err == nil {
		t.Fatal("resubmission with unknown consent must fail")
	}
}

func TestPayloadResourceID(t *testing.T) {
	tests := []struct {
		name string
		json string
		want string
	}{
		{name: "file url", json: `{"coverUrl":"/api/resources/res_image/file"}`, want: "res_image"},
		{name: "storage key", json: `{"data":{"storageKey":"resource:res_video"}}`, want: "res_video"},
		{name: "video before cover", json: `{"coverUrl":"/api/resources/res_cover/file","data":{"url":"/api/resources/res_video/file","storageKey":"resource:res_video"}}`, want: "res_video"},
		{name: "nested data url", json: `{"items":[{"dataUrl":"/api/resources/res_audio/file?download=1"}]}`, want: "res_audio"},
		{name: "malformed", json: `{`, want: ""},
		{name: "invalid resource", json: `{"dataUrl":"https://example.com/image.png"}`, want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := (&Service{}).payloadResourceID(tt.json); got != tt.want {
				t.Fatalf("payloadResourceID() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRecommendationRejectsForeignResourceIDOR(t *testing.T) {
	svc, db, _ := newResourceDeletionTestService(t)
	victim := &model.User{ID: "victim-oar", Username: "victim-oar", Role: model.UserRoleUser, Status: model.UserStatusActive}
	attacker := &model.User{ID: "attacker-oar", Username: "attacker-oar", Role: model.UserRoleUser, Status: model.UserStatusActive}
	for _, u := range []*model.User{victim, attacker} {
		if err := db.Create(u).Error; err != nil {
			t.Fatal(err)
		}
	}
	victimRes := &model.Resource{
		ID: "res-victim-oar", UserID: victim.ID, Kind: "image", Status: model.ResourceStatusReady,
		Provider: "local", ObjectKey: "users/victim/secret.png", Size: 128,
	}
	if err := db.Create(victimRes).Error; err != nil {
		t.Fatal(err)
	}
	attackerAsset := &model.Asset{
		ID: "asset-attacker-oar", UserID: attacker.ID, Kind: "image", Title: "stolen",
		Status: model.AssetVersionStatusConfirmed, PayloadJSON: `{"data":{"resourceId":"res-victim-oar"}}`,
	}
	if err := db.Create(attackerAsset).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.recommendationResourceID(attackerAsset); err == nil {
		t.Fatal("recommendationResourceID must reject resource owned by another user")
	}
	if _, err := svc.CreateOfficialAssetRecommendation(attacker, attackerAsset.ID, "note", officialRecommendationConsentVersion); err == nil {
		t.Fatal("CreateOfficialAssetRecommendation must reject asset referencing foreign resource")
	}
}
