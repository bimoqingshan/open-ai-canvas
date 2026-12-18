package repository

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"yingce/backend/internal/model"

	"gorm.io/gorm"
)

type UserAssetPageFilter struct {
	Kind          string
	Category      string
	FolderID      *string
	Uncategorized bool
	Status        string
	Query         string
}

type UserAssetFacetRow struct {
	Key   string
	Count int64
}

func (r *Repository) UserAssetsPage(userID string, page int, pageSize int, filter UserAssetPageFilter) ([]model.Asset, int64, error) {
	var assets []model.Asset
	var total int64
	// 角色卡是用户素材的一种，和图片、音频一起出现在素材库；列表与 facets 使用同一查询口径。
	query := userAssetFilteredQuery(r.db.Model(&model.Asset{}).Where("user_id = ?", userID), filter, true)
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	err := query.Order("updated_at desc, id desc").Offset((page - 1) * pageSize).Limit(pageSize).Find(&assets).Error
	return assets, total, err
}

func (r *Repository) UserAssetFacets(userID string, status string) ([]UserAssetFacetRow, []UserAssetFacetRow, []UserAssetFacetRow, error) {
	type combinedFacetRow struct {
		Kind     string
		Category string
		FolderID string
		Count    int64
	}
	var rows []combinedFacetRow
	if err := userAssetFilteredQuery(r.db.Model(&model.Asset{}).Where("user_id = ?", userID), UserAssetPageFilter{Status: status}, false).
		Select("kind, category, folder_id, COUNT(*) AS count").
		Group("kind, category, folder_id").
		Scan(&rows).Error; err != nil {
		return nil, nil, nil, err
	}
	kindCounts := map[string]int64{}
	categoryCounts := map[string]int64{}
	folderCounts := map[string]int64{}
	for _, row := range rows {
		kindCounts[row.Kind] += row.Count
		categoryCounts[row.Category] += row.Count
		folderCounts[row.FolderID] += row.Count
	}
	return mapToFacetRows(kindCounts), mapToFacetRows(categoryCounts), mapToFacetRows(folderCounts), nil
}

func mapToFacetRows(counts map[string]int64) []UserAssetFacetRow {
	if len(counts) == 0 {
		return nil
	}
	rows := make([]UserAssetFacetRow, 0, len(counts))
	for key, count := range counts {
		rows = append(rows, UserAssetFacetRow{Key: key, Count: count})
	}
	sort.Slice(rows, func(i, j int) bool {
		return rows[i].Key < rows[j].Key
	})
	return rows
}

func userAssetFilteredQuery(query *gorm.DB, filter UserAssetPageFilter, includeSearch bool) *gorm.DB {
	if value := strings.TrimSpace(filter.Kind); value != "" {
		query = query.Where("kind = ?", value)
	}
	if value := strings.TrimSpace(filter.Category); value != "" {
		query = query.Where("category = ?", value)
	}
	if filter.Uncategorized {
		query = query.Where("folder_id = ''")
	} else if filter.FolderID != nil {
		query = query.Where("folder_id = ?", strings.TrimSpace(*filter.FolderID))
	}
	switch strings.TrimSpace(filter.Status) {
	case "active":
		query = query.Where("status <> ?", model.AssetVersionStatusArchived)
	case "archived":
		query = query.Where("status = ?", model.AssetVersionStatusArchived)
	case "":
	default:
		query = query.Where("status = ?", strings.TrimSpace(filter.Status))
	}
	if includeSearch {
		if value := strings.ToLower(strings.TrimSpace(filter.Query)); value != "" {
			pattern := likeContainsPattern(value)
			query = query.Where(`(LOWER(title) LIKE ? ESCAPE '\' OR LOWER(payload_json) LIKE ? ESCAPE '\')`, pattern, pattern)
		}
	}
	return query
}

func (r *Repository) AssetFolders(userID string) ([]model.AssetFolder, error) {
	var folders []model.AssetFolder
	err := r.db.Where("user_id = ?", userID).Order("position asc, created_at asc").Find(&folders).Error
	return folders, err
}

func (r *Repository) AssetFolderForUser(userID string, folderID string) (*model.AssetFolder, error) {
	var folder model.AssetFolder
	if err := r.db.First(&folder, "id = ? AND user_id = ?", folderID, userID).Error; err != nil {
		return nil, err
	}
	return &folder, nil
}

func (r *Repository) AssetFolderNameExists(userID string, nameKey string, excludeID string) (bool, error) {
	query := r.db.Model(&model.AssetFolder{}).Where("user_id = ? AND name_key = ?", userID, nameKey)
	if excludeID != "" {
		query = query.Where("id <> ?", excludeID)
	}
	var count int64
	err := query.Count(&count).Error
	return count > 0, err
}

