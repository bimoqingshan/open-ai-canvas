package repository

import (
	"time"

	"yingce/backend/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type CommunityWorkLikeState struct {
	LikeCount int64 `json:"likeCount"`
	Liked     bool  `json:"liked"`
}

func (r *Repository) CommunityWorkLikeState(id, userID string) (CommunityWorkLikeState, error) {
	return communityWorkLikeState(r.db, id, userID)
}

func communityWorkLikeState(db *gorm.DB, id, userID string) (CommunityWorkLikeState, error) {
	var state CommunityWorkLikeState
	err := db.Table("linghua_community_works AS work").
		Select(`(SELECT COUNT(*) FROM linghua_community_work_likes WHERE work_id = work.id) AS like_count,
			EXISTS (SELECT 1 FROM linghua_community_work_likes WHERE work_id = work.id AND user_id = ?) AS liked`, userID).
		Where("work.id = ? AND work.status = ?", id, model.CommunityWorkApproved).
		Take(&state).Error
	return state, err
}

func (r *Repository) SetCommunityWorkLike(id, userID string, liked bool) (CommunityWorkLikeState, error) {
	var state CommunityWorkLikeState
	err := r.db.Transaction(func(tx *gorm.DB) error {
		// PostgreSQL takes a SHARE lock on the work so concurrent likes do not serialize
		// against each other while still blocking concurrent work moderation/deletion.
		// SQLite acquires its write lock at the mutation.
		if r.Dialect() == "postgres" {
			var work model.CommunityWork
			if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Select("id").Take(&work, "id = ? AND status = ?", id, model.CommunityWorkApproved).Error; err != nil {
				return err
			}
		}
		if liked {
			result := tx.Exec(`INSERT INTO linghua_community_work_likes (work_id, user_id, created_at)
				SELECT id, ?, ? FROM linghua_community_works WHERE id = ? AND status = ?
				ON CONFLICT (work_id, user_id) DO NOTHING`, userID, time.Now().UTC(), id, model.CommunityWorkApproved)
			if result.Error != nil {
				return result.Error
			}
		} else if err := tx.Delete(&model.CommunityWorkLike{}, "work_id = ? AND user_id = ?", id, userID).Error; err != nil {
			return err
		}
		var err error
		state, err = communityWorkLikeState(tx, id, userID)
		return err
	})
	return state, err
}

func (r *Repository) RecordCommunityProcessView(workID, userID string, viewedAt time.Time) error {
	return r.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "work_id"}, {Name: "user_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"viewed_at"}),
		Where:     clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: "excluded.viewed_at > linghua_community_process_views.viewed_at"}}},
	}).Create(&model.CommunityProcessView{WorkID: workID, UserID: userID, ViewedAt: viewedAt}).Error
}

type CommunityActivityRow struct {
	model.CommunityWork `gorm:"embedded"`
	OccurredAt          time.Time
}

func (r *Repository) CommunityActivity(userID string, history bool, offset, limit int) ([]CommunityActivityRow, error) {
	query := r.db.Table("linghua_community_works AS work").Where("work.status = ? AND activity.user_id = ?", model.CommunityWorkApproved, userID)
	if history {
		query = query.Joins("JOIN linghua_community_process_views AS activity ON activity.work_id = work.id").
			Joins("JOIN canvas_shares AS share ON share.user_id = work.user_id AND share.project_id = work.canvas_project_id").
			Joins("JOIN canvas_projects AS project ON project.user_id = work.user_id AND project.id = work.canvas_project_id").
			Where("work.public_canvas AND share.enabled AND share.token_cipher <> '' AND (share.expires_at IS NULL OR share.expires_at > ?)", time.Now().UTC()).
			Select("work.*, activity.viewed_at AS occurred_at")
	} else {
		query = query.Joins("JOIN linghua_community_work_likes AS activity ON activity.work_id = work.id").
			Select("work.*, activity.created_at AS occurred_at")
	}
	var rows []CommunityActivityRow
	err := query.Order("occurred_at DESC, work.id DESC").Offset(offset).Limit(limit).Find(&rows).Error
	return rows, err
}
