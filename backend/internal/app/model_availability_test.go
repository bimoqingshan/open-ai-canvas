package app

import (
	"math"
	"testing"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestPublicModelAvailabilityUsesCreateAttemptsAndFixedSevenDayTrend(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.ApiCallLog{}); err != nil {
		t.Fatal(err)
	}
	svc := &Service{repo: repository.New(db)}
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	logs := make([]model.ApiCallLog, 0, 20)
	for index := 0; index < 12; index++ {
		status := model.ApiCallStatusSucceeded
		if index >= 9 {
			status = model.ApiCallStatusFailed
		}
		logs = append(logs, model.ApiCallLog{
			ID:          "ready-" + string(rune('a'+index)),
			UserID:      "user-1",
			ChannelID:   "channel-1",
			Model:       "model-a",
			RequestKind: "create",
			Status:      status,
			CreatedAt:   now.Add(-time.Duration(index+1) * time.Hour),
		})
	}
	logs = append(logs,
		model.ApiCallLog{ID: "insufficient-1", UserID: "user-1", ChannelID: "channel-1", Model: "model-b", RequestKind: "create", Status: model.ApiCallStatusSucceeded, CreatedAt: now.Add(-2 * time.Hour)},
		model.ApiCallLog{ID: "insufficient-2", UserID: "user-1", ChannelID: "channel-1", Model: "model-b", RequestKind: "create", Status: model.ApiCallStatusFailed, CreatedAt: now.Add(-3 * time.Hour)},
		model.ApiCallLog{ID: "poll-only", UserID: "user-1", ChannelID: "channel-1", Model: "model-a", RequestKind: "poll", Status: model.ApiCallStatusFailed, CreatedAt: now.Add(-30 * time.Minute)},
		model.ApiCallLog{ID: "download-only", UserID: "user-1", ChannelID: "channel-1", Model: "model-a", RequestKind: "download", Status: model.ApiCallStatusFailed, CreatedAt: now.Add(-20 * time.Minute)},
	)
	if err := db.Create(&logs).Error; err != nil {
		t.Fatal(err)
	}

	channels := []PublicChannelCatalog{{ID: "channel-1", Models: []PublicChannelModel{
		{ModelKey: "model-a"},
		{ModelKey: "model-b"},
		{ModelKey: "model-c"},
	}}}
	availability, err := svc.publicModelAvailability(channels, now)
	if err != nil {
		t.Fatal(err)
	}

	ready := availability[publicModelAvailabilityKey{channelID: "channel-1", modelKey: "model-a"}]
	if ready == nil || ready.DataState != PublicModelAvailabilityReady || ready.SampleCount != 12 || ready.Rate24h == nil {
		t.Fatalf("ready availability = %#v", ready)
	}
	if math.Abs(*ready.Rate24h-0.75) > 0.0001 {
		t.Fatalf("ready rate = %v, want 0.75", *ready.Rate24h)
	}
	if len(ready.Trend7d) != 7 {
		t.Fatalf("trend length = %d, want 7", len(ready.Trend7d))
	}
	if len(ready.RecentResults) != 10 {
		t.Fatalf("ready recent results length = %d, want 10", len(ready.RecentResults))
	}

	insufficient := availability[publicModelAvailabilityKey{channelID: "channel-1", modelKey: "model-b"}]
	if insufficient == nil || insufficient.DataState != PublicModelAvailabilityInsufficient || insufficient.SampleCount != 2 || insufficient.Rate24h != nil {
		t.Fatalf("insufficient availability = %#v", insufficient)
	}
	if len(insufficient.RecentResults) != 2 || insufficient.RecentResults[0] != false || insufficient.RecentResults[1] != true {
		t.Fatalf("insufficient recent results = %#v, want [false, true]", insufficient.RecentResults)
	}

	noData := availability[publicModelAvailabilityKey{channelID: "channel-1", modelKey: "model-c"}]
	if noData == nil || noData.DataState != PublicModelAvailabilityNoData || noData.SampleCount != 0 || noData.Rate24h != nil {
		t.Fatalf("no-data availability = %#v", noData)
	}
	if len(noData.RecentResults) != 0 {
		t.Fatalf("no-data recent results length = %d, want 0", len(noData.RecentResults))
	}
}

func TestPublicModelAvailabilityRestrictedGroupDoesNotPoisonCache(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.ModelChannel{}, &model.ChannelModel{}, &model.ApiCallLog{}); err != nil {
		t.Fatal(err)
	}
	svc := &Service{repo: repository.New(db)}
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)

	if err := db.Create([]model.ModelChannel{
		{ID: "ch-1", Name: "Channel 1", Enabled: true},
		{ID: "ch-2", Name: "Channel 2", Enabled: true},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create([]model.ChannelModel{
		{ID: "cm-1", ChannelID: "ch-1", ModelKey: "model-a", DisplayName: "Model A", Enabled: true},
		{ID: "cm-2", ChannelID: "ch-2", ModelKey: "model-b", DisplayName: "Model B", Enabled: true},
	}).Error; err != nil {
		t.Fatal(err)
	}
	logs := make([]model.ApiCallLog, 0, 24)
	for i := 0; i < 12; i++ {
		logs = append(logs,
			model.ApiCallLog{
				ID: "ch1-" + string(rune('a'+i)), UserID: "u1", ChannelID: "ch-1", Model: "model-a",
				RequestKind: "create", Status: model.ApiCallStatusSucceeded, CreatedAt: now.Add(-time.Duration(i+1) * time.Hour),
			},
			model.ApiCallLog{
				ID: "ch2-" + string(rune('a'+i)), UserID: "u2", ChannelID: "ch-2", Model: "model-b",
				RequestKind: "create", Status: model.ApiCallStatusSucceeded, CreatedAt: now.Add(-time.Duration(i+1) * time.Hour),
			},
		)
	}
	if err := db.Create(&logs).Error; err != nil {
		t.Fatal(err)
	}

	// Restricted user group requests only ch-1 first; this must warm the cache
	// across ALL enabled channels rather than poisoning ch-2 as missing.
	restricted := []PublicChannelCatalog{{ID: "ch-1", Models: []PublicChannelModel{{ModelKey: "model-a"}}}}
	first, err := svc.publicModelAvailability(restricted, now)
	if err != nil {
		t.Fatal(err)
	}
	if got := first[publicModelAvailabilityKey{channelID: "ch-1", modelKey: "model-a"}]; got == nil || got.DataState != PublicModelAvailabilityReady || got.SampleCount != 12 {
		t.Fatalf("restricted ch-1 availability = %#v", got)
	}

	// Unrestricted user group hits the warm cache seconds later and must still see ch-2 ready.
	full := []PublicChannelCatalog{
		{ID: "ch-1", Models: []PublicChannelModel{{ModelKey: "model-a"}}},
		{ID: "ch-2", Models: []PublicChannelModel{{ModelKey: "model-b"}}},
	}
	second, err := svc.publicModelAvailability(full, now.Add(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if got := second[publicModelAvailabilityKey{channelID: "ch-2", modelKey: "model-b"}]; got == nil || got.DataState != PublicModelAvailabilityReady || got.SampleCount != 12 {
		t.Fatalf("unrestricted ch-2 availability poisoned by restricted group: %#v", got)
	}
}