func (r *Repository) NextAssetFolderPosition(userID string) (int, error) {
	var row struct{ Maximum int }
	err := r.db.Model(&model.AssetFolder{}).Select("COALESCE(MAX(position), -1) AS maximum").Where("user_id = ?", userID).Scan(&row).Error
	return row.Maximum + 1, err
}

func (r *Repository) CreateAssetFolder(folder *model.AssetFolder) error {
	return r.db.Create(folder).Error
}

func (r *Repository) UpdateAssetFolder(folder *model.AssetFolder) error {
	result := r.db.Model(&model.AssetFolder{}).Where("id = ? AND user_id = ?", folder.ID, folder.UserID).Updates(map[string]any{
		"name": folder.Name, "name_key": folder.NameKey, "updated_at": folder.UpdatedAt,
	})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

func (r *Repository) MoveUserAssetsToFolder(userID string, assetIDs []string, folderID string) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		return moveUserAssetsToFolder(tx, userID, assetIDs, folderID)
	})
}

func (r *Repository) DeleteAssetFolder(userID string, folderID string) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		var folder model.AssetFolder
		if err := tx.First(&folder, "id = ? AND user_id = ?", folderID, userID).Error; err != nil {
			return err
		}
		var ids []string
		if err := tx.Model(&model.Asset{}).Where("user_id = ? AND folder_id = ?", userID, folderID).Pluck("id", &ids).Error; err != nil {
			return err
		}
		if err := moveUserAssetsToFolder(tx, userID, ids, ""); err != nil {
			return err
		}
		result := tx.Delete(&model.AssetFolder{}, "id = ? AND user_id = ?", folderID, userID)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
}

func moveUserAssetsToFolder(tx *gorm.DB, userID string, assetIDs []string, folderID string) error {
	unique := uniqueNonEmptyIDs(assetIDs)
	if len(unique) == 0 {
		return nil
	}
	const queryChunkSize = 500
	var matched int64
	for start := 0; start < len(unique); start += queryChunkSize {
		end := min(start+queryChunkSize, len(unique))
		var count int64
		if err := tx.Model(&model.Asset{}).Where("user_id = ? AND id IN ?", userID, unique[start:end]).Count(&count).Error; err != nil {
			return err
		}
		matched += count
	}
	if int(matched) != len(unique) {
		return gorm.ErrRecordNotFound
	}
	now := time.Now().UTC()
	const updateBatchSize = 100
	for start := 0; start < len(unique); start += updateBatchSize {
		end := min(start+updateBatchSize, len(unique))
		var batch []model.Asset
		if err := tx.Select("id", "payload_json").Where("user_id = ? AND id IN ?", userID, unique[start:end]).Find(&batch).Error; err != nil {
			return err
		}
		if len(batch) != end-start {
			return gorm.ErrRecordNotFound
		}
		var sqlBuilder strings.Builder
		args := make([]any, 0, 2+len(batch)*3+1)
		sqlBuilder.WriteString("UPDATE assets SET folder_id = ?, updated_at = ?, payload_json = CASE id")
		args = append(args, folderID, now)
		batchIDs := make([]string, 0, len(batch))
		for index := range batch {
			payloadJSON, err := assetPayloadWithFolder(batch[index].PayloadJSON, folderID, now)
			if err != nil {
				return err
			}
			sqlBuilder.WriteString(" WHEN ? THEN ?")
			args = append(args, batch[index].ID, payloadJSON)
			batchIDs = append(batchIDs, batch[index].ID)
		}
		sqlBuilder.WriteString(" ELSE payload_json END WHERE user_id = ? AND id IN ?")
		args = append(args, userID, batchIDs)
		if err := tx.Exec(sqlBuilder.String(), args...).Error; err != nil {
			return err
		}
	}
	return nil
}

func assetPayloadWithFolder(payloadJSON string, folderID string, updatedAt time.Time) (string, error) {
	var payload map[string]any
	if err := json.Unmarshal([]byte(payloadJSON), &payload); err != nil {
		return "", err
	}
	if folderID == "" {
		delete(payload, "folderId")
	} else {
		payload["folderId"] = folderID
	}
	payload["updatedAt"] = updatedAt.Format(time.RFC3339Nano)
	encoded, err := json.Marshal(payload)
	return string(encoded), err
}

func IsAssetFolderNotFound(err error) bool {
	return errors.Is(err, gorm.ErrRecordNotFound)
}
