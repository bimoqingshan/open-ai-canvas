package app

import (
	"testing"
	"yingce/backend/internal/model"
)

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
