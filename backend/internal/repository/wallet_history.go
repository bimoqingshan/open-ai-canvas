package repository

import (
	"time"

	"yingce/backend/internal/model"

	"gorm.io/gorm"
)

// WalletHistoryEntry is a read projection: one billing order or one standalone credit entry.
type WalletHistoryEntry struct {
	ID                   string              `json:"id"`
	Type                 string              `json:"type"`
	AmountMicrocredits   int64               `json:"amountMicrocredits"`
	Model                string              `json:"model,omitempty"`
	Scene                string              `json:"scene,omitempty"`
	Note                 string              `json:"note,omitempty"`
	CreatedAt            time.Time           `json:"createdAt"`
	BillingOrderID       string              `json:"billingOrderId,omitempty"`
	BillingStatus        model.BillingStatus `json:"billingStatus,omitempty"`
	ReservedMicrocredits int64               `json:"reservedMicrocredits"`
	ChargedMicrocredits  int64               `json:"chargedMicrocredits"`
	RefundedMicrocredits int64               `json:"refundedMicrocredits"`
	PaymentProviderID    string              `json:"paymentProviderId,omitempty"`
	PaymentProviderName  string              `json:"paymentProviderName,omitempty" gorm:"-"`
}

func (r *Repository) WalletHistory(userID string, entryType string, limit int, offset int) ([]WalletHistoryEntry, int64, error) {
	accountID := model.PersonalCreditAccountID(userID)
	applyLedgerFilter := func(q *gorm.DB) *gorm.DB {
		q = q.Where("credit_ledger_entries.account_id = ? AND credit_ledger_entries.billing_order_id = ? AND credit_ledger_entries.type <> ?", accountID, "", model.CreditLedgerReserve)
		switch entryType {
		case "income":
			return q.Where("(credit_ledger_entries.type IN ? OR (credit_ledger_entries.type = ? AND credit_ledger_entries.amount_microcredits > 0))", []model.CreditLedgerType{
				model.CreditLedgerRedeem, model.CreditLedgerPaymentTopup, model.CreditLedgerMembershipBonus, model.CreditLedgerAdminGrant,
				model.CreditLedgerAdminAdjust, model.CreditLedgerSignupBonus, model.CreditLedgerCheckinBonus, model.CreditLedgerReferral,
			}, model.CreditLedgerTeamTransfer)
		case "expenses":
			return q.Where("(credit_ledger_entries.type IN ? OR (credit_ledger_entries.type = ? AND credit_ledger_entries.amount_microcredits < 0))", []model.CreditLedgerType{model.CreditLedgerConsume, model.CreditLedgerRefund}, model.CreditLedgerTeamTransfer)
		case "consume":
			return q.Where("credit_ledger_entries.type = ?", model.CreditLedgerConsume)
		case "refund":
			return q.Where("credit_ledger_entries.type = ?", model.CreditLedgerRefund)
		default:
			return q
		}
	}

	includeOrders := entryType != "income"
	applyOrdersFilter := func(q *gorm.DB) *gorm.DB {
		q = q.Where("billing_account_id = ?", accountID)
		switch entryType {
		case "consume":
			return q.Where("status = ?", model.BillingStatusSettled)
		case "refund":
			return q.Where("status = ?", model.BillingStatusRefunded)
		default:
			return q
		}
	}

	// Count ledger and billing orders separately using their indexed filters
	// instead of executing a full UNION ALL materialization just for COUNT(*).
	var ledgerCount int64
	if err := applyLedgerFilter(r.db.Model(&model.CreditLedgerEntry{})).Count(&ledgerCount).Error; err != nil {
		return nil, 0, err
	}
	var ordersCount int64
	if includeOrders {
		if err := applyOrdersFilter(r.db.Model(&model.BillingOrder{})).Count(&ordersCount).Error; err != nil {
			return nil, 0, err
		}
	}
	total := ledgerCount + ordersCount
	items := make([]WalletHistoryEntry, 0)
	if total == 0 || (offset > 0 && int64(offset) >= total) {
		return items, total, nil
	}

	ledger := applyLedgerFilter(r.db.Model(&model.CreditLedgerEntry{}).
		Select(`credit_ledger_entries.id, credit_ledger_entries.type, amount_microcredits, model, scene, note, credit_ledger_entries.created_at,
			'' AS billing_order_id, '' AS billing_status, 0 AS reserved_microcredits,
			0 AS charged_microcredits, 0 AS refunded_microcredits, COALESCE(payment_orders.provider_id, '') AS payment_provider_id`).
		Joins("LEFT JOIN payment_orders ON payment_orders.id = credit_ledger_entries.payment_order_id AND payment_orders.user_id = credit_ledger_entries.user_id"))

	if !includeOrders {
		err := ledger.Order("credit_ledger_entries.created_at DESC, credit_ledger_entries.id DESC").Limit(limit).Offset(offset).Find(&items).Error
		return items, total, err
	}

	branchLimit := limit + offset
	if branchLimit <= 0 {
		branchLimit = limit
	}
	ledgerBranch := ledger
	ordersBranch := applyOrdersFilter(r.db.Model(&model.BillingOrder{}).
		Select(`id, 'billing' AS type, 0 AS amount_microcredits, model, scene,
			CASE WHEN status = 'settled' THEN '' ELSE error END AS note,
			created_at, id AS billing_order_id, status AS billing_status,
			reserved_amount_microcredits AS reserved_microcredits,
			actual_amount_microcredits AS charged_microcredits,
			refunded_amount_microcredits AS refunded_microcredits, '' AS payment_provider_id`))
	if branchLimit > 0 {
		// Push ORDER BY + LIMIT (limit+offset) into each UNION ALL branch wrapped as
		// a derived table (SQLite/PostgreSQL standard syntax) so neither branch ever
		// scans or sorts the user's entire ledger history just to return one page.
		ledgerTop := ledger.Order("credit_ledger_entries.created_at DESC, credit_ledger_entries.id DESC").Limit(branchLimit)
		ordersTop := ordersBranch.Order("created_at DESC, id DESC").Limit(branchLimit)
		ledgerBranch = r.db.Table("(?) AS wallet_ledger_top", ledgerTop)
		ordersBranch = r.db.Table("(?) AS wallet_orders_top", ordersTop)
	}

	// Paginate the order projection, not raw ledger rows: a release must never land on another page.
	query := r.db.Table("(? UNION ALL ?) AS wallet_history", ledgerBranch, ordersBranch)
	if err := query.Order("created_at DESC, id DESC").Limit(limit).Offset(offset).Find(&items).Error; err != nil {
		return nil, 0, err
	}
	if err := r.hydrateSettledBillingNotes(userID, items); err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

// hydrateSettledBillingNotes batch-loads the latest consume ledger note for settled
// billing orders on the current page instead of running a correlated subquery per row.
func (r *Repository) hydrateSettledBillingNotes(userID string, items []WalletHistoryEntry) error {
	seen := make(map[string]struct{})
	settledOrderIDs := make([]string, 0)
	for i := range items {
		if items[i].Type != "billing" || items[i].BillingStatus != model.BillingStatusSettled || items[i].BillingOrderID == "" {
			continue
		}
		if _, exists := seen[items[i].BillingOrderID]; exists {
			continue
		}
		seen[items[i].BillingOrderID] = struct{}{}
		settledOrderIDs = append(settledOrderIDs, items[i].BillingOrderID)
	}
	if len(settledOrderIDs) == 0 {
		return nil
	}
	noteByOrderID := make(map[string]string, len(settledOrderIDs))
	type consumeNoteRow struct {
		BillingOrderID string
		Note           string
	}
	for start := 0; start < len(settledOrderIDs); start += billingOrderIDChunkSize {
		end := start + billingOrderIDChunkSize
		if end > len(settledOrderIDs) {
			end = len(settledOrderIDs)
		}
		var rows []consumeNoteRow
		if err := r.db.Model(&model.CreditLedgerEntry{}).
			Select("billing_order_id", "note").
			Where("billing_order_id IN ? AND user_id = ? AND type = ?", settledOrderIDs[start:end], userID, model.CreditLedgerConsume).
			Order("created_at DESC, id DESC").
			Find(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			if _, exists := noteByOrderID[row.BillingOrderID]; !exists {
				noteByOrderID[row.BillingOrderID] = row.Note
			}
		}
	}
	for i := range items {
		if items[i].Type == "billing" && items[i].BillingStatus == model.BillingStatusSettled && items[i].BillingOrderID != "" {
			items[i].Note = noteByOrderID[items[i].BillingOrderID]
		}
	}
	return nil
}
