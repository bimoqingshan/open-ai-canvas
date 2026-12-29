// 积分调整与兑换码批次。

package repository

import (
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"yingce/backend/internal/model"
)

func (r *Repository) AdjustCredits(userID string, actorUserID string, amount int64, note string) (*model.CreditAccount, error) {
	var account model.CreditAccount
	err := r.db.Transaction(func(tx *gorm.DB) error {
		account = model.CreditAccount{UserID: userID}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&account).Error; err != nil {
			return err
		}
		if amount < 0 {
			var locked model.CreditAccount
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, "user_id = ?", userID).Error; err != nil {
				return err
			}
			if err := debitGeneralCredits(tx, locked, -amount); err != nil {
				return err
			}
		} else {
			// 管理员加分无法确定来源，允许分次偿还历史欠款。
			if amount > maxPaymentCreditBalance {
				return ErrBillingChargeLimit
			}
			updated := tx.Model(&model.CreditAccount{}).
				Where("user_id = ? AND available_microcredits <= ?", userID, maxPaymentCreditBalance-amount).
				Updates(map[string]any{
					"available_microcredits":        gorm.Expr("available_microcredits + ?", amount),
					"legacy_available_microcredits": gorm.Expr(legacyAvailableSQL+" + ?", amount),
					"version":                       gorm.Expr("version + 1"), "updated_at": time.Now(),
				})
			if updated.Error != nil {
				return updated.Error
			}
			if updated.RowsAffected != 1 {
				return ErrBillingChargeLimit
			}
		}
		var persistedAccount model.CreditAccount
		if err := tx.Where("user_id = ?", userID).Take(&persistedAccount).Error; err != nil {
			return err
		}
		account = persistedAccount
		entryType := model.CreditLedgerAdminAdjust
		if amount > 0 {
			entryType = model.CreditLedgerAdminGrant
		}
		return tx.Create(&model.CreditLedgerEntry{
			ID:                         newRepositoryID(),
			AccountID:                  account.ID,
			UserID:                     userID,
			Type:                       entryType,
			AmountMicrocredits:         amount,
			AvailableDeltaMicrocredits: amount,
			AvailableAfterMicrocredits: account.AvailableMicrocredits,
			ReservedAfterMicrocredits:  account.ReservedMicrocredits,
			ActorUserID:                actorUserID,
			Note:                       note,
		}).Error
	})
	return &account, err
}

func (r *Repository) CreateRedeemBatch(batch *model.RedeemBatch, codes []model.RedeemCode) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(batch).Error; err != nil {
			return err
		}
		return tx.CreateInBatches(&codes, 200).Error
	})
}

func (r *Repository) AdminRedeemBatches(keyword string, validity string, limit int, offset int) ([]model.RedeemBatch, int64, error) {
	var items []model.RedeemBatch
	var total int64
	query := r.db.Model(&model.RedeemBatch{})
	if value := strings.TrimSpace(keyword); value != "" {
		pattern := "%" + escapeLikeValue(strings.ToLower(value)) + "%"
		query = query.Where("lower(note) LIKE ? ESCAPE '\\' OR CAST(amount_microcredits AS TEXT) LIKE ? ESCAPE '\\' OR CAST(count AS TEXT) LIKE ? ESCAPE '\\'", pattern, pattern, pattern)
	}
	if validity == "active" {
		query = query.Where("expires_at IS NULL OR expires_at > ?", time.Now())
	} else if validity == "expired" {
		query = query.Where("expires_at IS NOT NULL AND expires_at <= ?", time.Now())
	}
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	if err := query.Order("created_at desc").Limit(limit).Offset(offset).Find(&items).Error; err != nil {
		return nil, 0, err
	}
	if len(items) == 0 {
		return items, total, nil
	}
	batchIDs := make([]string, 0, len(items))
	indexByID := make(map[string]int, len(items))
	for i := range items {
		batchIDs = append(batchIDs, items[i].ID)
		indexByID[items[i].ID] = i
	}
	type batchCounts struct {
		BatchID        string
		AvailableCount int64
		RedeemedCount  int64
		DisabledCount  int64
		ExpiredCount   int64
	}
	now := time.Now()
	var counts []batchCounts
	if err := r.db.Model(&model.RedeemCode{}).
		Select(
			`batch_id,
			COALESCE(SUM(CASE WHEN status = 'unused' AND (expires_at IS NULL OR expires_at > ?) THEN 1 ELSE 0 END), 0) AS available_count,
			COALESCE(SUM(CASE WHEN status = 'redeemed' THEN 1 ELSE 0 END), 0) AS redeemed_count,
			COALESCE(SUM(CASE WHEN status = 'disabled' THEN 1 ELSE 0 END), 0) AS disabled_count,
			COALESCE(SUM(CASE WHEN status = 'unused' AND expires_at IS NOT NULL AND expires_at <= ? THEN 1 ELSE 0 END), 0) AS expired_count`,
			now, now,
		).
		Where("batch_id IN ?", batchIDs).
		Group("batch_id").
		Scan(&counts).Error; err != nil {
		return nil, 0, err
	}
	for _, row := range counts {
		if idx, ok := indexByID[row.BatchID]; ok {
			items[idx].AvailableCount = row.AvailableCount
			items[idx].RedeemedCount = row.RedeemedCount
			items[idx].DisabledCount = row.DisabledCount
			items[idx].ExpiredCount = row.ExpiredCount
		}
	}
	return items, total, nil
}

