package repository

import (
	"errors"
	"strings"
	"time"

	"yingce/backend/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type AnalyticsFilter struct {
	From       time.Time
	To         time.Time
	UserID     string
	Model      string
	ChannelID  string
	Capability string
}

type APICallLogFilter struct {
	AnalyticsFilter
	RecordType string
	Keyword    string
	Status     string
	IDs        []string
	Page       int
	Limit      int
}

// PublicModelAvailabilityFilter limits the public availability read model to
// system catalog channel models. Keeping this query separate from admin
// analytics avoids exposing the admin payload or accidentally including user
// owned channels in a public response.
type PublicModelAvailabilityFilter struct {
	From       time.Time
	To         time.Time
	ChannelIDs []string
}

type AccountConsumptionDay struct {
	Day                  string `json:"day"`
	ConsumedMicrocredits int64  `json:"consumedMicrocredits"`
}

func (r *Repository) AccountUsageActivity(userID string, from, to time.Time) ([]AccountConsumptionDay, []model.UserDailyActivity, error) {
	var consumption []AccountConsumptionDay
	dayExpression := "DATE(created_at)"
	if r.db.Dialector.Name() == "postgres" {
		dayExpression = "TO_CHAR(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD')"
	}
	err := r.db.Model(&model.CreditLedgerEntry{}).
		Select(dayExpression+" AS day, COALESCE(SUM(CASE WHEN type = ? THEN ABS(amount_microcredits) ELSE 0 END), 0) AS consumed_microcredits", model.CreditLedgerConsume).
		Where("user_id = ? AND created_at >= ? AND created_at < ?", userID, from, to).
		Group(dayExpression).
		Order(dayExpression).
		Scan(&consumption).Error
	if err != nil {
		return nil, nil, err
	}
	activities, err := r.AnalyticsActivities(AnalyticsFilter{From: from, To: to, UserID: userID})
	if err != nil {
		return nil, nil, err
	}
	return consumption, activities, nil
}

func (r *Repository) RecordUserActivity(userID string, event string, count int, now time.Time) error {
	if userID == "" {
		return nil
	}
	if count <= 0 {
		count = 1
	}
	day := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	activity := model.UserDailyActivity{ID: userID + ":" + day.Format("2006-01-02"), Day: day, UserID: userID, CreatedAt: now, UpdatedAt: now}
	updates := map[string]any{"updated_at": now}
	switch event {
	case "login":
		activity.LoginCount = count
		updates["login_count"] = gorm.Expr("user_daily_activities.login_count + ?", count)
	case "task":
		activity.TaskCount = count
		updates["task_count"] = gorm.Expr("user_daily_activities.task_count + ?", count)
	case "agent_message":
		activity.AgentMessageCount = count
		updates["agent_message_count"] = gorm.Expr("user_daily_activities.agent_message_count + ?", count)
	case "canvas":
		activity.CanvasActive = true
		updates["canvas_active"] = true
	case "asset":
		activity.AssetCount = count
		updates["asset_count"] = gorm.Expr("user_daily_activities.asset_count + ?", count)
	case "resource":
		activity.ResourceCount = count
		updates["resource_count"] = gorm.Expr("user_daily_activities.resource_count + ?", count)
	default:
		return nil
	}
	if event != "login" {
		activity.FirstActiveAt = &now
		activity.LastActiveAt = &now
		updates["first_active_at"] = gorm.Expr("COALESCE(user_daily_activities.first_active_at, ?)", now)
		updates["last_active_at"] = now
	}
	return r.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "day"}, {Name: "user_id"}},
		DoUpdates: clause.Assignments(updates),
	}).Create(&activity).Error
}

func (r *Repository) analyticsTasksBaseQuery(filter AnalyticsFilter) *gorm.DB {
	query := whereTimeRange(r.db.Select("id", "user_id", "type", "status", "model", "created_at"), "created_at", filter.From, filter.To)
	if filter.UserID != "" {
		query = query.Where("user_id = ?", filter.UserID)
	}
	if filter.Model != "" {
		query = query.Where("model = ?", filter.Model)
	}
	if filter.Capability != "" {
		if filter.Capability == "text" {
			query = query.Where("type LIKE ? OR type LIKE ? OR type LIKE ?", "%text%", "%storyboard%", "%agent%")
		} else {
			query = query.Where("LOWER(type) LIKE ? ESCAPE '\\'", likeContainsPattern(strings.ToLower(filter.Capability)))
		}
	}
	return query
}

func (r *Repository) AnalyticsTasks(filter AnalyticsFilter) ([]model.Task, error) {
	var tasks []model.Task
	return tasks, r.analyticsTasksBaseQuery(filter).Find(&tasks).Error
}

