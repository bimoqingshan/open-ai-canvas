package app

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestMalformedPriceTierCannotBecomeWildcard(t *testing.T) {
	tier := model.ChannelModelPriceTier{ID: "bad", ChannelModelID: "image", Enabled: true, PriceConfigured: true, SelectorJSON: `{"quality":"2k"`}
	cm := model.ChannelModel{ID: "image", PriceConfigured: true, Capability: "image", PriceTiers: []model.ChannelModelPriceTier{tier}}
	intent := ModelRequestIntent{Capability: "image", Options: map[string]any{"quality": "1.5k"}}
	if found := channelModelPriceTierForIntent(cm, intent); found != nil || channelModelHasCompatiblePriceTier(cm, intent) {
		t.Fatalf("malformed price tier available for routing: %+v", found)
	}
	svc := &Service{}
	if found, err := svc.channelModelPriceTierForBilling(cm, tier.ID, cm.Capability, intent); err == nil || found != nil {
		t.Fatalf("explicit billing tier = %+v, %v", found, err)
	}
	cm.PriceTiers = append(cm.PriceTiers, model.ChannelModelPriceTier{ID: "good", Enabled: true, PriceConfigured: true, SelectorJSON: `{"quality":"2k"}`})
	if found := channelModelPriceTierForIntent(cm, intent); found == nil || found.ID != "good" {
		t.Fatalf("1.5k adjacent tier = %+v", found)
	}
	cached := cachedLogicalModel{
		Model:  model.LogicalModel{PricePolicy: "channel"},
		Routes: []cachedLogicalRoute{{Route: model.LogicalModelRoute{Enabled: true, Weight: 1}, ChannelModel: cm}},
	}
	if tiers := publicLogicalModelPriceTiers(cached); len(tiers) != 1 || tiers[0].Selector["resolution"] != "2k" {
		t.Fatalf("public tiers = %+v", tiers)
	}
	db := newSQLiteTestDB(t)
	if err := db.AutoMigrate(&model.ChannelModel{}, &model.ChannelModelPriceTier{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&cm).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&tier).Error; err != nil {
		t.Fatal(err)
	}
	repo := repository.New(db)
	if err := repo.PopulateChannelModelPriceTier(&cm); err == nil || !strings.Contains(err.Error(), tier.ID) {
		t.Fatalf("load malformed pricing = %v", err)
	}
	if _, err := repo.ChannelModelsForBatchUpdate([]string{cm.ID}); err == nil || !strings.Contains(err.Error(), tier.ID) {
		t.Fatalf("batch edit malformed pricing = %v", err)
	}
}

