package app

import (
	"testing"

	"yingce/backend/internal/imagebilling"
	"yingce/backend/internal/model"
)

func TestExternalCLIModelSearchPreservesChannelVisibilityAndPricing(t *testing.T) {
	svc, db, _, _ := creationTestService(t)
	user, err := svc.repo.User("user")
	if err != nil {
		t.Fatal(err)
	}
	var duplicate model.ChannelModel
	if err := db.First(&duplicate, "id = ?", "cm").Error; err != nil {
		t.Fatal(err)
	}
	duplicate.ID, duplicate.ChannelID, duplicate.DisplayName = "second-id", "second", "同名模型"
	for _, row := range []any{
		&model.ModelChannel{ID: "second", Scope: model.ChannelScopeSystem, Name: "第二渠道", Enabled: true},
		&duplicate,
		&model.ChannelModelPriceTier{ID: "second-tier", ChannelModelID: "second-id", SelectorKey: "{}", SelectorJSON: "{}", BillingMode: "fixed_request", UnitPriceMicrocredits: 200, PriceConfigured: true, Enabled: true},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	all, err := svc.ExternalCLISearchModels(user, "text", "TEXT-TEST", "")
	if err != nil || all.Total != 2 {
		t.Fatalf("same-key channels must stay distinct: %+v, %v", all, err)
	}
	selected, err := svc.ExternalCLISearchModels(user, "text", "同名", "second")
	if err != nil || selected.Total != 1 || selected.Models[0].ID != "second-id" {
		t.Fatalf("unexpected model search results: %+v, %v", selected, err)
	}
	group, err := svc.repo.UserGroupByCode(model.DefaultUserGroupCode)
	if err != nil {
		t.Fatal(err)
	}
	admin := &model.User{ID: "admin", Role: model.UserRoleAdmin}
	if _, err := svc.UpdateUserGroup(admin, group.ID, UserGroupRequest{
		Name: "默认分组", ChannelIDs: []string{"second"}, RatioBasisPoints: 8_000, PointsPerUSD: 7 * CreditScale, PointsPerCNY: CreditScale,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ExternalCLIModel(user, "cm", "channel"); err == nil {
		t.Fatal("an exact ID must not expose a hidden channel")
	}
	detail, err := svc.ExternalCLIModel(user, "second-id", "second")
	if err != nil || len(detail.PriceTiers) != 1 || detail.PriceTiers[0].UnitPriceMicrocredits != 160 || detail.ChannelName != "" {
		t.Fatalf("model must use public group pricing and redacted channel names: %+v, %v", detail, err)
	}
}

func TestExternalCLIModelsIncludesPricingDetails(t *testing.T) {
	svc, db, _, _ := creationTestService(t)
	user := &model.User{ID: "pricing-user", Username: "pricing-user", DisplayName: "价格测试用户", Role: model.UserRoleUser, Status: model.UserStatusActive}
	if err := db.Create(user).Error; err != nil {
		t.Fatal(err)
	}

	imageProfile := DefaultModelCapabilityConfigForModel(string(model.ChannelInterfaceGeminiImage), "gemini-nano-banana-2.1")
	imageProfile.Image.Resolution = ImageResolutionConfig{Supported: true, Values: []string{"1k", "2k"}, Default: "1k"}
	videoProfile := DefaultModelCapabilityConfigForModel(string(model.ChannelInterfaceVolcengineArkVideo), "vid-ref")
	textProfile := DefaultModelCapabilityConfigForModel(string(model.ChannelInterfaceChatCompletion), "txt-token")

	records := []any{
		&model.ChannelModel{
			ID:                    "cm-img-single",
			ChannelID:             "channel",
			ModelKey:              "img-single",
			DisplayName:           "单档生图",
			Capability:            "image",
			Protocol:              model.ChannelInterfaceGeminiImage,
			CapabilityConfigJSON:  mustEncodeModelCapabilityConfig(t, imageProfile),
			PriceCurrency:         model.PriceCurrencyCredits,
			BillingMode:           "fixed_request",
			UnitPriceMicrocredits: 500_000,
			PriceConfigured:       true,
			Enabled:               true,
		},
		&model.ChannelModelPriceTier{
			ID:                    "tier-img-single",
			ChannelModelID:        "cm-img-single",
			SelectorKey:           "{}",
			SelectorJSON:          "{}",
			Resolution:            "*",
			BillingMode:           "fixed_request",
			UnitPriceMicrocredits: 500_000,
			PriceConfigured:       true,
			Enabled:               true,
		},
		&model.ChannelModel{
			ID:                   "cm-img-multi",
			ChannelID:            "channel",
			ModelKey:             "img-multi",
			DisplayName:          "多档生图",
			Capability:           "image",
			Protocol:             model.ChannelInterfaceGeminiImage,
			CapabilityConfigJSON: mustEncodeModelCapabilityConfig(t, imageProfile),
			PriceCurrency:        model.PriceCurrencyCredits,
			BillingMode:          "fixed_request",
			PriceConfigured:      true,
			Enabled:              true,
		},
		&model.ChannelModelPriceTier{
			ID:                    "tier-img-1k",
			ChannelModelID:        "cm-img-multi",
			SelectorKey:           `{"imageResolution":"1k"}`,
			SelectorJSON:          `{"imageResolution":"1k"}`,
			Resolution:            "1K",
			BillingMode:           "fixed_request",
			UnitPriceMicrocredits: 200_000,
			PriceConfigured:       true,
			Enabled:               true,
		},
		&model.ChannelModelPriceTier{
			ID:                    "tier-img-2k",
			ChannelModelID:        "cm-img-multi",
			SelectorKey:           `{"imageResolution":"2k"}`,
			SelectorJSON:          `{"imageResolution":"2k"}`,
			Resolution:            "2K",
			BillingMode:           "fixed_request",
			UnitPriceMicrocredits: 500_000,
			PriceConfigured:       true,
			Enabled:               true,
		},
		&model.ChannelModel{
			ID:                    "cm-vid-ref",
			ChannelID:             "channel",
			ModelKey:              "vid-ref",
			DisplayName:           "按秒视频",
			Capability:            "video",
			Protocol:              model.ChannelInterfaceVolcengineArkVideo,
			CapabilityConfigJSON:  mustEncodeModelCapabilityConfig(t, videoProfile),
			PriceCurrency:         model.PriceCurrencyCredits,
			BillingMode:           "per_second",
			ReferenceVideoBilling: true,
			PriceConfigured:       true,
			Enabled:               true,
		},
		&model.ChannelModelPriceTier{
			ID:                                  "tier-vid-ref",
			ChannelModelID:                      "cm-vid-ref",
			SelectorKey:                         "{}",
			SelectorJSON:                        "{}",
			Resolution:                          "1080p",
			BillingMode:                         "per_second",
			UnitPriceMicrocredits:               800_000,
			ReferenceVideoUnitPriceMicrocredits: 1_200_000,
			PriceConfigured:                     true,
			Enabled:                             true,
		},
		&model.ChannelModel{
			ID:                   "cm-txt-token",
			ChannelID:            "channel",
			ModelKey:             "txt-token",
			DisplayName:          "文本模型",
			Capability:           "text",
			Protocol:             model.ChannelInterfaceChatCompletion,
			CapabilityConfigJSON: mustEncodeModelCapabilityConfig(t, textProfile),
			PriceCurrency:        model.PriceCurrencyCredits,
			BillingMode:          "token",
			PriceConfigured:      true,
			Enabled:              true,
		},
		&model.ChannelModelPriceTier{
			ID:                           "tier-txt-token",
			ChannelModelID:               "cm-txt-token",
			SelectorKey:                  "{}",
			SelectorJSON:                 "{}",
			Resolution:                   "*",
			BillingMode:                  "token",
			InputTokenPriceMicrocredits:  1_000_000,
			OutputTokenPriceMicrocredits: 4_000_000,
			CachedTokenPriceMicrocredits: 250_000,
			TokenPriceRulesEnabled:       true,
			TokenPriceRules: []model.TokenPriceRule{{
				Enabled:                      true,
				Weekdays:                     []int{1, 2, 3, 4, 5},
				Start:                        "00:30",
				End:                          "08:30",
				InputTokenPriceMicrocredits:  500_000,
				OutputTokenPriceMicrocredits: 2_000_000,
			}},
			PriceConfigured: true,
			Enabled:         true,
		},
		&model.ChannelModel{
			ID:                   "cm-img-usage",
			ChannelID:            "channel",
			ModelKey:             "img-usage",
			DisplayName:          "按像素生图",
			Capability:           "image",
			Protocol:             model.ChannelInterfaceGeminiImage,
			CapabilityConfigJSON: mustEncodeModelCapabilityConfig(t, imageProfile),
			PriceCurrency:        model.PriceCurrencyCredits,
			BillingMode:          imagebilling.Mode,
			PriceConfigured:      true,
			Enabled:              true,
		},
		&model.ChannelModelPriceTier{
			ID:             "tier-img-usage",
			ChannelModelID: "cm-img-usage",
			SelectorKey:    "{}",
			SelectorJSON:   "{}",
			Resolution:     "*",
			BillingMode:    imagebilling.Mode,
			ImagePricing: &model.ImagePricing{
				InputPriceMicrocredits: 50_000,
				FreeInputImages:        1,
				OutputTiers: []model.ImagePriceTier{
					{MaxPixels: 1_048_576, UnitPriceMicrocredits: 100_000},
					{MaxPixels: 0, UnitPriceMicrocredits: 400_000},
				},
			},
			PriceConfigured: true,
			Enabled:         true,
		},
	}
	for _, record := range records {
		if err := db.Create(record).Error; err != nil {
			t.Fatal(err)
		}
	}

	resp, err := svc.ExternalCLIModels(user, "")
	if err != nil {
		t.Fatalf("ExternalCLIModels failed: %v", err)
	}
	if resp.PricingUnit != "credits" || resp.PricingScale != CreditScale || resp.PricingGuidance == "" {
		t.Fatalf("unexpected pricing metadata: unit=%q scale=%d guidance=%q", resp.PricingUnit, resp.PricingScale, resp.PricingGuidance)
	}

	byKey := make(map[string]ExternalCLIModelItem, len(resp.Models))
	for _, item := range resp.Models {
		byKey[item.ModelKey] = item
	}

	single := byKey["img-single"]
	if single.PriceLabel != "0.5 积分/次" {
		t.Fatalf("img-single priceLabel = %q, want %q", single.PriceLabel, "0.5 积分/次")
	}
	if single.DisplayPrice == nil || *single.DisplayPrice != 500_000 || single.DisplayPriceCredits != "0.5" {
		t.Fatalf("img-single displayPrice = %v (%q), want 500000 (0.5)", single.DisplayPrice, single.DisplayPriceCredits)
	}
	if len(single.PriceTiers) != 1 || single.PriceTiers[0].UnitPriceCredits != "0.5" {
		t.Fatalf("img-single priceTiers = %+v", single.PriceTiers)
	}

	multi := byKey["img-multi"]
	if multi.PriceLabel != "0.2-0.5 积分/次" {
		t.Fatalf("img-multi priceLabel = %q, want %q", multi.PriceLabel, "0.2-0.5 积分/次")
	}
	if len(multi.PriceTiers) != 2 {
		t.Fatalf("img-multi priceTiers len = %d, want 2", len(multi.PriceTiers))
	}

	vid := byKey["vid-ref"]
	if vid.PriceLabel != "0.8 积分/秒（带参考视频 1.2 积分/秒）" {
		t.Fatalf("vid-ref priceLabel = %q, want %q", vid.PriceLabel, "0.8 积分/秒（带参考视频 1.2 积分/秒）")
	}
	if !vid.ReferenceVideoBilling || len(vid.PriceTiers) != 1 || vid.PriceTiers[0].ReferenceVideoUnitPriceCredits != "1.2" {
		t.Fatalf("vid-ref pricing mismatch: %+v", vid)
	}

	txt := byKey["txt-token"]
	if txt.PriceLabel != "输入 0.5-1 / 输出 2-4 积分/百万 Token（含分时/上下文规则）" {
		t.Fatalf("txt-token priceLabel = %q", txt.PriceLabel)
	}
	if len(txt.PriceTiers) != 1 || txt.PriceTiers[0].InputTokenPriceCredits != "1" || txt.PriceTiers[0].OutputTokenPriceCredits != "4" || txt.PriceTiers[0].CachedTokenPriceCredits != "0.25" || len(txt.PriceTiers[0].TokenPriceRules) != 1 {
		t.Fatalf("txt-token priceTiers = %+v", txt.PriceTiers)
	}

	usage := byKey["img-usage"]
	if usage.PriceLabel != "按图片用量计费（输入 0.05 积分/张，前 1 张免费，输出 0.1-0.4 积分/张）" {
		t.Fatalf("img-usage priceLabel = %q", usage.PriceLabel)
	}
	if len(usage.PriceTiers) != 1 || usage.PriceTiers[0].ImagePricing == nil || len(usage.PriceTiers[0].ImagePricing.OutputTiers) != 2 {
		t.Fatalf("img-usage priceTiers = %+v", usage.PriceTiers)
	}
}

func TestExternalCLIHydrateMediaInputSanitizationAndCanvasMetadata(t *testing.T) {
	svc, db, _, _ := creationTestService(t)
	user := &model.User{ID: "cli-media-user", Username: "cli-media-user", Role: model.UserRoleUser, Status: model.UserStatusActive}
	if err := db.Create(user).Error; err != nil {
		t.Fatal(err)
	}
	readyImg := model.Resource{ID: "res-ready-img", UserID: user.ID, Kind: "image", Status: model.ResourceStatusReady, Provider: "local", ObjectKey: "u/a.png", MimeType: "image/png"}
	pendingImg := model.Resource{ID: "res-pending-img", UserID: user.ID, Kind: "image", Status: model.ResourceStatusPending, Provider: "local", ObjectKey: "u/p.png", MimeType: "image/png"}
	readyVid := model.Resource{ID: "res-ready-vid", UserID: user.ID, Kind: "video", Status: model.ResourceStatusReady, Provider: "local", ObjectKey: "u/v.mp4", MimeType: "video/mp4"}
	if err := db.Create([]model.Resource{readyImg, pendingImg, readyVid}).Error; err != nil {
		t.Fatal(err)
	}

	// 1. hydrateExternalCLIMedia sets resource:<id> StorageKey and validates ready + kind.
	media, err := svc.hydrateExternalCLIMedia(user.ID, []string{readyImg.ID}, "image")
	if err != nil {
		t.Fatalf("hydrateExternalCLIMedia(ready image) error = %v", err)
	}
	if len(media) != 1 || media[0].StorageKey != "resource:"+readyImg.ID {
		t.Fatalf("media = %#v, want StorageKey=resource:%s", media, readyImg.ID)
	}
	if _, err := svc.hydrateExternalCLIMedia(user.ID, []string{pendingImg.ID}, "image"); err == nil {
		t.Fatal("expected pending resource to be rejected")
	}
	if _, err := svc.hydrateExternalCLIMedia(user.ID, []string{readyVid.ID}, "image"); err == nil {
		t.Fatal("expected mismatched resource kind to be rejected")
	}

	project, err := svc.ExternalCLICreateCanvas(user, ExternalCLICreateCanvasRequest{Title: "绑定媒体"})
	if err != nil {
		t.Fatal(err)
	}
	added, err := svc.ExternalCLIAddCanvasNode(user, project.CanvasID, ExternalCLICanvasNodeInput{Type: "image", ResourceID: readyImg.ID})
	if err != nil {
		t.Fatal(err)
	}
	meta := added.Node["metadata"].(map[string]any)
	if meta["storageKey"] != "resource:"+readyImg.ID || meta["resourceId"] != readyImg.ID || stringValue(meta["assetId"]) == "" {
		t.Fatalf("meta = %#v, want storageKey=resource:%s", meta, readyImg.ID)
	}

	// 3. ExternalCLIGenerate rejects disallowed bypass keys in raw req.Input.
	imgProf := DefaultModelCapabilityConfigForModel(string(model.ChannelInterfaceGeminiImage), "img-test")
	cm := model.ChannelModel{ID: "cm-cli-gen", ChannelID: "channel", ModelKey: "img-test", Capability: "image", Protocol: model.ChannelInterfaceGeminiImage, CapabilityConfigJSON: mustEncodeModelCapabilityConfig(t, imgProf), PriceCurrency: model.PriceCurrencyCredits, BillingMode: "fixed_request", UnitPriceMicrocredits: 100_000, PriceConfigured: true, Enabled: true}
	tier := model.ChannelModelPriceTier{ID: "tier-cli-gen", ChannelModelID: cm.ID, SelectorKey: "{}", SelectorJSON: "{}", Resolution: "*", BillingMode: "fixed_request", UnitPriceMicrocredits: 100_000, PriceConfigured: true, Enabled: true}
	if err := db.Create(&cm).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&tier).Error; err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"metadata", "referenceImages", "mask", "referenceAudio", "referenceVideo", "firstFrame", "lastFrame", "startFrame", "endFrame", "sourceImage", "sourceVideo", "sourceAudio", "inputImage", "inputVideo", "inputAudio"} {
		_, err := svc.ExternalCLIGenerate(user, ExternalCLIGenerateRequest{
			Type:   "image",
			Prompt: "test",
			Model:  "img-test",
			Input:  map[string]any{key: "injected"},
		})
		if err == nil {
			t.Fatalf("expected raw input key %q to be rejected", key)
		}
	}
}