func (r *Repository) RedeemBatch(id string) (*model.RedeemBatch, error) {
	var batch model.RedeemBatch
	now := time.Now()
	query := r.db.Model(&model.RedeemBatch{}).Select(`redeem_batches.*,
		(SELECT COUNT(*) FROM redeem_codes rc WHERE rc.batch_id = redeem_batches.id AND rc.status = 'unused' AND (rc.expires_at IS NULL OR rc.expires_at > ?)) AS available_count,
		(SELECT COUNT(*) FROM redeem_codes rc WHERE rc.batch_id = redeem_batches.id AND rc.status = 'redeemed') AS redeemed_count,
		(SELECT COUNT(*) FROM redeem_codes rc WHERE rc.batch_id = redeem_batches.id AND rc.status = 'disabled') AS disabled_count,
		(SELECT COUNT(*) FROM redeem_codes rc WHERE rc.batch_id = redeem_batches.id AND rc.status = 'unused' AND rc.expires_at IS NOT NULL AND rc.expires_at <= ?) AS expired_count`, now, now)
	if err := query.First(&batch, "redeem_batches.id = ?", id).Error; err != nil {
		return nil, err
	}
	return &batch, nil
}

func (r *Repository) AdminRedeemCodes(batchID string, status string, limit int, offset int) ([]AdminRedeemCodeRow, int64, error) {
	var items []AdminRedeemCodeRow
	var total int64
	query := r.db.Model(&model.RedeemCode{}).Where("redeem_codes.batch_id = ?", batchID)
	now := time.Now()
	switch status {
	case "available":
		query = query.Where("redeem_codes.status = ? AND (redeem_codes.expires_at IS NULL OR redeem_codes.expires_at > ?)", model.RedeemCodeUnused, now)
	case "redeemed":
		query = query.Where("redeem_codes.status = ?", model.RedeemCodeRedeemed)
	case "disabled":
		query = query.Where("redeem_codes.status = ?", model.RedeemCodeDisabled)
	case "expired":
		query = query.Where("redeem_codes.status = ? AND redeem_codes.expires_at IS NOT NULL AND redeem_codes.expires_at <= ?", model.RedeemCodeUnused, now)
	}
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	err := query.Select("redeem_codes.*, users.username AS redeemed_username, users.display_name AS redeemed_display_name").
		Joins("LEFT JOIN users ON users.id = redeem_codes.redeemed_by").
		Order("redeem_codes.created_at asc, redeem_codes.id asc").Limit(limit).Offset(offset).Scan(&items).Error
	return items, total, err
}

