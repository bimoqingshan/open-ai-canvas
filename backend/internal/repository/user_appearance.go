package repository

import (
	"slices"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"yingce/backend/internal/model"
)

func (r *Repository) UserAppearance(userID string) (model.UserAppearance, error) {
	var value model.UserAppearance
	err := r.db.Where("user_id = ?", userID).Limit(1).Find(&value).Error
	return value, err
}

func (r *Repository) assistantResourceReferences(userID string, resourceIDs []string) ([]ResourceDirectReference, error) {
	appearance, err := r.UserAppearance(userID)
	if err != nil {
		return nil, err
	}
	if appearance.AssistantResourceID == "" || !slices.Contains(resourceIDs, appearance.AssistantResourceID) {
		return nil, nil
	}
	return []ResourceDirectReference{{Kind: "个人外观", ID: userID, Title: "助手形象", ResourceID: appearance.AssistantResourceID}}, nil
}

func (r *Repository) SaveUserAppearance(value *model.UserAppearance) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := lockProfileUser(tx, value.UserID); err != nil {
			return err
		}
		var user model.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").First(&user, "id = ? AND status = ?", value.UserID, model.UserStatusActive).Error; err != nil {
			return err
		}
		// 与清理事务共用资源行锁，避免校验后才被删除的文件成为新形象。
		if id := value.AssistantResourceID; id != "" {
			var resource model.Resource
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").First(&resource, "id = ? AND user_id = ? AND status = ?", id, value.UserID, model.ResourceStatusReady).Error; err != nil {
				return err
			}
		}
		return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "user_id"}}, DoUpdates: clause.AssignmentColumns([]string{"assistant_resource_id", "assistant_avatar_json", "updated_at"})}).Create(value).Error
	})
}
