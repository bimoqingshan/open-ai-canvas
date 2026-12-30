package app

import (
	"testing"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestAdminAnalyticsAggregateChannelWindow(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := db.AutoMigrate(&model.ApiCallLog{}, &model.Task{}, &model.User{}, &model.CreditAccount{}); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 7, 2, 8, 0, 0, 100_000_000, time.FixedZone("UTC+8", 8*3600))
	before := at.Add(-time.Second)
	latest := at.Add(100 * time.Millisecond)
	logs := []model.ApiCallLog{
		{ID: "a", UserID: "u1", RequestKind: "create", Status: model.ApiCallStatusSucceeded, DurationMs: 5, CreatedAt: before, UsageAvailable: true, InputTokens: 18, OutputTokens: 7, CachedTokens: 2},
		{ID: "b", UserID: "u1", RequestKind: "create", Status: model.ApiCallStatusSucceeded, DurationMs: 5, CreatedAt: before, InputTokens: 100, MediaCount: 1, VideoSeconds: 8},
		{ID: "c", UserID: "u1", RequestKind: "create", Status: model.ApiCallStatusFailed, DurationMs: 6, CreatedAt: latest, StatusCode: 504, Error: "latest"},
		{ID: "d", UserID: "u1", RequestKind: "create", Status: model.ApiCallStatusFailed, DurationMs: 8, CreatedAt: at, StatusCode: 504, Error: "earlier"},
		{ID: "e", UserID: "u2", RequestKind: "create", Status: "cancelled", DurationMs: 9, CreatedAt: at},
		{ID: "poll", TaskID: "t1", UserID: "u1", RequestKind: "poll", Status: model.ApiCallStatusFailed, DurationMs: 1000, CreatedAt: at},
		{ID: "download", TaskID: "t3", UserID: "u3", RequestKind: "download", CreatedAt: at},
		{ID: "week", UserID: "u4", RequestKind: "create", CreatedAt: at.AddDate(0, 0, -3)},
		{ID: "month", UserID: "u5", RequestKind: "create", CreatedAt: at.AddDate(0, 0, -10)},
		{ID: "excluded", UserID: "u6", RequestKind: "create", CreatedAt: at.AddDate(0, 0, 1).Truncate(time.Second)},
		{ID: "other", TaskID: "other", UserID: "u7", RequestKind: "create", ChannelID: "other", CreatedAt: at},
	}
	for i := range logs {
		logs[i].Model, logs[i].Capability = "m", "video"
		if logs[i].ChannelID == "" {
			logs[i].ChannelID = "ch"
		}
	}
	if err := db.Create(&logs).Error; err != nil {
		t.Fatal(err)
	}
	tasks := []model.Task{
		{ID: "t1", UserID: "u1", Type: "video", Model: "m", Status: model.TaskStatusSucceeded, CreatedAt: at},
		{ID: "t3", UserID: "u3", Type: "video", Model: "m", Status: model.TaskStatusCancelled, CreatedAt: at},
		{ID: "other", UserID: "u7", Type: "video", Model: "m", Status: model.TaskStatusFailed, CreatedAt: at},
	}
	if err := db.Create(&tasks).Error; err != nil {
		t.Fatal(err)
	}
	svc := &Service{repo: repository.New(db)}
	got, err := svc.AdminAnalytics(&model.User{ID: "admin", Role: model.UserRoleAdmin}, AnalyticsQuery{
		From: "2026-07-01", To: "2026-07-02", ChannelID: "ch",
	})
	if err != nil {
		t.Fatal(err)
	}
	if k := got.KPI; k.GenerationTasks != 2 || k.UpstreamRequests != 5 || k.SuccessRate != 50 || k.ActiveUsers != 3 ||
		k.DAU != 3 || k.WAU != 4 || k.MAU != 5 || k.P95DurationMs != 9 {
		t.Fatalf("KPI = %+v", k)
	}
	if len(got.Trend) != 2 || got.Trend[0].Requests != 2 || got.Trend[0].ActiveUsers != 1 || got.Trend[1].Requests != 3 ||
		got.Trend[1].ActiveUsers != 3 || got.Trend[1].RequestSuccessRate == nil || *got.Trend[1].RequestSuccessRate != 0 {
		t.Fatalf("trend = %+v", got.Trend)
	}
	if len(got.Models) != 1 {
		t.Fatalf("models = %+v", got.Models)
	}
	m := got.Models[0]
	if m.UniqueUsers != 3 || m.Requests != 5 || m.P50DurationMs != 6 || m.P95DurationMs != 9 || m.TaskSuccessRate == nil || *m.TaskSuccessRate != 100 ||
		m.RequestSuccessRate == nil || *m.RequestSuccessRate != 50 || !m.UsageAvailable || m.InputTokens != 18 || m.OutputTokens != 7 || m.CachedTokens != 2 ||
		m.MediaCount != 1 || m.VideoSeconds != 8 {
		t.Fatalf("model = %+v", m)
	}
	if len(got.Users) != 3 || got.Users[0].UserID != "u1" || got.Users[0].ActiveDays != 2 {
		t.Fatalf("users = %+v", got.Users)
	}
	if len(got.Failures) != 1 || got.Failures[0].Type != "超时" || got.Failures[0].Count != 2 ||
		got.Failures[0].LastError != "latest" || !got.Failures[0].LastSeenAt.Equal(latest) {
		t.Fatalf("failures = %+v", got.Failures)
	}
}