func (r *Repository) RedeemCode(userID string, codeHash string, redeemedIP string) (*model.CreditAccount, error) {
	var account model.CreditAccount
	err := r.db.Transaction(func(tx *gorm.DB) error {
		// 先创建并锁定当前用户积分账户行，使同一用户的并发兑换严格串行，防止绕过单批次限兑校验。
		account = model.CreditAccount{UserID: userID}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&account).Error; err != nil {
			return err
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&account, "user_id = ?", userID).Error; err != nil {
			return err
		}
		var code model.RedeemCode
		if err := tx.First(&code, "code_hash = ?", codeHash).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrRedeemCodeInvalid
			}
			return err
		}
		now := time.Now()
		if code.Status != model.RedeemCodeUnused || (code.ExpiresAt != nil && !code.ExpiresAt.After(now)) {
			return ErrRedeemCodeInvalid
		}
		allowedCapability := model.RedeemCapabilityAll
		if code.BatchID != "" {
			var batch model.RedeemBatch
			if err := tx.Select("id, one_per_user, allowed_capability").First(&batch, "id = ?", code.BatchID).Error; err != nil {
				if !errors.Is(err, gorm.ErrRecordNotFound) {
					return err
				}
			} else {
				allowedCapability = strings.ToLower(strings.TrimSpace(batch.AllowedCapability))
				if batch.OnePerUser {
					var redeemedCount int64
					if err := tx.Model(&model.RedeemCode{}).
						Where("batch_id = ? AND status = ? AND redeemed_by = ?", code.BatchID, model.RedeemCodeRedeemed, userID).
						Count(&redeemedCount).Error; err != nil {
						return err
					}
					if redeemedCount > 0 {
						return ErrRedeemBatchAlreadyRedeemed
					}
				}
			}
		}
		query := tx.Model(&model.RedeemCode{}).Where("id = ? AND status = ?", code.ID, model.RedeemCodeUnused)
		if code.ExpiresAt != nil {
			query = query.Where("expires_at > ?", now)
		}
		updated := query.Updates(map[string]any{"status": model.RedeemCodeRedeemed, "redeemed_by": userID, "redeemed_at": &now, "redeemed_ip": redeemedIP, "updated_at": now})
		if updated.Error != nil {
			return updated.Error
		}
		if updated.RowsAffected != 1 {
			return ErrRedeemCodeInvalid
		}
		balanceColumn := "available_microcredits"
		generalDelta := code.AmountMicrocredits
		note := "兑换码充值"
		switch allowedCapability {
		case model.RedeemCapabilityImage:
			balanceColumn = "image_available_microcredits"
			generalDelta = 0
			note = "兑换码充值（仅限图片）"
		case model.RedeemCapabilityVideo:
			balanceColumn = "video_available_microcredits"
			generalDelta = 0
			note = "兑换码充值（仅限视频）"
		}
		if code.AmountMicrocredits < 0 || code.AmountMicrocredits > maxPaymentCreditBalance {
			return ErrBillingChargeLimit
		}
		updates := map[string]any{
			balanceColumn: gorm.Expr(balanceColumn+" + ?", code.AmountMicrocredits),
			"version":     gorm.Expr("version + 1"),
			"updated_at":  now,
		}
		if generalDelta > 0 {
			updates["legacy_available_microcredits"] = gorm.Expr(legacyAvailableSQL+" + ?", generalDelta)
		}
		creditUpdate := tx.Model(&model.CreditAccount{}).
			Where("user_id = ? AND "+balanceColumn+" <= ?", userID, maxPaymentCreditBalance-code.AmountMicrocredits).
			Updates(updates)
		if creditUpdate.Error != nil {
			return creditUpdate.Error
		}
		if creditUpdate.RowsAffected != 1 {
			return ErrBillingChargeLimit
		}
		if err := tx.First(&account, "user_id = ?", userID).Error; err != nil {
			return err
		}
		return tx.Create(&model.CreditLedgerEntry{
			ID:                         newRepositoryID(),
			UserID:                     userID,
			Type:                       model.CreditLedgerRedeem,
			AmountMicrocredits:         code.AmountMicrocredits,
			AvailableDeltaMicrocredits: generalDelta,
			AvailableAfterMicrocredits: account.AvailableMicrocredits,
			ReservedAfterMicrocredits:  account.ReservedMicrocredits,
			RedeemCodeID:               code.ID,
			Note:                       note,
		}).Error
	})
	return &account, err
}
