package repository

import (
	"time"

	"yingce/backend/internal/model"

	"gorm.io/gorm"
)

func revokeAllExternalAccessTokensTx(tx *gorm.DB, userIDs []string, now time.Time) error {
	if tx == nil || len(userIDs) == 0 {
		return nil
	}
	if !tx.Migrator().HasTable(&model.ExternalAccessToken{}) {
		return nil
	}
	return tx.Model(&model.ExternalAccessToken{}).
		Where("user_id IN ? AND revoked_at IS NULL", userIDs).
		Updates(map[string]any{"revoked_at": now, "updated_at": now}).Error
}

func (r *Repository) ListExternalAccessTokens(userID string) ([]model.ExternalAccessToken, error) {
	var items []model.ExternalAccessToken
	err := r.db.Where("user_id = ?", userID).Order("created_at DESC").Find(&items).Error
	return items, err
}

func (r *Repository) CountActiveExternalAccessTokens(userID string, now time.Time) (int64, error) {
	var count int64
	err := r.db.Model(&model.ExternalAccessToken{}).
		Where("user_id = ? AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)", userID, now).
		Count(&count).Error
	return count, err
}

func (r *Repository) CreateExternalAccessToken(token *model.ExternalAccessToken) error {
	return r.db.Create(token).Error
}

func (r *Repository) ExternalAccessTokenByHash(hash string) (*model.ExternalAccessToken, error) {
	var token model.ExternalAccessToken
	if err := r.db.First(&token, "token_hash = ?", hash).Error; err != nil {
		return nil, err
	}
	return &token, nil
}

func (r *Repository) ExternalAccessTokenByID(userID string, id string) (*model.ExternalAccessToken, error) {
	var token model.ExternalAccessToken
	if err := r.db.First(&token, "user_id = ? AND id = ?", userID, id).Error; err != nil {
		return nil, err
	}
	return &token, nil
}

func (r *Repository) RevokeExternalAccessToken(userID string, id string, revokedAt time.Time) (bool, error) {
	result := r.db.Model(&model.ExternalAccessToken{}).
		Where("user_id = ? AND id = ? AND revoked_at IS NULL", userID, id).
		Updates(map[string]any{"revoked_at": revokedAt, "updated_at": revokedAt})
	return result.RowsAffected > 0, result.Error
}

func (r *Repository) DeleteExternalAccessToken(userID string, id string) (bool, error) {
	result := r.db.Where("user_id = ? AND id = ?", userID, id).Delete(&model.ExternalAccessToken{})
	return result.RowsAffected > 0, result.Error
}

func (r *Repository) TouchExternalAccessTokenUsage(id string, usedAt time.Time, ip string) error {
	return r.db.Model(&model.ExternalAccessToken{}).
		Where("id = ?", id).
		Updates(map[string]any{"last_used_at": usedAt, "last_used_ip": ip}).Error
}