// ScanAnalyticsTasks keyset-streams analytics task projections in bounded batches
// ordered by (created_at, id) (or (created_at_epoch, id) on SQLite) so multi-month
// admin analytics never materialize the entire table or re-sort on every batch.
func (r *Repository) ScanAnalyticsTasks(filter AnalyticsFilter, batchSize int, fn func([]model.Task) error) error {
	if batchSize <= 0 {
		batchSize = 2000
	}
	isSQLite := r.db.Dialector.Name() == "sqlite"
	var lastEpoch int64
	var lastCreatedAt time.Time
	lastID := ""
	hasCursor := false
	for {
		if isSQLite {
			type sqliteTaskRow struct {
				model.Task
				CreatedAtEpoch int64 `gorm:"column:created_at_epoch"`
			}
			var rows []sqliteTaskRow
			query := r.analyticsTasksBaseQuery(filter).Table("tasks").Select("id", "user_id", "type", "status", "model", "created_at", "created_at_epoch")
			if hasCursor {
				query = query.Where("(created_at_epoch > ? OR (created_at_epoch = ? AND id > ?))", lastEpoch, lastEpoch, lastID)
			}
			if err := query.Order("created_at_epoch asc, id asc").Limit(batchSize).Find(&rows).Error; err != nil {
				return err
			}
			if len(rows) == 0 {
				return nil
			}
			batch := make([]model.Task, len(rows))
			for i := range rows {
				batch[i] = rows[i].Task
			}
			if err := fn(batch); err != nil {
				return err
			}
			if len(rows) < batchSize {
				return nil
			}
			lastEpoch = rows[len(rows)-1].CreatedAtEpoch
			lastID = rows[len(rows)-1].ID
			hasCursor = true
			continue
		}
		var batch []model.Task
		query := r.analyticsTasksBaseQuery(filter)
		if hasCursor {
			query = query.Where("(created_at > ? OR (created_at = ? AND id > ?))", lastCreatedAt, lastCreatedAt, lastID)
		}
		if err := query.Order("created_at asc, id asc").Limit(batchSize).Find(&batch).Error; err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		if err := fn(batch); err != nil {
			return err
		}
		if len(batch) < batchSize {
			return nil
		}
		lastCreatedAt = batch[len(batch)-1].CreatedAt
		lastID = batch[len(batch)-1].ID
		hasCursor = true
	}
}

func (r *Repository) analyticsAPICallLogsSelect(query *gorm.DB) *gorm.DB {
	return query.Select(
		"id", "user_id", "channel_id", "task_id", "billing_order_id",
		"capability", "request_kind", "billable", "model", "status",
		"status_code", "duration_ms", "input_tokens", "output_tokens",
		"cached_tokens", "usage_available", "media_count", "video_seconds",
		"error_code", "error", "created_at",
	)
}

func (r *Repository) AnalyticsAPICallLogs(filter AnalyticsFilter) ([]model.ApiCallLog, error) {
	var logs []model.ApiCallLog
	return logs, r.analyticsAPICallLogsSelect(r.apiCallLogQuery(filter)).Find(&logs).Error
}

// ScanAnalyticsAPICallLogs keyset-streams API call log projections in bounded
// batches ordered by (created_at, id) so 366-day analytics and CSV exports stay
// bounded in memory and avoid O(N^2/B) rescans.
func (r *Repository) ScanAnalyticsAPICallLogs(filter AnalyticsFilter, batchSize int, fn func([]model.ApiCallLog) error) error {
	if batchSize <= 0 {
		batchSize = 2000
	}
	isSQLite := r.db.Dialector.Name() == "sqlite"
	var lastEpoch int64
	var lastCreatedAt time.Time
	lastID := ""
	hasCursor := false
	for {
		if isSQLite {
			type sqliteAPICallLogRow struct {
				model.ApiCallLog
				CreatedAtEpoch int64 `gorm:"column:created_at_epoch"`
			}
			var rows []sqliteAPICallLogRow
			query := r.apiCallLogQuery(filter).Table("api_call_logs").Select(
				"id", "user_id", "channel_id", "task_id", "billing_order_id",
				"capability", "request_kind", "billable", "model", "status",
				"status_code", "duration_ms", "input_tokens", "output_tokens",
				"cached_tokens", "usage_available", "media_count", "video_seconds",
				"error_code", "error", "created_at", "created_at_epoch",
			)
			if hasCursor {
				query = query.Where("(api_call_logs.created_at_epoch > ? OR (api_call_logs.created_at_epoch = ? AND api_call_logs.id > ?))", lastEpoch, lastEpoch, lastID)
			}
			if err := query.Order("api_call_logs.created_at_epoch asc, api_call_logs.id asc").Limit(batchSize).Find(&rows).Error; err != nil {
				return err
			}
			if len(rows) == 0 {
				return nil
			}
			batch := make([]model.ApiCallLog, len(rows))
			for i := range rows {
				batch[i] = rows[i].ApiCallLog
			}
			if err := fn(batch); err != nil {
				return err
			}
			if len(rows) < batchSize {
				return nil
			}
			lastEpoch = rows[len(rows)-1].CreatedAtEpoch
			lastID = rows[len(rows)-1].ID
			hasCursor = true
			continue
		}
		var batch []model.ApiCallLog
		query := r.analyticsAPICallLogsSelect(r.apiCallLogQuery(filter))
		if hasCursor {
			query = query.Where("(api_call_logs.created_at > ? OR (api_call_logs.created_at = ? AND api_call_logs.id > ?))", lastCreatedAt, lastCreatedAt, lastID)
		}
		if err := query.Order("api_call_logs.created_at asc, api_call_logs.id asc").Limit(batchSize).Find(&batch).Error; err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		if err := fn(batch); err != nil {
			return err
		}
		if len(batch) < batchSize {
			return nil
		}
		lastCreatedAt = batch[len(batch)-1].CreatedAt
		lastID = batch[len(batch)-1].ID
		hasCursor = true
	}
}

// AnalyticsUsersByIDs fetches only the identity columns needed to label
// analytics user rows, avoiding loading password hashes or inactive accounts.
func (r *Repository) AnalyticsUsersByIDs(ids []string) ([]model.User, error) {
	if len(ids) == 0 {
		return []model.User{}, nil
	}
	unique := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	const chunkSize = 500
	users := make([]model.User, 0, len(unique))
	for start := 0; start < len(unique); start += chunkSize {
		end := min(start+chunkSize, len(unique))
		var chunk []model.User
		if err := r.db.Select("id", "username", "display_name").Where("id IN ?", unique[start:end]).Find(&chunk).Error; err != nil {
			return nil, err
		}
		users = append(users, chunk...)
	}
	return users, nil
}

