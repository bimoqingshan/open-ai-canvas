package repository

import (
	"testing"
	"time"

	"yingce/backend/internal/model"
)

func TestScheduledAgentMemorySettingsNeverCompactedFirst(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			repo, _ := agentLifecycleRepositories(t, driver)
			if err := repo.db.AutoMigrate(&model.AgentMemorySetting{}); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			yesterday := now.Add(-24 * time.Hour)
			rows := []model.AgentMemorySetting{
				{UserID: "off", CompactInterval: model.AgentMemoryCompactIntervalOff},
				{UserID: "recent", CompactInterval: model.AgentMemoryCompactIntervalWeekly, LastCompactAt: &now},
				{UserID: "older", CompactInterval: model.AgentMemoryCompactIntervalDaily, LastCompactAt: &yesterday},
				{UserID: "first", CompactInterval: model.AgentMemoryCompactIntervalMonthly},
			}
			if err := repo.db.Create(&rows).Error; err != nil {
				t.Fatal(err)
			}
			got, err := repo.ScheduledAgentMemorySettings(2)
			if err != nil || len(got) != 2 || got[0].UserID != "first" || got[1].UserID != "older" {
				t.Fatalf("scheduled settings = %+v, err = %v", got, err)
			}
		})
	}
}

func TestCloudAgentJournalJSONNumericEquivalence(t *testing.T) {
	for _, tc := range []struct {
		left, right string
		equal       bool
	}{
		{`{"value":1}`, `{"value":"1"}`, false},
		{`[{"value":1.5}]`, `[{"value":"1.5"}]`, false},
		{`{"value":1}`, `{"value":1.0}`, true},
		{`[1e0]`, `[1]`, true},
		{`[4140.7990379296753]`, `[4140.799037929675]`, true},
		{`[9007199254740992]`, `[9007199254740993]`, false},
	} {
		if got := sameJSONDocument(tc.left, tc.right); got != tc.equal {
			t.Errorf("comparison of %s and %s = %t, want %t", tc.left, tc.right, got, tc.equal)
		}
	}
}
