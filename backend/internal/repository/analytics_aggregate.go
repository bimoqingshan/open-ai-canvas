package repository

import (
	"time"

	"yingce/backend/internal/model"

	"gorm.io/gorm"
)

type AnalyticsCreateGroup struct {
	UserID, Model, Capability, Day          string
	Requests, Succeeded, Failed             int
	InputTokens, OutputTokens, CachedTokens int64
	UsageAvailable                          bool
	MediaCount, VideoSeconds                int
}

type AnalyticsDuration struct {
	Overall           bool
	Model, Capability string
	P50, P95          int64
}

// 用户、日期和模型的组合数不设截断；逐行消费分组，避免在服务内再攒一份完整结果。
func scanAnalyticsRows[T any](query *gorm.DB, visit func(T)) error {
	rows, err := query.Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var item T
		if err := query.ScanRows(rows, &item); err != nil {
			return err
		}
		visit(item)
	}
	return rows.Err()
}

func (r *Repository) analyticsCreateLogQuery(filter AnalyticsFilter) *gorm.DB {
	return r.apiCallLogQuery(filter).Model(&model.ApiCallLog{}).Where("request_kind = ?", "create")
}

// ScanAnalyticsCreateGroups 保留用户维度，供业务层与任务、日活记录做跨来源去重。
func (r *Repository) ScanAnalyticsCreateGroups(filter AnalyticsFilter, visit func(AnalyticsCreateGroup)) error {
	day := "strftime('%Y-%m-%d', created_at_epoch, 'unixepoch')"
	if r.Dialect() == "postgres" {
		day = "TO_CHAR(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD')"
	}
	query := r.analyticsCreateLogQuery(filter).
		Select("user_id, model, capability, "+day+` AS day,
			COUNT(*) AS requests,
			SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) AS succeeded,
			SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) AS failed,
			MAX(CASE WHEN usage_available THEN 1 ELSE 0 END) = 1 AS usage_available,
			SUM(CASE WHEN usage_available THEN input_tokens ELSE 0 END) AS input_tokens,
			SUM(CASE WHEN usage_available THEN output_tokens ELSE 0 END) AS output_tokens,
			SUM(CASE WHEN usage_available THEN cached_tokens ELSE 0 END) AS cached_tokens,
			SUM(media_count) AS media_count, SUM(video_seconds) AS video_seconds`,
			model.ApiCallStatusSucceeded, model.ApiCallStatusFailed).
		Group("user_id, model, capability, day")
	return scanAnalyticsRows(query, visit)
}

// AnalyticsCreateDurations 按毫秒计数后计算全局和各模型的累计频数。零基排名沿用
// round((n-1)*p)，以整数运算表示，避免按请求数展开样本或对高基数分布截断。
func (r *Repository) AnalyticsCreateDurations(filter AnalyticsFilter) ([]AnalyticsDuration, error) {
	buckets := r.analyticsCreateLogQuery(filter).
		Select(`COALESCE(NULLIF(model, ''), '未识别') AS model_name, COALESCE(capability, '') AS kind,
			COALESCE(duration_ms, 0) AS ms, COUNT(*) AS weight`).
		Group("model_name, kind, ms")
	var result []AnalyticsDuration
	err := r.db.Raw(`
		WITH buckets AS (?), series AS (
			SELECT 0 AS overall, model_name, kind, ms, weight FROM buckets
			UNION ALL
			SELECT 1, '', '', ms, SUM(weight) FROM buckets GROUP BY ms
		), ranks AS (
			SELECT overall, model_name, kind, ms,
				SUM(weight) OVER (PARTITION BY overall, model_name, kind ORDER BY ms) AS cumulative,
				CAST(SUM(weight) OVER (PARTITION BY overall, model_name, kind) AS BIGINT) AS total
			FROM series
		)
		SELECT overall = 1 AS overall, model_name AS model, kind AS capability,
			MIN(CASE WHEN cumulative > total / 2 THEN ms END) AS p50,
			MIN(CASE WHEN cumulative > ((total - 1) * 19 + 10) / 20 THEN ms END) AS p95
		FROM ranks GROUP BY overall, model_name, kind`, buckets).Scan(&result).Error
	return result, err
}

// SQLite 的时间列可能带不同时区；PostgreSQL 的历史记录不要求已回填 epoch。
func (r *Repository) scanAnalyticsLatest(query *gorm.DB, column string, visit func(string, time.Time)) error {
	type latestLog struct {
		ID          string
		LatestAt    time.Time
		LatestEpoch int64
	}
	sqlite := r.Dialect() == "sqlite"
	latest := "MAX(created_at) AS latest_at"
	if sqlite {
		latest = "MAX(created_at_epoch) AS latest_epoch"
	}
	query = query.Select(column + " AS id, " + latest).Group(column)
	return scanAnalyticsRows(query, func(row latestLog) {
		if sqlite {
			row.LatestAt = time.Unix(row.LatestEpoch, 0).UTC()
		}
		visit(row.ID, row.LatestAt)
	})
}

func (r *Repository) ScanAnalyticsCreateUsers(filter AnalyticsFilter, visit func(string, time.Time)) error {
	return r.scanAnalyticsLatest(r.analyticsCreateLogQuery(filter), "user_id", visit)
}

// 渠道筛选按任务的全部调用判定，轮询和下载也能关联任务，但不增加生成请求数。
func (r *Repository) ScanAnalyticsLogTasks(filter AnalyticsFilter, visit func(string, time.Time)) error {
	query := r.apiCallLogQuery(filter).Model(&model.ApiCallLog{}).Where("task_id <> ''")
	return r.scanAnalyticsLatest(query, "task_id", visit)
}

// 只有失败分类和计费去重依赖逐条日志，保留原始时间精度和相同时间下的 ID 顺序。
func (r *Repository) ScanAnalyticsLogDetails(filter AnalyticsFilter, visit func(model.ApiCallLog)) error {
	order := "created_at, id"
	if r.Dialect() == "sqlite" {
		order = "created_at_epoch, id"
	}
	query := r.apiCallLogQuery(filter).Model(&model.ApiCallLog{}).
		Select("id", "user_id", "channel_id", "model", "capability", "request_kind", "status", "status_code", "error_code", "error", "billing_order_id", "billable", "created_at").
		Where("(request_kind = ? AND status = ?) OR (billable = ? AND billing_order_id <> '')", "create", model.ApiCallStatusFailed, true).
		Order(order)
	return scanAnalyticsRows(query, visit)
}