type PublicModelAvailabilityDailyRow struct {
	ChannelID   string
	Model       string
	Day         string
	Total       int
	Success     int
	LatestEpoch int64
}

type PublicModelAvailabilityWindowRow struct {
	ChannelID   string
	Model       string
	Total       int
	Success     int
	LatestEpoch int64
}

type PublicModelAvailabilityRecentRow struct {
	ChannelID string
	Model     string
	Status    model.ApiCallStatus
}

// PublicModelAvailabilityDailyStats aggregates 7-day create outcomes by
// (channel_id, model, utc_day) in SQL so /api/models never loads unbounded raw
// api_call_logs rows into memory.
func (r *Repository) PublicModelAvailabilityDailyStats(filter PublicModelAvailabilityFilter) ([]PublicModelAvailabilityDailyRow, error) {
	rows := []PublicModelAvailabilityDailyRow{}
	if len(filter.ChannelIDs) == 0 || !filter.To.After(filter.From) {
		return rows, nil
	}
	dayExpr := "strftime('%Y-%m-%d', api_call_logs.created_at_epoch, 'unixepoch')"
	latestExpr := "COALESCE(MAX(api_call_logs.created_at_epoch), 0)"
	if r.db.Dialector.Name() == "postgres" {
		dayExpr = "TO_CHAR(api_call_logs.created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD')"
		latestExpr = "COALESCE(CAST(FLOOR(EXTRACT(EPOCH FROM MAX(api_call_logs.created_at))) AS BIGINT), 0)"
	}
	err := whereTimeRange(r.db.Model(&model.ApiCallLog{}), "api_call_logs.created_at", filter.From, filter.To).
		Select(
			"api_call_logs.channel_id AS channel_id, api_call_logs.model AS model, "+
				dayExpr+" AS day, "+
				"COUNT(*) AS total, "+
				"SUM(CASE WHEN api_call_logs.status = ? THEN 1 ELSE 0 END) AS success, "+
				latestExpr+" AS latest_epoch",
			model.ApiCallStatusSucceeded,
		).
		Where("api_call_logs.channel_id IN ?", filter.ChannelIDs).
		Where("api_call_logs.user_id <> ''").
		Where("api_call_logs.model <> ''").
		Where("api_call_logs.request_kind = ?", "create").
		Where("api_call_logs.status IN ?", []model.ApiCallStatus{model.ApiCallStatusSucceeded, model.ApiCallStatusFailed}).
		Group("api_call_logs.channel_id, api_call_logs.model, " + dayExpr).
		Scan(&rows).Error
	return rows, err
}

// PublicModelAvailabilityWindowStats aggregates create outcomes over a rolling
// window (e.g. last 24 hours) per (channel_id, model) in SQL.
func (r *Repository) PublicModelAvailabilityWindowStats(filter PublicModelAvailabilityFilter) ([]PublicModelAvailabilityWindowRow, error) {
	rows := []PublicModelAvailabilityWindowRow{}
	if len(filter.ChannelIDs) == 0 || !filter.To.After(filter.From) {
		return rows, nil
	}
	latestExpr := "COALESCE(MAX(api_call_logs.created_at_epoch), 0)"
	if r.db.Dialector.Name() == "postgres" {
		latestExpr = "COALESCE(CAST(FLOOR(EXTRACT(EPOCH FROM MAX(api_call_logs.created_at))) AS BIGINT), 0)"
	}
	err := whereTimeRange(r.db.Model(&model.ApiCallLog{}), "api_call_logs.created_at", filter.From, filter.To).
		Select(
			"api_call_logs.channel_id AS channel_id, api_call_logs.model AS model, "+
				"COUNT(*) AS total, "+
				"SUM(CASE WHEN api_call_logs.status = ? THEN 1 ELSE 0 END) AS success, "+
				latestExpr+" AS latest_epoch",
			model.ApiCallStatusSucceeded,
		).
		Where("api_call_logs.channel_id IN ?", filter.ChannelIDs).
		Where("api_call_logs.user_id <> ''").
		Where("api_call_logs.model <> ''").
		Where("api_call_logs.request_kind = ?", "create").
		Where("api_call_logs.status IN ?", []model.ApiCallStatus{model.ApiCallStatusSucceeded, model.ApiCallStatusFailed}).
		Group("api_call_logs.channel_id, api_call_logs.model").
		Scan(&rows).Error
	return rows, err
}

// PublicModelAvailabilityRecentResults fetches at most perModel most recent
// create outcomes for each (channel_id, model) in chronological (oldest-first)
// order using a SQL window function.
func (r *Repository) PublicModelAvailabilityRecentResults(filter PublicModelAvailabilityFilter, perModel int) ([]PublicModelAvailabilityRecentRow, error) {
	rows := []PublicModelAvailabilityRecentRow{}
	if len(filter.ChannelIDs) == 0 || !filter.To.After(filter.From) || perModel <= 0 {
		return rows, nil
	}
	orderExpr := "api_call_logs.created_at_epoch DESC, api_call_logs.created_at DESC, api_call_logs.id DESC"
	if r.db.Dialector.Name() == "postgres" {
		orderExpr = "api_call_logs.created_at DESC, api_call_logs.id DESC"
	}
	subquery := whereTimeRange(r.db.Model(&model.ApiCallLog{}), "api_call_logs.created_at", filter.From, filter.To).
		Select("api_call_logs.channel_id, api_call_logs.model, api_call_logs.status, ROW_NUMBER() OVER (PARTITION BY api_call_logs.channel_id, api_call_logs.model ORDER BY "+orderExpr+") AS rn").
		Where("api_call_logs.channel_id IN ?", filter.ChannelIDs).
		Where("api_call_logs.user_id <> ''").
		Where("api_call_logs.model <> ''").
		Where("api_call_logs.request_kind = ?", "create").
		Where("api_call_logs.status IN ?", []model.ApiCallStatus{model.ApiCallStatusSucceeded, model.ApiCallStatusFailed})
	err := r.db.Table("(?) AS ranked", subquery).
		Select("channel_id, model, status").
		Where("rn <= ?", perModel).
		Order("channel_id ASC, model ASC, rn DESC").
		Scan(&rows).Error
	return rows, err
}

