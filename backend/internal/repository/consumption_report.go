package repository

import (
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm/clause"

	"yingce/backend/internal/model"
)

// ConsumptionLedgerRow 是消费日报需要的账本行；Capability 与 DisplayModel 来自关联订单。
type ConsumptionLedgerRow struct {
	ID                 string
	Type               model.CreditLedgerType
	AmountMicrocredits int64
	Model              string
	Scene              string
	Capability         string
	BillingOrderID     string
	CreatedAt          time.Time
}

// ConsumptionLedger 读取用户 [from, to) 内的消费与退回流水。
func (r *Repository) ConsumptionLedger(userID string, from, to time.Time) ([]ConsumptionLedgerRow, error) {
	rows := []ConsumptionLedgerRow{}
	err := r.db.Table("credit_ledger_entries AS l").
		Select("l.id, l.type, l.amount_microcredits, l.model, l.scene, COALESCE(o.capability, '') AS capability, l.billing_order_id, l.created_at").
		Joins("LEFT JOIN billing_orders o ON o.id = l.billing_order_id").
		Where("l.account_id = ? AND l.type IN ? AND l.created_at >= ? AND l.created_at < ?", model.PersonalCreditAccountID(userID), []model.CreditLedgerType{model.CreditLedgerConsume, model.CreditLedgerRefund}, from.UTC(), to.UTC()).
		Order("l.created_at ASC, l.id ASC").
		Scan(&rows).Error
	return rows, err
}

// ConsumptionLedgerPage 分页读取用户 [from, to) 内的消费与退回流水，控制单次内存峰值。
func (r *Repository) ConsumptionLedgerPage(userID string, from, to time.Time, offset, limit int) ([]ConsumptionLedgerRow, error) {
	if limit <= 0 {
		limit = 500
	}
	if offset < 0 {
		offset = 0
	}
	rows := []ConsumptionLedgerRow{}
	err := r.db.Table("credit_ledger_entries AS l").
		Select("l.id, l.type, l.amount_microcredits, l.model, l.scene, COALESCE(o.capability, '') AS capability, l.billing_order_id, l.created_at").
		Joins("LEFT JOIN billing_orders o ON o.id = l.billing_order_id").
		Where("l.account_id = ? AND l.type IN ? AND l.created_at >= ? AND l.created_at < ?", model.PersonalCreditAccountID(userID), []model.CreditLedgerType{model.CreditLedgerConsume, model.CreditLedgerRefund}, from.UTC(), to.UTC()).
		Order("l.created_at ASC, l.id ASC").
		Offset(offset).
		Limit(limit).
		Scan(&rows).Error
	return rows, err
}

// ConsumptionDailyNetTotals 用单次 SQL 聚合统计前 6 天各自净消费，避免拉取全周流水进内存。
func (r *Repository) ConsumptionDailyNetTotals(userID string, weekStart time.Time) ([6]int64, error) {
	var totals [6]int64
	args := make([]any, 0, 16)
	selectParts := make([]string, 0, 6)
	for i := 0; i < 6; i++ {
		dStart := weekStart.AddDate(0, 0, i).UTC()
		dEnd := weekStart.AddDate(0, 0, i+1).UTC()
		selectParts = append(selectParts, fmt.Sprintf("COALESCE(SUM(CASE WHEN created_at >= ? AND created_at < ? THEN -amount_microcredits ELSE 0 END), 0) AS d%d", i))
		args = append(args, dStart, dEnd)
	}
	var scanned struct {
		D0 int64 `gorm:"column:d0"`
		D1 int64 `gorm:"column:d1"`
		D2 int64 `gorm:"column:d2"`
		D3 int64 `gorm:"column:d3"`
		D4 int64 `gorm:"column:d4"`
		D5 int64 `gorm:"column:d5"`
	}
	err := r.db.Table("credit_ledger_entries").
		Select(strings.Join(selectParts, ", "), args...).
		Where("account_id = ? AND type IN ? AND created_at >= ? AND created_at < ?",
			model.PersonalCreditAccountID(userID),
			[]model.CreditLedgerType{model.CreditLedgerConsume, model.CreditLedgerRefund},
			weekStart.UTC(),
			weekStart.AddDate(0, 0, 6).UTC(),
		).
		Scan(&scanned).Error
	if err != nil {
		return totals, err
	}
	totals = [6]int64{scanned.D0, scanned.D1, scanned.D2, scanned.D3, scanned.D4, scanned.D5}
	return totals, nil
}

// ConsumptionReportCandidates 返回已订阅且 [from, to) 内有消费、今天尚未发送日报的用户。
func (r *Repository) ConsumptionReportCandidates(date string, from, to time.Time, limit int) ([]model.User, error) {
	users := []model.User{}
	err := r.db.Model(&model.User{}).
		Joins("JOIN user_notification_settings n ON n.user_id = users.id").
		Where("n.consumption_report_enabled = ? AND n.last_consumption_report_date <> ?", true, date).
		Where("users.status = ? AND users.email <> ''", model.UserStatusActive).
		Where("EXISTS (SELECT 1 FROM credit_ledger_entries l WHERE l.account_id = ('personal:' || users.id) AND l.type = ? AND l.created_at >= ? AND l.created_at < ?)", model.CreditLedgerConsume, from.UTC(), to.UTC()).
		Order("users.id").Limit(limit).Find(&users).Error
	return users, err
}

// ClaimConsumptionReport 用条件更新占用当天的发送名额；返回 false 表示其他实例已发送。
func (r *Repository) ClaimConsumptionReport(userID, date string) (bool, error) {
	result := r.db.Model(&model.UserNotificationSetting{}).
		Where("user_id = ? AND consumption_report_enabled = ? AND last_consumption_report_date <> ?", userID, true, date).
		Updates(map[string]any{"last_consumption_report_date": date, "updated_at": time.Now()})
	return result.RowsAffected == 1, result.Error
}

func (r *Repository) UserNotificationSetting(userID string) (*model.UserNotificationSetting, error) {
	setting := model.UserNotificationSetting{UserID: userID}
	err := r.db.Where("user_id = ?", userID).Limit(1).Find(&setting).Error
	return &setting, err
}

func (r *Repository) SaveConsumptionReportSubscription(userID string, enabled bool) (*model.UserNotificationSetting, error) {
	now := time.Now()
	setting := model.UserNotificationSetting{
		UserID:                   userID,
		ConsumptionReportEnabled: enabled,
		CreatedAt:                now,
		UpdatedAt:                now,
	}
	if err := r.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}},
		DoUpdates: clause.Assignments(map[string]any{"consumption_report_enabled": enabled, "updated_at": now}),
	}).Create(&setting).Error; err != nil {
		return nil, err
	}
	return r.UserNotificationSetting(userID)
}
