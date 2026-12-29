package repository

import (
	"yingce/backend/internal/kernel"
	"yingce/backend/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrWorkbenchToolVersionConflict = kernel.NewAppError(kernel.CodeConflict, "工作台工具或预设已被其他管理员更新，请刷新后重试")

func (r *Repository) WorkbenchTools(kind string, enabledOnly bool) ([]model.WorkbenchTool, error) {
	var items []model.WorkbenchTool
	query := r.db.Model(&model.WorkbenchTool{})
	if kind != "" {
		query = query.Where("kind = ?", kind)
	}
	if enabledOnly {
		query = query.Where("enabled = ?", true)
	}
	err := query.Order("kind asc, sort_order asc, name asc, id asc").Find(&items).Error
	return items, err
}

func (r *Repository) WorkbenchTool(id string) (*model.WorkbenchTool, error) {
	var item model.WorkbenchTool
	if err := r.db.First(&item, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &item, nil
}

func (r *Repository) CreateWorkbenchTool(item *model.WorkbenchTool) error {
	return r.db.Create(item).Error
}

func (r *Repository) SaveWorkbenchTool(item *model.WorkbenchTool) error {
	result := r.db.Model(&model.WorkbenchTool{}).
		Where("id = ? AND version = ?", item.ID, item.Version-1).
		Select("category_id", "name", "subtitle", "description", "icon_resource_id", "cover_resource_id", "sort_order", "capability_json", "guide_json", "enabled", "version", "updated_by", "updated_at").
		Updates(item)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrWorkbenchToolVersionConflict
	}
	return nil
}

func (r *Repository) CreateWorkbenchToolIfMissing(item *model.WorkbenchTool) error {
	return r.db.Clauses(clause.OnConflict{DoNothing: true}).Create(item).Error
}

func (r *Repository) CreateWorkbenchPresetIfMissing(item *model.WorkbenchPreset) error {
	return r.db.Clauses(clause.OnConflict{DoNothing: true}).Create(item).Error
}

func (r *Repository) SaveWorkbenchToolWithPresets(item *model.WorkbenchTool, presets *[]model.WorkbenchPreset, create bool) error {
	return r.Transaction(func(tx *Repository) error {
		var err error
		if create {
			err = tx.CreateWorkbenchTool(item)
		} else {
			err = tx.SaveWorkbenchTool(item)
		}
		if err != nil || presets == nil {
			return err
		}
		ids := make([]string, 0, len(*presets))
		for index := range *presets {
			preset := &(*presets)[index]
			ids = append(ids, preset.ID)
			if preset.Version == 1 {
				err = tx.CreateWorkbenchPreset(preset)
			} else {
				err = tx.SaveWorkbenchPreset(preset)
			}
			if err != nil {
				return err
			}
		}
		// Omitted presets remain available to task history but leave the public catalog.
		query := tx.db.Model(&model.WorkbenchPreset{}).Where("tool_id = ? AND enabled = ?", item.ID, true)
		if len(ids) > 0 {
			query = query.Where("id NOT IN ?", ids)
		}
		return query.Updates(map[string]any{"enabled": false, "updated_by": item.UpdatedBy, "updated_at": item.UpdatedAt, "version": gorm.Expr("version + 1")}).Error
	})
}

func (r *Repository) WorkbenchPresets(toolID string, enabledOnly bool) ([]model.WorkbenchPreset, error) {
	var items []model.WorkbenchPreset
	query := r.db.Model(&model.WorkbenchPreset{})
	if toolID != "" {
		query = query.Where("tool_id = ?", toolID)
	}
	if enabledOnly {
		query = query.Where("enabled = ?", true)
	}
	err := query.Order("sort_order asc, name asc, id asc").Find(&items).Error
	return items, err
}

func (r *Repository) WorkbenchPreset(id string) (*model.WorkbenchPreset, error) {
	var item model.WorkbenchPreset
	if err := r.db.First(&item, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &item, nil
}

func (r *Repository) CreateWorkbenchPreset(item *model.WorkbenchPreset) error {
	return r.db.Create(item).Error
}
func (r *Repository) SaveWorkbenchPreset(item *model.WorkbenchPreset) error {
	result := r.db.Model(&model.WorkbenchPreset{}).
		Where("id = ? AND tool_id = ? AND version = ?", item.ID, item.ToolID, item.Version-1).
		Select("name", "summary", "prompt_template", "default_params_json", "sort_order", "enabled", "version", "updated_by", "updated_at").
		Updates(item)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrWorkbenchToolVersionConflict
	}
	return nil
}

func (r *Repository) WorkbenchToolAndPreset(toolID, presetID string, publishedOnly bool) (*model.WorkbenchTool, *model.WorkbenchPreset, error) {
	var tool model.WorkbenchTool
	query := r.db.Where("id = ?", toolID)
	if publishedOnly {
		query = query.Where("enabled = ?", true)
	}
	if err := query.First(&tool).Error; err != nil {
		return nil, nil, err
	}
	if presetID == "" {
		return &tool, nil, nil
	}
	var preset model.WorkbenchPreset
	query = r.db.Where("id = ? AND tool_id = ?", presetID, toolID)
	if publishedOnly {
		query = query.Where("enabled = ?", true)
	}
	if err := query.First(&preset).Error; err != nil {
		return nil, nil, err
	}
	return &tool, &preset, nil
}

func (r *Repository) WorkbenchEnabledPresetsForTools(toolIDs []string) (map[string][]model.WorkbenchPreset, error) {
	return r.WorkbenchPresetsForTools(toolIDs, true)
}

func (r *Repository) WorkbenchPresetsForTools(toolIDs []string, enabledOnly bool) (map[string][]model.WorkbenchPreset, error) {
	result := make(map[string][]model.WorkbenchPreset, len(toolIDs))
	if len(toolIDs) == 0 {
		return result, nil
	}
	var presets []model.WorkbenchPreset
	query := r.db.Where("tool_id IN ?", toolIDs)
	if enabledOnly {
		query = query.Where("enabled = ?", true)
	}
	if err := query.Order("sort_order asc, name asc, id asc").Find(&presets).Error; err != nil {
		return nil, err
	}
	for _, preset := range presets {
		result[preset.ToolID] = append(result[preset.ToolID], preset)
	}
	return result, nil
}

var _ = gorm.ErrRecordNotFound