// PublicModelAvailabilityLogs returns the compact, user-facing create
// outcomes used by the model catalog availability read model. Polling,
// downloads, uploads and local bookkeeping are deliberately excluded here.
func (r *Repository) PublicModelAvailabilityLogs(filter PublicModelAvailabilityFilter) ([]model.ApiCallLog, error) {
	var logs []model.ApiCallLog
	if len(filter.ChannelIDs) == 0 || !filter.To.After(filter.From) {
		return logs, nil
	}
	query := whereTimeRange(r.db.Select("channel_id", "model", "status", "created_at"), "api_call_logs.created_at", filter.From, filter.To).
		Where("api_call_logs.channel_id IN ?", filter.ChannelIDs).
		Where("api_call_logs.user_id <> ''").
		Where("api_call_logs.model <> ''").
		Where("api_call_logs.request_kind = ?", "create").
		Where("api_call_logs.status IN ?", []model.ApiCallStatus{model.ApiCallStatusSucceeded, model.ApiCallStatusFailed}).
		Order("api_call_logs.created_at asc").
		Limit(100_000)
	return logs, query.Find(&logs).Error
}

type AdminModelHealthAggregateRow struct {
	ChannelID      string
	Model          string
	Requests7d     int
	Succeeded7d    int
	Requests24h    int
	Succeeded24h   int
	Failed24h      int
	LastCalledAt   *time.Time
	P95Duration24h *float64
}

type AdminModelHealthRecentRow struct {
	ChannelID  string
	Model      string
	Status     model.ApiCallStatus
	StatusCode int
	ErrorCode  string
	CreatedAt  time.Time
}

type AdminModelHealthSummary struct {
	Aggregates   []AdminModelHealthAggregateRow
	Recent       []AdminModelHealthRecentRow
	LastFailures []AdminModelHealthRecentRow
	Durations24h map[string][]int64
}

// AdminModelHealthSummary aggregates 24h/7d health metrics in SQL to avoid materializing 50k full api_call_logs rows.
func (r *Repository) AdminModelHealthSummary(filter PublicModelAvailabilityFilter, dayAgo time.Time, recentLimit int) (*AdminModelHealthSummary, error) {
	summary := &AdminModelHealthSummary{Durations24h: map[string][]int64{}}
	if len(filter.ChannelIDs) == 0 || !filter.To.After(filter.From) {
		return summary, nil
	}
	if recentLimit <= 0 {
		recentLimit = 20
	}
	isPostgres := r.db.Dialector.Name() == "postgres"
	dayCond := "created_at >= ?"
	var dayArg any = dayAgo
	if !isPostgres {
		dayCond = "created_at_epoch >= ?"
		dayArg = dayAgo.Unix()
	}
	selectExpr := `channel_id, model,
		COUNT(*) AS requests7d,
		COALESCE(SUM(CASE WHEN status = ? THEN 1 ELSE 0 END), 0) AS succeeded7d,
		COALESCE(SUM(CASE WHEN ` + dayCond + ` THEN 1 ELSE 0 END), 0) AS requests24h,
		COALESCE(SUM(CASE WHEN ` + dayCond + ` AND status = ? THEN 1 ELSE 0 END), 0) AS succeeded24h,
		COALESCE(SUM(CASE WHEN ` + dayCond + ` AND status = ? THEN 1 ELSE 0 END), 0) AS failed24h,
		MAX(created_at) AS last_called_at`
	args := []any{model.ApiCallStatusSucceeded, dayArg, dayArg, model.ApiCallStatusSucceeded, dayArg, model.ApiCallStatusFailed}
	if isPostgres {
		selectExpr += `, PERCENTILE_CONT(0.95) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE created_at >= ?) AS p95_duration24h`
		args = append(args, dayAgo)
	}
	if err := whereTimeRange(r.db.Model(&model.ApiCallLog{}).Select(selectExpr, args...), "api_call_logs.created_at", filter.From, filter.To).
		Where("api_call_logs.channel_id IN ?", filter.ChannelIDs).
		Where("api_call_logs.user_id <> ''").
		Where("api_call_logs.model <> ''").
		Where("api_call_logs.request_kind = ?", "create").
		Where("api_call_logs.status IN ?", []model.ApiCallStatus{model.ApiCallStatusSucceeded, model.ApiCallStatusFailed}).
		Group("channel_id, model").
		Scan(&summary.Aggregates).Error; err != nil {
		return nil, err
	}
	if len(summary.Aggregates) == 0 {
		return summary, nil
	}
	if !isPostgres {
		var durRows []struct {
			ChannelID  string
			Model      string
			DurationMs int64
		}
		if err := whereTimeRange(r.db.Model(&model.ApiCallLog{}).Select("channel_id, model, duration_ms"), "api_call_logs.created_at", dayAgo, filter.To).
			Where("api_call_logs.channel_id IN ?", filter.ChannelIDs).
			Where("api_call_logs.user_id <> ''").
			Where("api_call_logs.model <> ''").
			Where("api_call_logs.request_kind = ?", "create").
			Where("api_call_logs.status IN ?", []model.ApiCallStatus{model.ApiCallStatusSucceeded, model.ApiCallStatusFailed}).
			Order("api_call_logs.created_at DESC").
			Limit(20000).
			Scan(&durRows).Error; err != nil {
			return nil, err
		}
		for _, row := range durRows {
			key := row.ChannelID + "\x00" + row.Model
			summary.Durations24h[key] = append(summary.Durations24h[key], row.DurationMs)
		}
	}
	timeCond := "created_at >= ? AND created_at < ?"
	orderCol := "created_at"
	var fromArg, toArg any = filter.From, filter.To
	if !isPostgres {
		timeCond = "created_at_epoch >= ? AND created_at_epoch < ?"
		orderCol = "created_at_epoch DESC, created_at"
		fromArg, toArg = filter.From.Unix(), filter.To.Unix()
	}
	recentSQL := `SELECT channel_id, model, status, status_code, error_code, created_at FROM (
		SELECT channel_id, model, status, status_code, error_code, created_at,
			ROW_NUMBER() OVER (PARTITION BY channel_id, model ORDER BY ` + orderCol + ` DESC) AS rn
		FROM api_call_logs
		WHERE ` + timeCond + `
			AND channel_id IN ?
			AND user_id <> ''
			AND model <> ''
			AND request_kind = 'create'
			AND status IN ?
	) ranked WHERE rn <= ? ORDER BY channel_id, model, created_at DESC`
	if err := r.db.Raw(recentSQL, fromArg, toArg, filter.ChannelIDs, []model.ApiCallStatus{model.ApiCallStatusSucceeded, model.ApiCallStatusFailed}, recentLimit).Scan(&summary.Recent).Error; err != nil {
		return nil, err
	}
	failSQL := `SELECT channel_id, model, status, status_code, error_code, created_at FROM (
		SELECT channel_id, model, status, status_code, error_code, created_at,
			ROW_NUMBER() OVER (PARTITION BY channel_id, model ORDER BY ` + orderCol + ` DESC) AS rn
		FROM api_call_logs
		WHERE ` + timeCond + `
			AND channel_id IN ?
			AND user_id <> ''
			AND model <> ''
			AND request_kind = 'create'
			AND status = ?
	) ranked WHERE rn = 1`
	if err := r.db.Raw(failSQL, fromArg, toArg, filter.ChannelIDs, model.ApiCallStatusFailed).Scan(&summary.LastFailures).Error; err != nil {
		return nil, err
	}
	return summary, nil
}

