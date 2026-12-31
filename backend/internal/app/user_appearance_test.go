package app

import (
	"errors"
	"strings"
	"testing"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

func TestUserAppearanceImageOwnershipAndRelease(t *testing.T) {
	svc, db, _, actor := newAppearanceTestService(t)
	other := &model.User{ID: "other", Username: "other", Role: model.UserRoleUser, Status: model.UserStatusActive}
	if err := db.Create(other).Error; err != nil {
		t.Fatal(err)
	}
	img := model.Resource{ID: "avatar-image", UserID: actor.ID, Kind: "image", MimeType: "image/png", Size: 10 << 20, Status: model.ResourceStatusReady}
	if err := db.Create(&img).Error; err != nil {
		t.Fatal(err)
	}
	patch := UserAppearancePatch{AssistantAvatar: &PersonalAvatarPreference{Choice: "custom", CustomAvatar: &PersonalAvatarAsset{Type: "image", ResourceID: img.ID}}}
	if _, err := svc.PatchUserAppearance(other, patch); err == nil {
		t.Fatal("other account attached private image")
	}
	if _, err := svc.PatchUserAppearance(actor, patch); err != nil {
		t.Fatal(err)
	}
	found, err := svc.UserAppearance(actor)
	if err != nil || found.AssistantAvatar == nil || found.AssistantAvatar.CustomAvatar.ResourceID != img.ID {
		t.Fatalf("saved: %+v %v", found, err)
	}
	if found, err := svc.UserAppearance(other); err != nil || found.AssistantAvatar != nil {
		t.Fatalf("wrong account: %+v %v", found, err)
	}
	refs, err := svc.repo.ResourceReferenceSnapshot(actor.ID, "", []string{img.ID})
	if err != nil || len(refs.Direct) != 1 || refs.Direct[0].ResourceID != img.ID || refs.Direct[0].Title != "助手形象" {
		t.Fatalf("missing avatar reference: %+v %v", refs.Direct, err)
	}
	if err := svc.repo.DeleteDetachedResources([]model.Resource{img}, nil); !errors.Is(err, repository.ErrResourceCleanupStillReferenced) {
		t.Fatalf("image deleted: %v", err)
	}
	if _, err := svc.PatchUserAppearance(actor, UserAppearancePatch{AssistantAvatar: &PersonalAvatarPreference{Choice: "site"}}); err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.DeleteDetachedResources([]model.Resource{img}, nil); err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.SaveUserAppearance(&model.UserAppearance{UserID: actor.ID, AssistantResourceID: img.ID}); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("missing image linked: %v", err)
	}
}

func TestUserAppearanceRejectsInvalidImages(t *testing.T) {
	svc, db, _, actor := newAppearanceTestService(t)
	for _, item := range []model.Resource{
		{ID: "large", Kind: "image", MimeType: "image/png", Size: 10<<20 + 1, Status: model.ResourceStatusReady},
		{ID: "pending", Kind: "image", MimeType: "image/webp", Size: 8, Status: model.ResourceStatusPending},
		{ID: "svg", Kind: "image", MimeType: "image/svg+xml", Size: 10, Status: model.ResourceStatusReady},
		{ID: "mismatch", Kind: "file", MimeType: "image/jpeg", Size: 10, Status: model.ResourceStatusReady},
	} {
		item.UserID = actor.ID
		if err := db.Create(&item).Error; err != nil {
			t.Fatal(err)
		}
		avatar := PersonalAvatarPreference{Choice: "custom", CustomAvatar: &PersonalAvatarAsset{Type: "image", ResourceID: item.ID}}
		if _, err := svc.PatchUserAppearance(actor, UserAppearancePatch{AssistantAvatar: &avatar}); err == nil {
			t.Fatalf("invalid image %s", item.ID)
		}
	}
}

func TestUserAppearanceBlocksAssetPurge(t *testing.T) {
	svc, db, _ := newResourceDeletionTestService(t)
	res := model.Resource{ID: "avatar-media", UserID: "user-1", Kind: "image", Provider: "local", ObjectKey: "avatar.png", Status: model.ResourceStatusReady}
	asset := model.Asset{ID: "avatar-asset", UserID: res.UserID, Title: "助手图片", Status: model.AssetVersionStatusConfirmed, PayloadJSON: `{"storageKey":"resource:avatar-media"}`}
	for _, item := range []any{&res, &asset, &model.UserAppearance{UserID: res.UserID, AssistantResourceID: res.ID}} {
		if err := db.Create(item).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.PurgeUserAsset(res.UserID, asset.ID); err == nil || !strings.Contains(err.Error(), "助手形象") {
		t.Fatalf("unexpected purge response: %v", err)
	}
	if err := svc.repo.DeleteAssetsAndResources(res.UserID, []string{asset.ID}, []string{res.ID}, nil, true); !errors.Is(err, repository.ErrSiteResourceReferenced) {
		t.Fatalf("deleted during concurrent avatar attachment: %v", err)
	}
}
