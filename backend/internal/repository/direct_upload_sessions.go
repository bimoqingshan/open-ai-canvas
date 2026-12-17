package repository

import (
	"errors"
	"time"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
)

func (r *Repository) CreateDirectUploadSession(sess *model.DirectUploadSession) error {
	if sess == nil || !hasTableCached(r.db, &model.DirectUploadSession{}) {
		return nil
	}
	return r.db.Create(sess).Error
}

func (r *Repository) DeleteDirectUploadSession(id string) error {
	if id == "" || !hasTableCached(r.db, &model.DirectUploadSession{}) {
		return nil
	}
	return r.db.Delete(&model.DirectUploadSession{}, "id = ?", id).Error
}

func (r *Repository) MarkDirectUploadSessionFinalized(id string) error {
	if id == "" || !hasTableCached(r.db, &model.DirectUploadSession{}) {
		return nil
	}
	return r.db.Model(&model.DirectUploadSession{}).
		Where("id = ?", id).
		Updates(map[string]any{"multipart": false, "s3_upload_id": ""}).Error
}

func (r *Repository) DirectUploadSessionForUser(userID, id string) (*model.DirectUploadSession, error) {
	if userID == "" || id == "" || !hasTableCached(r.db, &model.DirectUploadSession{}) {
		return nil, gorm.ErrRecordNotFound
	}
	var sess model.DirectUploadSession
	if err := r.db.First(&sess, "id = ? AND user_id = ?", id, userID).Error; err != nil {
		return nil, err
	}
	return &sess, nil
}

func (r *Repository) ExpiredDirectUploadSessions(now time.Time, limit int) ([]model.DirectUploadSession, error) {
	if !hasTableCached(r.db, &model.DirectUploadSession{}) {
		return nil, nil
	}
	if limit <= 0 {
		limit = 50
	}
	var sessions []model.DirectUploadSession
	err := r.db.Where("expires_at <= ? AND (next_attempt_at IS NULL OR next_attempt_at <= ?)", now, now).
		Order("COALESCE(next_attempt_at, expires_at) asc, expires_at asc").
		Limit(limit).
		Find(&sessions).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return sessions, err
}

func (r *Repository) DeferDirectUploadSessionCleanup(id string, attempts int, nextAttemptAt time.Time) error {
	if id == "" || !hasTableCached(r.db, &model.DirectUploadSession{}) {
		return nil
	}
	return r.db.Model(&model.DirectUploadSession{}).
		Where("id = ?", id).
		Updates(map[string]any{"cleanup_attempts": attempts, "next_attempt_at": nextAttemptAt}).Error
}
