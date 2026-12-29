package repository

import (
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
)

// 媒体尺寸补探测的持久化：资源行只在尺寸仍未知时写入，素材文档以读取时的 payload 做 CAS，
// 两者重复执行都是幂等的，并发的用户编辑不会被覆盖。

// 先锁定物理对象，再写资源行，与迁移事务保持相同的加锁顺序。
func readyResourceForMediaRepair(tx *gorm.DB, userID, id string) (*model.Resource, error) {
	var resource model.Resource
	if err := tx.Select("id", "object_id").First(&resource, "id = ? AND user_id = ? AND status = ?", id, userID, model.ResourceStatusReady).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	resource.ObjectID = strings.TrimSpace(resource.ObjectID)
	if resource.ObjectID != "" {
		if err := lockReadyResourceObject(tx, resource.ObjectID); err != nil {
			if errors.Is(err, ErrResourceObjectUnavailable) {
				return nil, nil
			}
			return nil, err
		}
	}
	return &resource, nil
}

// UpdateUnknownResourceDimensions 只为尺寸仍未知（≤0）的就绪资源写入探测到的宽高。
// 已绑定物理对象时，尺寸的权威记录在 resource_objects：先在对象锁内写入对象，再让业务行跟随，
// 否则读取会被对象快照覆盖，修补结果对调用方不可见。已迁移或回收中的对象不写入，返回 false。
func (r *Repository) UpdateUnknownResourceDimensions(userID string, id string, width int, height int) (bool, error) {
	updated := false
	err := r.db.Transaction(func(tx *gorm.DB) error {
		resource, err := readyResourceForMediaRepair(tx, userID, id)
		if err != nil || resource == nil {
			return err
		}
		writeWidth, writeHeight := width, height
		objectID := resource.ObjectID
		if objectID != "" {
			result := tx.Model(&model.ResourceObject{}).
				Where("id = ? AND status = ? AND (width <= 0 OR height <= 0)", objectID, "ready").
				Updates(map[string]any{"width": width, "height": height})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected == 1 {
				updated = true
			} else {
				// 对象已有权威尺寸（同一物理文件可能已被其他引用补齐），业务行跟随对象而不是覆盖它。
				var object model.ResourceObject
				if err := tx.First(&object, "id = ?", objectID).Error; err != nil {
					return err
				}
				if object.Width > 0 && object.Height > 0 {
					writeWidth, writeHeight = object.Width, object.Height
				}
			}
		}
		query := tx.Model(&model.Resource{}).Where("id = ? AND user_id = ? AND status = ?", id, userID, model.ResourceStatusReady)
		if objectID == "" {
			query = query.Where("COALESCE(object_id, '') = '' AND (width <= 0 OR height <= 0)")
		} else {
			query = query.Where("object_id = ? AND (width <> ? OR height <> ?)", objectID, writeWidth, writeHeight)
		}
		result := query.Updates(map[string]any{"width": writeWidth, "height": writeHeight})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 1 {
			updated = true
		}
		return nil
	})
	return updated, err
}

func (r *Repository) UpdateUnknownResourceDurationMs(userID string, id string, durationMs int64) (bool, error) {
	return r.updateResourceDurationMs(userID, id, durationMs, true)
}

func (r *Repository) UpdateResourceDurationMs(userID string, id string, durationMs int64) (bool, error) {
	return r.updateResourceDurationMs(userID, id, durationMs, false)
}

func (r *Repository) updateResourceDurationMs(userID, id string, durationMs int64, onlyUnknown bool) (bool, error) {
	if durationMs <= 0 {
		return false, nil
	}
	updated := false
	err := r.db.Transaction(func(tx *gorm.DB) error {
		resource, err := readyResourceForMediaRepair(tx, userID, id)
		if err != nil || resource == nil {
			return err
		}
		row := tx.Model(&model.Resource{}).
			Where("id = ? AND user_id = ? AND status = ? AND COALESCE(object_id, '') = ?", id, userID, model.ResourceStatusReady, resource.ObjectID)
		if resource.ObjectID != "" {
			object := tx.Model(&model.ResourceObject{}).Where("id = ? AND status = ?", resource.ObjectID, "ready")
			if onlyUnknown {
				object = object.Where("duration_ms <= 0")
			}
			result := object.Update("duration_ms", durationMs)
			if result.Error != nil || result.RowsAffected == 0 {
				return result.Error
			}
		} else if onlyUnknown {
			row = row.Where("duration_ms <= 0")
		}
		result := row.Update("duration_ms", durationMs)
		if result.Error != nil {
			return result.Error
		}
		updated = result.RowsAffected == 1
		if !updated && resource.ObjectID != "" {
			return ErrResourceObjectUnavailable
		}
		return nil
	})
	return updated && err == nil, err
}

// UnknownDimensionLocalVideoResources 按 ID 游标返回本地存储中尺寸未知的就绪视频资源，供有界回填分批处理。
func (r *Repository) UnknownDimensionLocalVideoResources(afterID string, limit int) ([]model.Resource, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	var resources []model.Resource
	err := r.db.Where("id > ? AND status = ? AND provider = ? AND mime_type LIKE ?", afterID, model.ResourceStatusReady, "local", "video/%").
		Where(`(COALESCE(object_id, '') = '' AND (width <= 0 OR height <= 0)) OR EXISTS (
			SELECT 1 FROM resource_objects o WHERE o.id = resources.object_id AND o.status = 'ready' AND o.provider = 'local' AND (o.width <= 0 OR o.height <= 0)
		)`).
		Order("id asc").Limit(limit).Find(&resources).Error
	return resources, err
}

// UserMediaAssetsMentioning 返回当前用户 payload 中出现该存储键的图片/视频素材；
// LIKE 只做粗筛，调用方必须再按 data.storageKey 精确匹配。
func (r *Repository) UserMediaAssetsMentioning(userID string, storageKey string, limit int) ([]model.Asset, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	var assets []model.Asset
	err := r.db.Where("user_id = ? AND kind IN ? AND payload_json LIKE ?", userID, []string{"image", "video"}, "%\""+storageKey+"\"%").
		Order("id asc").Limit(limit).Find(&assets).Error
	return assets, err
}

// ReplaceAssetPayloadIfUnchanged 仅当素材文档仍是读取时的内容才写入新文档。
func (r *Repository) ReplaceAssetPayloadIfUnchanged(asset *model.Asset, payloadJSON string, updatedAt time.Time) (bool, error) {
	result := r.db.Model(&model.Asset{}).
		Where("id = ? AND user_id = ? AND payload_json = ?", asset.ID, asset.UserID, asset.PayloadJSON).
		Updates(map[string]any{"payload_json": payloadJSON, "updated_at": updatedAt})
	return result.RowsAffected == 1, result.Error
}
