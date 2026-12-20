package repository

import (
	"errors"
	"sort"

	"yingce/backend/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrAdminResourceDeleteChanged = errors.New("待删除的资源已变化，请刷新后重试")
var ErrAdminResourceStillReferenced = errors.New("资源仍被引用，无法删除")
var ErrAdminResourceAuditMismatch = errors.New("资源删除记录不一致，请刷新后重试")

func (r *Repository) AdminResourcesByIDs(ids []string) ([]model.Resource, error) {
	if len(ids) == 0 {
		return []model.Resource{}, nil
	}
	var resources []model.Resource
	err := r.db.Where("id IN ?", ids).Find(&resources).Error
	return resources, err
}

func (r *Repository) AnnouncementResourceReferences(resourceIDs []string) ([]ResourceDirectReference, error) {
	if len(resourceIDs) == 0 {
		return []ResourceDirectReference{}, nil
	}
	var announcements []model.Announcement
	if err := r.db.Where("image_resource_id IN ?", resourceIDs).Find(&announcements).Error; err != nil {
		return nil, err
	}
	result := make([]ResourceDirectReference, 0, len(announcements))
	for _, announcement := range announcements {
		result = append(result, ResourceDirectReference{Kind: "公告", ID: announcement.ID, Title: announcement.Title, ResourceID: announcement.ImageResourceID})
	}
	return result, nil
}

func (r *Repository) DeleteAdminResources(resources []model.Resource, deletionJobs []model.ResourceDeletionJob, audits []model.AdminAuditEvent) error {
	if len(resources) == 0 {
		return nil
	}
	if len(audits) != len(resources) {
		return ErrAdminResourceAuditMismatch
	}
	resourceIDs := make([]string, 0, len(resources))
	ownerSet := make(map[string]struct{}, len(resources))
	for _, resource := range resources {
		resourceIDs = append(resourceIDs, resource.ID)
		if resource.UserID != "" {
			ownerSet[resource.UserID] = struct{}{}
		}
	}
	ownerIDs := make([]string, 0, len(ownerSet))
	for ownerID := range ownerSet {
		ownerIDs = append(ownerIDs, ownerID)
	}
	sort.Strings(ownerIDs)
	return r.db.Transaction(func(tx *gorm.DB) error {
		// Mirror DeleteDetachedResources: serialize against per-user upload/storage mutations on PostgreSQL.
		for _, ownerID := range ownerIDs {
			if err := lockUploadStorage(tx, ownerID); err != nil {
				return err
			}
		}
		var current []model.Resource
		query := tx.Where("id IN ?", resourceIDs).Order("id")
		if r.Dialect() == "postgres" {
			query = query.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		if err := query.Find(&current).Error; err != nil {
			return err
		}
		if len(current) != len(resources) {
			return ErrAdminResourceDeleteChanged
		}
		if err := New(tx).RequireNoCanvasHistoryReferences(resourceIDs); err != nil {
			return err
		}
		if err := requireNoDeleteResourceReferences(tx, current, resourceIDs, false, ErrAdminResourceStillReferenced); err != nil {
			return err
		}
		if err := tx.Where("resource_id IN ?", resourceIDs).Delete(&model.ArkPrivateAssetBinding{}).Error; err != nil {
			return err
		}
		if err := tx.Where("resource_id IN ?", resourceIDs).Delete(&model.AnnouncementImageDraft{}).Error; err != nil {
			return err
		}
		if len(deletionJobs) > 0 {
			if err := tx.Create(&deletionJobs).Error; err != nil {
				return err
			}
		}
		deleted := tx.Where("id IN ?", resourceIDs).Delete(&model.Resource{})
		if deleted.Error != nil {
			return deleted.Error
		}
		if deleted.RowsAffected != int64(len(resourceIDs)) {
			return ErrAdminResourceDeleteChanged
		}
		if len(audits) > 0 {
			if err := tx.Create(&audits).Error; err != nil {
				return err
			}
		}
		return nil
	})
}
