package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"yingce/backend/internal/model"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestTotalCreditBalanceDistinguishesUnavailableFromZero(t *testing.T) {
	repo := openRegressionRepo(t)
	if _, err := repo.TotalCreditBalance(); err == nil {
		t.Fatal("missing credit_accounts table must not be treated as a zero balance")
	}
	if err := repo.db.AutoMigrate(&model.CreditAccount{}); err != nil {
		t.Fatal(err)
	}
	if got, err := repo.TotalCreditBalance(); err != nil || got != 0 {
		t.Fatalf("empty accounts: got %d, %v", got, err)
	}
	accounts := []model.CreditAccount{
		{ID: "first", UserID: "u1", AvailableMicrocredits: 10, GiftAvailableMicrocredits: 10, ReservedMicrocredits: 50},
		{ID: "second", UserID: "u2", ImageAvailableMicrocredits: 20, VideoAvailableMicrocredits: 30, VideoReservedMicrocredits: 40},
	}
	if err := repo.db.Create(&accounts).Error; err != nil {
		t.Fatal(err)
	}
	if got, err := repo.TotalCreditBalance(); err != nil || got != 60 {
		t.Fatalf("available credits: got %d, %v, want 60", got, err)
	}
}

func TestAnalyticsAggregateSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	testAnalyticsAggregate(t, db)
}

func TestAnalyticsAggregatePostgres(t *testing.T) {
	testAnalyticsAggregate(t, ecommerceBatchTestPostgres(t))
}

func testAnalyticsAggregate(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.AutoMigrate(&model.ApiCallLog{}); err != nil {
		t.Fatal(err)
	}
	repo := New(db)
	at := time.Date(2026, 7, 2, 1, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	epoch := at.Unix()
	if db.Dialector.Name() == "postgres" {
		at = at.Add(123456 * time.Microsecond)
		epoch = 0 // PostgreSQL 旧日志可能没有回填 created_at_epoch。
	}
	filter := AnalyticsFilter{From: at.UTC(), To: at.Add(time.Hour).UTC(), Model: "m", ChannelID: "channel", UserID: "user"}
	// 图片样本的第 30001 和第 57001 条恰好落在下一个耗时桶，加入视频后全局分位又落回前一个桶。
	if err := db.Exec(`
		WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i < 60101)
		INSERT INTO api_call_logs
		    (id, user_id, channel_id, model, capability, request_kind, status, duration_ms, created_at, created_at_epoch)
		SELECT CAST(i AS TEXT), 'user', 'channel', 'm', CASE WHEN i <= 60001 THEN 'image' ELSE 'video' END,
		    'create', 'succeeded', CASE WHEN i <= 30000 THEN 10 WHEN i <= 57000 THEN 20 WHEN i <= 60001 THEN 30 ELSE 1 END,
		    ?, ? FROM seq`, at, epoch).Error; err != nil {
		t.Fatal(err)
	}
	var groups []AnalyticsCreateGroup
	if err := repo.ScanAnalyticsCreateGroups(filter, func(group AnalyticsCreateGroup) {
		groups = append(groups, group)
	}); err != nil {
		t.Fatal(err)
	}
	if len(groups) != 2 {
		t.Fatalf("groups = %v", groups)
	}
	for _, group := range groups {
		want := map[string]int{"image": 60001, "video": 100}[group.Capability]
		if group.Day != "2026-07-01" || group.Requests != want || group.Succeeded != want || group.Failed != 0 {
			t.Fatalf("group = %+v", group)
		}
	}
	rows, err := repo.AnalyticsCreateDurations(filter)
	if err != nil {
		t.Fatal(err)
	}
	want := map[AnalyticsDuration]bool{
		{Overall: true, P50: 10, P95: 20}:                   true,
		{Model: "m", Capability: "image", P50: 20, P95: 30}: true,
		{Model: "m", Capability: "video", P50: 1, P95: 1}:   true,
	}
	for _, row := range rows {
		if !want[row] {
			t.Fatalf("unexpected duration quantiles %+v", row)
		}
		delete(want, row)
	}
	if len(want) != 0 {
		t.Fatalf("missing duration quantiles %v", want)
	}
	var latest time.Time
	if err := repo.ScanAnalyticsCreateUsers(filter, func(_ string, ts time.Time) { latest = ts }); err != nil || !latest.Equal(at) {
		t.Fatalf("latest = %v, err = %v", latest, err)
	}
	failed := model.ApiCallLog{
		ID: "failed", UserID: "user", ChannelID: "channel", TaskID: "t", Model: "m", Capability: "image",
		CreatedAt: at.Add(time.Second), RequestKind: "create", Status: model.ApiCallStatusFailed, Error: "timeout",
	}
	if err := db.Create(&failed).Error; err != nil {
		t.Fatal(err)
	}
	var taskID string
	if err := repo.ScanAnalyticsLogTasks(filter, func(id string, ts time.Time) { taskID, latest = id, ts }); err != nil ||
		taskID != "t" || !latest.Equal(failed.CreatedAt) {
		t.Fatalf("task = %q, latest = %v, err = %v", taskID, latest, err)
	}
	var details int
	if err := repo.ScanAnalyticsLogDetails(filter, func(log model.ApiCallLog) {
		details++
		if log.ID != failed.ID || log.Error != failed.Error || !log.CreatedAt.Equal(failed.CreatedAt) {
			t.Errorf("unexpected log detail %q", log.ID)
		}
	}); err != nil || details != 1 {
		t.Fatalf("details = %d, err = %v", details, err)
	}
	filter.Capability = "text"
	if rows, err := repo.AnalyticsCreateDurations(filter); err != nil || len(rows) != 0 {
		t.Fatalf("empty durations = %v, err = %v", rows, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := repo.WithContext(ctx).AnalyticsCreateDurations(filter); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled query error = %v", err)
	}
}