// AdminModelHealthLogs 返回管理端模型稳定性所需的 create 结果，按时间倒序并限制条数。
func (r *Repository) AdminModelHealthLogs(filter PublicModelAvailabilityFilter, limit int) ([]model.ApiCallLog, error) {
	var logs []model.ApiCallLog
	if len(filter.ChannelIDs) == 0 || !filter.To.After(filter.From) {
		return logs, nil
	}
	query := whereTimeRange(r.db.Select("channel_id", "model", "status", "status_code", "error_code", "duration_ms", "created_at"), "api_call_logs.created_at", filter.From, filter.To).
		Where("api_call_logs.channel_id IN ?", filter.ChannelIDs).
		Where("api_call_logs.model <> ''").
		Where("api_call_logs.request_kind = ?", "create").
		Where("api_call_logs.status IN ?", []model.ApiCallStatus{model.ApiCallStatusSucceeded, model.ApiCallStatusFailed}).
		Order("api_call_logs.created_at desc").
		Limit(limit)
	return logs, query.Find(&logs).Error
}

// PublicModelRecentLogs 从当前时间往前推查询指定渠道最近的调用日志（按时间倒序），用于计算每个模型最近的执行结果状态点。
func (r *Repository) PublicModelRecentLogs(channelIDs []string, limit int) ([]model.ApiCallLog, error) {
	var logs []model.ApiCallLog
	if len(channelIDs) == 0 {
		return logs, nil
	}
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	query := r.db.Select("channel_id", "model", "status", "created_at").
		Where("api_call_logs.channel_id IN ?", channelIDs).
		Where("api_call_logs.user_id <> ''").
		Where("api_call_logs.model <> ''").
		Where("api_call_logs.request_kind = ?", "create").
		Where("api_call_logs.status IN ?", []model.ApiCallStatus{model.ApiCallStatusSucceeded, model.ApiCallStatusFailed}).
		Order("api_call_logs.created_at desc").
		Limit(limit)
	return logs, query.Find(&logs).Error
}

func (r *Repository) AnalyticsActivities(filter AnalyticsFilter) ([]model.UserDailyActivity, error) {
	var activities []model.UserDailyActivity
	query := r.db.Where("day >= ? AND day < ?", filter.From, filter.To)
	if filter.UserID != "" {
		query = query.Where("user_id = ?", filter.UserID)
	}
	return activities, query.Order("id asc").Limit(100_000).Find(&activities).Error
}

// ScanAnalyticsActivities 按主键游标分批流式扫描活跃统计，避免跨年大范围查询一次性加载全部记录。
func (r *Repository) ScanAnalyticsActivities(filter AnalyticsFilter, fn func([]model.UserDailyActivity) error) error {
	if fn == nil {
		return nil
	}
	const batchSize = 2000
	lastID := ""
	for {
		var batch []model.UserDailyActivity
		query := r.db.Where("day >= ? AND day < ?", filter.From, filter.To)
		if filter.UserID != "" {
			query = query.Where("user_id = ?", filter.UserID)
		}
		if lastID != "" {
			query = query.Where("id > ?", lastID)
		}
		if err := query.Order("id asc").Limit(batchSize).Find(&batch).Error; err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		if err := fn(batch); err != nil {
			return err
		}
		if len(batch) < batchSize {
			return nil
		}
		lastID = batch[len(batch)-1].ID
	}
}