func TestImageSpecificationQuoteAgreesWithTaskBilling(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.SystemSetting{}, &model.ChannelModel{}, &model.ChannelModelPriceTier{}); err != nil {
		t.Fatal(err)
	}
	ensureTestUsers(t, db, "user-1", "user")
	channelModel := model.ChannelModel{
		ID: "image-channel-model", ChannelID: "image-channel", ModelKey: "image-model", Capability: "image",
		Protocol: model.ChannelInterfaceOpenAIImage, Enabled: true, PriceConfigured: true,
	}
	for operationIndex, operation := range []string{"text_to_image", "image_to_image"} {
		for index, quality := range []string{"1k", "2k", "4k"} {
			selector := fmt.Sprintf(`{"operation":%q,"quality":%q}`, operation, quality)
			channelModel.PriceTiers = append(channelModel.PriceTiers, model.ChannelModelPriceTier{
				ID: operation + "-" + quality, ChannelModelID: channelModel.ID, SelectorKey: selector, SelectorJSON: selector,
				Resolution: "*", BillingMode: "fixed_request", UnitPriceMicrocredits: int64(index+1+operationIndex*3) * 1_000_000,
				Enabled: true, PriceConfigured: true,
			})
		}
	}
	if err := db.Create(&channelModel).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&channelModel.PriceTiers).Error; err != nil {
		t.Fatal(err)
	}
	spec := CapabilitySpec{Version: 1, Capability: "image", Inputs: map[string]InputConstraint{"image": {Max: 9}}, Options: map[string]OptionConstraint{"quality": {Values: []any{"1k", "2k", "4k"}}}}
	cached := cachedLogicalModel{
		Model:       model.LogicalModel{ID: "logical-image", PricePolicy: "channel", Capability: "image"},
		ProductSpec: spec, Defaults: map[string]any{"quality": "2k"},
		Routes: []cachedLogicalRoute{{Route: model.LogicalModelRoute{ID: "image-route", Enabled: true, Weight: 1}, CapabilitySpec: spec, ChannelModel: channelModel}},
	}
	svc := &Service{repo: repository.New(db), routeCatalogTTL: time.Hour}
	userID := testGroupUserID(svc)
	if _, err := svc.userGroupAccess(userID); err != nil {
		t.Fatal(err)
	}
	svc.routeCatalog = &routeCatalogSnapshot{LoadedAt: time.Now(), CatalogVersion: svc.currentRouteCatalogVersion(), Models: map[string]cachedLogicalModel{"logical-image": cached}}
	for _, tier := range channelModel.PriceTiers {
		selector, err := model.DecodeSKUSelector(tier.SelectorJSON)
		if err != nil {
			t.Fatal(err)
		}
		imageCount := 0
		if selector["operation"] == "image_to_image" {
			imageCount = 1
		}
		input := map[string]any{"mode": "image", "referenceImages": make([]any, imageCount), "config": map[string]any{
			"channelId": channelModel.ChannelID, "model": channelModel.ModelKey, "quality": strings.ToUpper(selector["quality"]),
		}}
		intent := ModelRequestIntentFromTaskInput(input, "canvas_image", "image")
		quote, err := svc.QuoteLogicalModel(testGroupUserID(svc), "logical-image", intent)
		if err != nil {
			t.Fatalf("quote %s: %v", tier.ID, err)
		}
		order, err := svc.taskBillingOrder("user", &model.Task{ID: "task", Type: "canvas_image", Operation: "image"}, input)
		if err != nil {
			t.Fatalf("billing %s: %v", tier.ID, err)
		}
		if quote.AmountMicrocredits != tier.UnitPriceMicrocredits || order.AmountMicrocredits != quote.AmountMicrocredits || order.PriceTierID != tier.ID {
			t.Fatalf("tier %s: quote=%#v order=%#v", tier.ID, quote, order)
		}
	}
	quote, err := svc.QuoteLogicalModel(testGroupUserID(svc), "logical-image", ModelRequestIntent{Capability: "image"})
	if err != nil || quote.AmountMicrocredits != 2_000_000 {
		t.Fatalf("default resolution quote=%#v error=%v", quote, err)
	}
	if _, err := svc.QuoteLogicalModel(testGroupUserID(svc), "logical-image", ModelRequestIntent{Capability: "image", Options: map[string]any{"quality": "8k"}}); err == nil {
		t.Fatal("unconfigured resolution must not be quoted")
	}
}

func TestTaskBillingOrderMatchesSystemImagePriceTierFromRequestedSpec(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+newID()+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.SystemSetting{}, &model.ChannelModel{}, &model.ChannelModelPriceTier{}); err != nil {
		t.Fatal(err)
	}
	ensureTestUsers(t, db, "user-1", "user")
	channelModel := model.ChannelModel{
		ID: "channel-model-1", ChannelID: "channel-1", ModelKey: "gpt-image-2", ProviderModelKey: "gpt-image-2",
		Capability: "image", Protocol: model.ChannelInterfaceOpenAIImage, BillingMode: "fixed_request",
		PriceConfigured: true, Enabled: true, PriceVersion: 1,
	}
	if err := db.Create(&channelModel).Error; err != nil {
		t.Fatal(err)
	}
	tier := model.ChannelModelPriceTier{
		ID: "tier-2k", ChannelModelID: channelModel.ID, SelectorKey: `{"quality":"2k"}`, SelectorJSON: `{"quality":"2k"}`,
		Resolution: "*", ProviderModelKey: channelModel.ProviderModelKey, BillingMode: "fixed_request",
		UnitPriceMicrocredits: 4_000_000, PriceConfigured: true, Enabled: true, PriceVersion: 1,
	}
	if err := db.Create(&tier).Error; err != nil {
		t.Fatal(err)
	}

	svc := New(repository.New(db), t.TempDir())
	order, err := svc.taskBillingOrder("user-1", &model.Task{ID: "task-1", Type: "canvas_image", Operation: "image"}, map[string]any{
		"mode": "image",
		"config": map[string]any{
			"channelId": "channel-1",
			"model":     "gpt-image-2",
			"quality":   "2K",
			"size":      "*",
		},
	})
	if err != nil {
		t.Fatalf("taskBillingOrder() error = %v", err)
	}
	if order == nil || order.PriceTierID != tier.ID || order.AmountMicrocredits != tier.UnitPriceMicrocredits {
		t.Fatalf("taskBillingOrder() = %#v, want tier %s", order, tier.ID)
	}
}
