package app

import (
	"errors"
	"testing"

	"yingce/backend/internal/model"
)

func TestOfficialAssetResourceOwnership(t *testing.T) {
	svc, db, _ := newResourceDeletionTestService(t)
	admin := &model.User{ID: "admin", Role: model.UserRoleAdmin}
	for _, row := range []any{
		&model.StorageLocation{ID: "platform-store", Scope: "platform", Provider: "aliyun", LocationDigest: "platform", Active: true},
		&model.StorageLocation{ID: "user-store", Scope: "user", OwnerID: "other", Provider: "aliyun", LocationDigest: "user", Active: true},
		&model.Resource{ID: "admin-cover", UserID: admin.ID, Kind: "image", Status: model.ResourceStatusReady, Provider: "local"},
		&model.Resource{ID: "admin-audio", UserID: admin.ID, Kind: "audio", Status: model.ResourceStatusReady, Provider: "local"},
		&model.Resource{ID: "private-local", UserID: "other", Kind: "image", Status: model.ResourceStatusReady, Provider: "local"},
		&model.Resource{ID: "private-cloud", UserID: "other", Kind: "image", Status: model.ResourceStatusReady, Provider: "aliyun", StorageSettingID: "user-store"},
		&model.Resource{ID: "private-platform", UserID: "other", Kind: "image", Status: model.ResourceStatusReady, Provider: "aliyun", StorageSettingID: "platform-store"},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	detail, err := svc.CreateOfficialAsset(admin, CreateOfficialAssetRequest{ResourceID: "admin-cover", Title: "角色卡", MediaType: "entity"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"private-local", "private-cloud", "private-platform"} {
		t.Run(id, func(t *testing.T) {
			_, err := svc.CreateOfficialAsset(admin, CreateOfficialAssetRequest{ResourceID: id, Title: "新素材", MediaType: "image"})
			var appErr *AppError
			if !errors.As(err, &appErr) || appErr.Status != 400 {
				t.Fatalf("create with private resource: %v", err)
			}
			title := "不应保存"
			_, err = svc.UpdateOfficialAsset(admin, detail.ID, UpdateOfficialAssetRequest{ResourceID: &id, Title: &title})
			if !errors.As(err, &appErr) || appErr.Status != 400 {
				t.Fatalf("replace with private resource: %v", err)
			}
		})
	}
	for _, row := range []any{&model.OfficialAsset{}, &model.OfficialAssetResource{}} {
		var count int64
		if err := db.Model(row).Where("resource_id <> ?", detail.ResourceID).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("rejected write left %d unexpected %T rows: %v", count, row, err)
		}
	}
	got, err := svc.AdminOfficialAssetDetail(admin, detail.ID)
	if err != nil || got.ResourceID != "admin-cover" || got.Title != detail.Title {
		t.Fatalf("rejected replacement changed the draft: %+v, %v", got, err)
	}
	audio, kind := "admin-audio", "audio"
	got, err = svc.UpdateOfficialAsset(admin, detail.ID, UpdateOfficialAssetRequest{ResourceID: &audio, MediaType: &kind})
	if err != nil || got.ResourceID != audio || got.MediaType != kind {
		t.Fatalf("replace with own audio: %+v, %v", got, err)
	}
}

func TestOfficialAssetRecommendationResourceReuse(t *testing.T) {
	svc, db, _ := newResourceDeletionTestService(t)
	owner := &model.User{ID: "owner", Username: "owner", Role: model.UserRoleUser, Status: model.UserStatusActive}
	admin := &model.User{ID: "reviewer", Username: "reviewer", Role: model.UserRoleAdmin, Status: model.UserStatusActive}
	resource := &model.Resource{ID: "recommended", UserID: owner.ID, Kind: "image", Status: model.ResourceStatusReady, Provider: "local", ObjectKey: "cover.png"}
	asset := &model.Asset{ID: "source", UserID: owner.ID, Kind: "image", Title: "封面", Status: model.AssetVersionStatusConfirmed, PayloadJSON: `{"data":{"storageKey":"resource:recommended"}}`}
	for _, row := range []any{owner, admin, resource, asset} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	rec, err := svc.CreateOfficialAssetRecommendation(owner, asset.ID, "", officialRecommendationConsentVersion)
	if err != nil {
		t.Fatal(err)
	}
	approved, err := svc.ReviewOfficialAssetRecommendation(admin, rec.ID, "approve", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	req := CreateOfficialAssetRequest{ResourceID: resource.ID, Title: "复用已发布封面", MediaType: "image"}
	if _, err := svc.CreateOfficialAsset(admin, req); err != nil {
		t.Fatalf("reuse published resource: %v", err)
	}
	if err := svc.UnpublishOfficialAsset(admin, approved.OfficialAssetID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateOfficialAsset(admin, req); err == nil {
		t.Fatal("draft and unpublished records must not authorize new references")
	}
	id, title := " "+resource.ID+" ", "修改标题"
	got, err := svc.UpdateOfficialAsset(admin, approved.OfficialAssetID, UpdateOfficialAssetRequest{ResourceID: &id, Title: &title, MediaType: &asset.Kind})
	if err != nil || got.Title != title || got.ResourceID != resource.ID {
		t.Fatalf("edit unchanged recommendation resource: %+v, %v", got, err)
	}
	wrongKind := "audio"
	if _, err := svc.UpdateOfficialAsset(admin, got.ID, UpdateOfficialAssetRequest{ResourceID: &id, MediaType: &wrongKind}); err == nil {
		t.Fatal("same resource ID must still enforce media type")
	}
}