func (r *Repository) QueryAPICallLogs(filter APICallLogFilter) ([]model.ApiCallLog, int64, error) {
	if filter.Page <= 0 {
		filter.Page = 1
	}
	if filter.Limit <= 0 || filter.Limit > 200 {
		filter.Limit = 50
	}
	var total int64
	// users.id 和 model_channels.id 均为主键，LEFT JOIN 不会产生重复行，直接 COUNT(*) 避免全表去重排序。
	if err := r.filteredAPICallLogQuery(filter).Model(&model.ApiCallLog{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var logs []model.ApiCallLog
	err := r.filteredAPICallLogQuery(filter).Omit("RequestBody", "ResponseBody", "GenerationContentJSON").Order("api_call_logs.created_at desc").Offset((filter.Page - 1) * filter.Limit).Limit(filter.Limit).Find(&logs).Error
	return logs, total, err
}

func (r *Repository) ExportAPICallLogs(filter APICallLogFilter, limit int) ([]model.ApiCallLog, error) {
	if limit <= 0 || limit > 10_000 {
		limit = 10_000
	}
	query := r.filteredAPICallLogQuery(filter)
	if len(filter.IDs) > 0 {
		query = query.Where("api_call_logs.id IN ?", filter.IDs)
	}
	var logs []model.ApiCallLog
	err := query.Omit("RequestBody", "ResponseBody", "GenerationContentJSON").Order("api_call_logs.created_at desc").Limit(limit).Find(&logs).Error
	return logs, err
}

func (r *Repository) filteredAPICallLogQuery(filter APICallLogFilter) *gorm.DB {
	query := r.apiCallLogQuery(filter.AnalyticsFilter)
	switch filter.RecordType {
	case "download":
		query = query.Where("api_call_logs.request_kind = ?", "download")
	case "all":
	default:
		query = visibleAPICallLogQuery(query).Where("COALESCE(api_call_logs.request_kind, '') NOT IN ?", []string{"download", "upload", "local_save", "local_fallback", "offload", "register"})
	}
	if value := strings.TrimSpace(filter.Keyword); value != "" {
		pattern := likeContainsPattern(strings.ToLower(value))
		query = query.
			Joins("LEFT JOIN users ON users.id = api_call_logs.user_id").
			Joins("LEFT JOIN model_channels ON model_channels.id = api_call_logs.channel_id").
			Where(
				`lower(api_call_logs.user_id) LIKE ? ESCAPE '\' OR lower(users.username) LIKE ? ESCAPE '\' OR lower(users.display_name) LIKE ? ESCAPE '\' OR lower(api_call_logs.channel_id) LIKE ? ESCAPE '\' OR lower(model_channels.name) LIKE ? ESCAPE '\' OR lower(api_call_logs.model) LIKE ? ESCAPE '\' OR lower(api_call_logs.path) LIKE ? ESCAPE '\' OR lower(api_call_logs.provider_request_id) LIKE ? ESCAPE '\' OR lower(api_call_logs.error_code) LIKE ? ESCAPE '\' OR lower(api_call_logs.error) LIKE ? ESCAPE '\'`,
				pattern, pattern, pattern, pattern, pattern, pattern, pattern, pattern, pattern, pattern,
			)
	}
	if filter.Status != "" {
		query = query.Where("api_call_logs.status = ?", filter.Status)
	}
	return query
}

func uniqueNonEmptyIDs(ids []string) []string {
	unique := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	return unique
}

func (r *Repository) APICallLogTasks(ids []string) ([]model.Task, error) {
	if len(ids) == 0 {
		return []model.Task{}, nil
	}
	unique := uniqueNonEmptyIDs(ids)
	if len(unique) == 0 {
		return []model.Task{}, nil
	}
	const chunkSize = 500
	tasks := make([]model.Task, 0, len(unique))
	for start := 0; start < len(unique); start += chunkSize {
		end := min(start+chunkSize, len(unique))
		var chunk []model.Task
		if err := r.db.Select("id", "user_id", "type", "status", "result_json", "media_stage").Where("id IN ?", unique[start:end]).Find(&chunk).Error; err != nil {
			return nil, err
		}
		tasks = append(tasks, chunk...)
	}
	return tasks, nil
}

func (r *Repository) LatestProviderRequestIDForTask(taskID string) (string, error) {
	var log model.ApiCallLog
	err := r.db.Select("provider_request_id").
		Where("task_id = ? AND request_kind = 'create' AND provider_request_id <> ''", taskID).
		Order("created_at desc").
		First(&log).Error
	return strings.TrimSpace(log.ProviderRequestID), err
}

// LatestProviderRequestIDsForTasks returns the newest upstream request ID per task.
// Task list queries intentionally select a narrow read model; this bulk lookup
// hydrates IDs recorded in API logs so the UI can hide cancellation after the
// upstream request has been accepted even when the task row was not updated yet.
func (r *Repository) LatestProviderRequestIDsForTasks(taskIDs []string) (map[string]string, error) {
	unique := uniqueNonEmptyIDs(taskIDs)
	result := make(map[string]string, len(unique))
	if len(unique) == 0 {
		return result, nil
	}
	const chunkSize = 500
	for start := 0; start < len(unique); start += chunkSize {
		end := min(start+chunkSize, len(unique))
		var logs []model.ApiCallLog
		err := r.db.Select("task_id", "provider_request_id", "created_at").
			Where("task_id IN ? AND request_kind = 'create' AND provider_request_id <> ''", unique[start:end]).
			Order("created_at desc").
			Find(&logs).Error
		if err != nil {
			return nil, err
		}
		for _, log := range logs {
			taskID := strings.TrimSpace(log.TaskID)
			providerRequestID := strings.TrimSpace(log.ProviderRequestID)
			if taskID == "" || providerRequestID == "" {
				continue
			}
			if _, exists := result[taskID]; !exists {
				result[taskID] = providerRequestID
			}
		}
	}
	return result, nil
}

// APICallLogUsageForTask 返回一次任务调用里上游上报的用量。
// 这是模型自己的分词器算出的计数，是上下文压力可以采信的权威锚点；
// 没有上报（usage_available=false 或输入为 0）时返回 false，调用方退回本地估算。
func (r *Repository) APICallLogUsageForTask(userID, taskID string) (model.ApiCallLog, bool, error) {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(taskID) == "" {
		return model.ApiCallLog{}, false, nil
	}
	var log model.ApiCallLog
	err := r.db.Where("user_id = ? AND task_id = ? AND capability = ? AND status = ? AND usage_available = ?", userID, taskID, "text", model.ApiCallStatusSucceeded, true).
		Order("created_at DESC").Limit(1).Find(&log).Error
	if err != nil {
		return model.ApiCallLog{}, false, err
	}
	if log.ID == "" || log.InputTokens <= 0 {
		return model.ApiCallLog{}, false, nil
	}
	return log, true, nil
}

// LatestAPICallForTask 返回任务最近一次非轮询上游调用的失败摘要。
func (r *Repository) LatestAPICallForTask(taskID string) (model.ApiCallLog, error) {
	if strings.TrimSpace(taskID) == "" {
		return model.ApiCallLog{}, nil
	}
	var log model.ApiCallLog
	err := r.db.Select("status,status_code,error_code,error,provider_status").Where("task_id = ? AND request_kind <> ?", taskID, "poll").
		Order("created_at DESC").Limit(1).Find(&log).Error
	return log, err
}

// LatestAPICallStatusForTask 返回任务最近一次上游调用的 HTTP 状态码；
// 任务没收到任何上游响应（例如网络错误）时返回 0。
func (r *Repository) LatestAPICallStatusForTask(taskID string) (int, error) {
	log, err := r.LatestAPICallForTask(taskID)
	return log.StatusCode, err
}

func (r *Repository) HasAPICallLogForTask(taskID string) (bool, error) {
	if strings.TrimSpace(taskID) == "" {
		return false, nil
	}
	var count int64
	err := r.db.Model(&model.ApiCallLog{}).Where("task_id = ?", taskID).Count(&count).Error
	return count > 0, err
}

// HasVisibleFailedAPICallLogForTask 判断管理端默认请求明细里是否已经有这条任务的失败记录。
// 轮询、下载、上传和本地保存默认不出现在请求日志列表，不能据此认为用户可见的失败已经被记录。
func (r *Repository) HasVisibleFailedAPICallLogForTask(taskID string) (bool, error) {
	return r.HasVisibleFailedAPICallLogForAttempt(model.Task{ID: taskID})
}

func (r *Repository) HasVisibleFailedAPICallLogForAttempt(task model.Task) (bool, error) {
	if strings.TrimSpace(task.ID) == "" {
		return false, nil
	}
	var count int64
	query := r.db.Model(&model.ApiCallLog{}).
		Where("task_id = ? AND status = ? AND COALESCE(request_kind, '') NOT IN ?", task.ID, model.ApiCallStatusFailed, []string{"poll", "download", "upload", "local_save", "local_fallback", "offload", "register"})
	if task.BillingOrderID != "" {
		query = query.Where("billing_order_id = ?", task.BillingOrderID)
	}
	if task.StartedAt != nil {
		query = query.Where("created_at >= ?", *task.StartedAt)
	}
	err := query.Count(&count).Error
	return count > 0, err
}

func visibleAPICallLogQuery(query *gorm.DB) *gorm.DB {
	// 轮询属于一次生成调用的内部状态查询，管理端不单独展示。
	return query.Where("api_call_logs.request_kind <> ?", "poll")
}

func (r *Repository) asyncMediaAPICallRootQuery(tx *gorm.DB, log model.ApiCallLog) *gorm.DB {
	query := tx.Where("capability = ? AND request_kind = ? AND method <> ?", log.Capability, "create", "INTERNAL")
	if log.TaskID != "" {
		query = query.Where("task_id = ? AND task_id <> ''", log.TaskID)
	} else {
		query = query.Where("user_id = ? AND channel_id = ? AND provider_request_id = ? AND provider_request_id <> ''", log.UserID, log.ChannelID, log.ProviderRequestID)
	}
	return query.Order("created_at desc")
}

func (r *Repository) AsyncMediaAPICallRoot(log model.ApiCallLog) (*model.ApiCallLog, error) {
	var root model.ApiCallLog
	if err := r.asyncMediaAPICallRootQuery(r.db, log).First(&root).Error; err != nil {
		return nil, err
	}
	return &root, nil
}

// MergeAsyncMediaAPICallRoot atomically merges a poll attempt into its create
// root log under a row write lock so concurrent polls cannot clobber poll_count
// or revert an already-recorded terminal failure back to succeeded.
func (r *Repository) MergeAsyncMediaAPICallRoot(log model.ApiCallLog) (bool, error) {
	merged, _, err := r.MergeAsyncMediaAPICallRootWithDelta(log)
	return merged, err
}

func (r *Repository) MergeAsyncMediaAPICallRootWithDelta(log model.ApiCallLog) (bool, int64, error) {
	merged := false
	var bytesDelta int64
	err := r.db.Transaction(func(tx *gorm.DB) error {
		query := r.asyncMediaAPICallRootQuery(tx, log).Select(
			"id", "poll_count", "provider_status", "started_at", "created_at",
			"duration_ms", "status_code", "concurrency_limit", "status", "error_code", "error",
			"usage_available", "input_tokens", "output_tokens", "cached_tokens", "cache_write_tokens",
		)
		if r.Dialect() == "postgres" {
			query = query.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		var root model.ApiCallLog
		if err := query.First(&root).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		startedAt := root.StartedAt
		if startedAt.IsZero() {
			startedAt = root.CreatedAt.Add(-time.Duration(root.DurationMs) * time.Millisecond)
		}
		updates := map[string]any{
			"poll_count":        root.PollCount + 1,
			"started_at":        startedAt,
			"duration_ms":       max(root.DurationMs, log.CreatedAt.Sub(startedAt).Milliseconds()),
			"status_code":       log.StatusCode,
			"concurrency_limit": log.ConcurrencyLimit,
		}
		if log.ProviderStatus != "" {
			updates["provider_status"] = log.ProviderStatus
		}
		newErrorCode := root.ErrorCode
		newError := root.Error
		if log.Status == model.ApiCallStatusFailed {
			updates["status"] = log.Status
			updates["error_code"] = log.ErrorCode
			updates["error"] = log.Error
			newErrorCode = log.ErrorCode
			newError = log.Error
		} else if !(root.Status == model.ApiCallStatusFailed && (root.ErrorCode == "task_failed" || root.ErrorCode == "task_cancelled")) {
			updates["status"] = model.ApiCallStatusSucceeded
			updates["error_code"] = ""
			updates["error"] = ""
			newErrorCode = ""
			newError = ""
		}
		if log.UsageAvailable {
			updates["usage_available"] = true
			updates["input_tokens"] = log.InputTokens
			updates["output_tokens"] = log.OutputTokens
			updates["cached_tokens"] = log.CachedTokens
			updates["cache_write_tokens"] = log.CacheWriteTokens
		}
		if err := tx.Model(&model.ApiCallLog{}).Where("id = ?", root.ID).Updates(updates).Error; err != nil {
			return err
		}
		bytesDelta = int64(len(newErrorCode)+len(newError)) - int64(len(root.ErrorCode)+len(root.Error))
		merged = true
		return nil
	})
	return merged, bytesDelta, err
}

// MarkAPICallRootTerminalFailure atomically records an adapter-confirmed failure
// on the create root log under a row lock without overwriting existing error details.
func (r *Repository) MarkAPICallRootTerminalFailure(probe model.ApiCallLog, code, message, providerStatus string) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		query := r.asyncMediaAPICallRootQuery(tx, probe)
		if r.Dialect() == "postgres" {
			query = query.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		var root model.ApiCallLog
		if err := query.First(&root).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		changed := root.Status != model.ApiCallStatusFailed
		root.Status = model.ApiCallStatusFailed
		if root.ErrorCode == "" && code != "" {
			root.ErrorCode, changed = code, true
		}
		if root.Error == "" && message != "" {
			root.Error, changed = message, true
		}
		if root.ProviderStatus == "" && providerStatus != "" {
			root.ProviderStatus, changed = providerStatus, true
		}
		if !changed {
			return nil
		}
		return tx.Save(&root).Error
	})
}

// VideoAPICallRoot 保留旧调用面的兼容别名。
func (r *Repository) VideoAPICallRoot(log model.ApiCallLog) (*model.ApiCallLog, error) {
	log.Capability = "video"
	return r.AsyncMediaAPICallRoot(log)
}

// whereTimeRange compares instants. SQLite stores time.Time as offset text, so a
// lexicographic compare against a UTC bound hides records written after local
// midnight until the UTC date rolls forward.
func whereTimeRange(query *gorm.DB, column string, from, to time.Time) *gorm.DB {
	switch column {
	case "created_at", "api_call_logs.created_at":
	default:
		return query.Where("1 = 0")
	}
	if query.Dialector.Name() == "sqlite" {
		epochColumn := column + "_epoch"
		return query.Where(epochColumn+" >= ? AND "+epochColumn+" < ?", from.Unix(), to.Unix())
	}
	return query.Where(column+" >= ? AND "+column+" < ?", from, to)
}

func (r *Repository) apiCallLogQuery(filter AnalyticsFilter) *gorm.DB {
	query := whereTimeRange(r.db, "api_call_logs.created_at", filter.From, filter.To)
	if filter.UserID != "" {
		query = query.Where("api_call_logs.user_id = ?", filter.UserID)
	}
	if filter.Model != "" {
		query = query.Where("api_call_logs.model = ?", filter.Model)
	}
	if filter.ChannelID != "" {
		query = query.Where("api_call_logs.channel_id = ?", filter.ChannelID)
	}
	if filter.Capability != "" {
		query = query.Where("api_call_logs.capability = ?", filter.Capability)
	}
	return query
}

func (r *Repository) ModelPricings() ([]model.ModelPricing, error) {
	var items []model.ModelPricing
	return items, r.db.Order("model asc, capability asc").Find(&items).Error
}

func (r *Repository) ModelPricing(channelID string, modelName string, capability string) (*model.ModelPricing, error) {
	var pricing model.ModelPricing
	query := r.db.Where("model = ? AND capability = ?", modelName, capability)
	if channelID != "" {
		query = query.Where("channel_id IN ?", []string{channelID, ""}).Order("channel_id desc")
	} else {
		query = query.Where("channel_id = ?", "")
	}
	if err := query.First(&pricing).Error; err != nil {
		return nil, err
	}
	return &pricing, nil
}

func (r *Repository) ModelPricingByID(id string) (*model.ModelPricing, error) {
	var pricing model.ModelPricing
	if err := r.db.First(&pricing, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &pricing, nil
}

func (r *Repository) DeleteModelPricing(id string) error {
	return r.db.Delete(&model.ModelPricing{}, "id = ?", id).Error
}

func (r *Repository) CurrentQueuedTaskCount() (int64, error) {
	var count int64
	err := r.db.Model(&model.Task{}).Where("status IN ?", []model.TaskStatus{model.TaskStatusQueued, model.TaskStatusRunning}).Count(&count).Error
	return count, err
}
