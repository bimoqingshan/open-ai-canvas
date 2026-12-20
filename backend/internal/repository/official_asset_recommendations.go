package repository

import (
	"encoding/json"
	"errors"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"regexp"
	"strings"
	"yingce/backend/internal/model"
)

var (
	ErrOfficialResourceReferenced = errors.New("resource is referenced by official assets")
	payloadResourceRefRe          = regexp.MustCompile(`resource:([A-Za-z0-9_-]{8,128})`)
)

func extractResourceIDsFromPayloadJSON(raw string) []string {
	if !strings.Contains(raw, "resource:") {
		return nil
	}
	matches := payloadResourceRefRe.FindAllStringSubmatch(raw, -1)
	if len(matches) == 0 {
		return nil
	}
	ids := make([]string, 0, len(matches))
	for _, m := range matches {
		if len(m) > 1 && m[1] != "" {
			ids = append(ids, m[1])
		}
	}
	return ids
}

// OfficialRecommendationResourceIDs returns resources retained by pending or
// published character snapshots. Malformed snapshots must fail closed.
func (r *Repository) OfficialRecommendationResourceIDs(resourceIDs ...string) (map[string]struct{}, error) {
	result := map[string]struct{}{}
	add := func(raw string) error {
		if strings.TrimSpace(raw) == "" {
			return nil
		}
		var snapshot struct {
			Representations []struct {
				ResourceID string `json:"resourceId"`
			} `json:"representations"`
			Images []struct {
				ResourceID string `json:"resourceId"`
			} `json:"images"`
			Voice *struct {
				Profile struct {
					SampleResourceID string `json:"sampleResourceId"`
				} `json:"profile"`
			} `json:"voice"`
		}
		if err := json.Unmarshal([]byte(raw), &snapshot); err != nil {
			return err
		}
		for _, image := range snapshot.Images {
			if image.ResourceID != "" {
				result[image.ResourceID] = struct{}{}
			}
		}
		for _, representation := range snapshot.Representations {
			if representation.ResourceID != "" {
				result[representation.ResourceID] = struct{}{}
			}
		}
		if snapshot.Voice != nil && snapshot.Voice.Profile.SampleResourceID != "" {
			result[snapshot.Voice.Profile.SampleResourceID] = struct{}{}
		}
		return nil
	}
	loadChunk := func(chunk []string) error {
		var recommendations []model.OfficialAssetRecommendation
		pendingStatuses := []model.OfficialAssetRecommendationStatus{model.OfficialAssetRecommendationPending, model.OfficialAssetRecommendationChangesRequested}
		recQuery := r.db.Select("snapshot_json").Where("status IN ? AND snapshot_json <> ?", pendingStatuses, "")
		if len(chunk) > 0 {
			cond, args := whereColumnsLikePatterns([]string{"snapshot_json"}, chunk)
			recQuery = recQuery.Where(cond, args...)
		}
		if err := recQuery.Find(&recommendations).Error; err != nil {
			return err
		}
		// 非角色卡（图片/视频/音频）待审推荐不保存 snapshot_json，通过其关联资产的 payload_json 保护底层资源不被提前删除。
		if hasTableCached(r.db, &model.Asset{}) {
			var pendingNonEntityAssets []model.Asset
			assetQuery := r.db.Model(&model.Asset{}).
				Select("assets.payload_json").
				Joins("INNER JOIN official_asset_recommendations ON official_asset_recommendations.asset_id = assets.id AND official_asset_recommendations.submitter_id = assets.user_id").
				Where("official_asset_recommendations.status IN ? AND official_asset_recommendations.snapshot_json = ?", pendingStatuses, "")
			if len(chunk) > 0 {
				cond, args := whereColumnsLikePatterns([]string{"assets.payload_json"}, chunk)
				assetQuery = assetQuery.Where(cond, args...)
			}
			if err := assetQuery.Find(&pendingNonEntityAssets).Error; err != nil {
				return err
			}
			for _, asset := range pendingNonEntityAssets {
				for _, rid := range extractResourceIDsFromPayloadJSON(asset.PayloadJSON) {
					result[rid] = struct{}{}
				}
			}
		}
		var official []model.OfficialAsset
		officialQuery := r.db.Select("resource_id", "character_snapshot_json").Where("deleted_at IS NULL")
		if len(chunk) > 0 {
			cond, args := whereColumnsLikePatterns([]string{"character_snapshot_json"}, chunk)
			officialQuery = officialQuery.Where("resource_id IN ? OR "+cond, append([]any{chunk}, args...)...)
		}
		if err := officialQuery.Find(&official).Error; err != nil {
			return err
		}
		for _, item := range recommendations {
			if err := add(item.SnapshotJSON); err != nil {
				return err
			}
		}
		for _, item := range official {
			if item.ResourceID != "" {
				result[item.ResourceID] = struct{}{}
			}
			if err := add(item.CharacterSnapshotJSON); err != nil {
				return err
			}
		}
		return nil
	}
	patterns := uniqueReferenceDocPatterns(resourceIDs, nil)
	if len(resourceIDs) > 0 && len(patterns) == 0 {
		return result, nil
	}
	if len(patterns) == 0 {
		if err := loadChunk(nil); err != nil {
			return nil, err
		}
		return result, nil
	}
	const chunkSize = 32
	for start := 0; start < len(patterns); start += chunkSize {
		end := start + chunkSize
		if end > len(patterns) {
			end = len(patterns)
		}
		if err := loadChunk(patterns[start:end]); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (r *Repository) CreateOfficialAssetRecommendation(v *model.OfficialAssetRecommendation) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		var asset model.Asset
		query := tx.Where("id = ? AND user_id = ?", v.AssetID, v.SubmitterID)
		if r.Dialect() == "postgres" {
			query = query.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		if err := query.First(&asset).Error; err != nil {
			return err
		}
		return tx.Create(v).Error
	})
}
func (r *Repository) OfficialAssetRecommendationByID(id string) (*model.OfficialAssetRecommendation, error) {
	var v model.OfficialAssetRecommendation
	if err := r.db.First(&v, "id = ?", strings.TrimSpace(id)).Error; err != nil {
		return nil, err
	}
	return &v, nil
}
func (r *Repository) UserOfficialAssetRecommendation(assetID, userID string) (*model.OfficialAssetRecommendation, error) {
	var v model.OfficialAssetRecommendation
	if err := r.db.Where("asset_id = ? AND submitter_id = ? AND status IN ?", assetID, userID, []model.OfficialAssetRecommendationStatus{model.OfficialAssetRecommendationPending, model.OfficialAssetRecommendationApproved, model.OfficialAssetRecommendationChangesRequested}).Order("created_at desc").First(&v).Error; err != nil {
		return nil, err
	}
	return &v, nil
}
func (r *Repository) OfficialAssetRecommendationsPage(status string, page, size int) ([]model.OfficialAssetRecommendation, int64, error) {
	var rows []model.OfficialAssetRecommendation
	var total int64
	q := r.db.Model(&model.OfficialAssetRecommendation{})
	if status != "" && status != "all" {
		q = q.Where("status = ?", status)
	}
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	err := q.Order("created_at desc, id desc").Offset((page - 1) * size).Limit(size).Find(&rows).Error
	return rows, total, err
}
func (r *Repository) UpdateOfficialAssetRecommendation(id string, fields map[string]any) error {
	return r.db.Model(&model.OfficialAssetRecommendation{}).Where("id = ?", id).Updates(fields).Error
}

func (r *Repository) ApproveOfficialAssetRecommendation(id string, official *model.OfficialAsset, fields map[string]any) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(official).Error; err != nil {
			return err
		}
		if err := syncOfficialAssetResourcesTx(tx, official.ID, official.ResourceID, official.CharacterSnapshotJSON); err != nil {
			return err
		}
		result := tx.Model(&model.OfficialAssetRecommendation{}).
			Where("id = ? AND status IN ?", id, []model.OfficialAssetRecommendationStatus{model.OfficialAssetRecommendationPending, model.OfficialAssetRecommendationChangesRequested}).
			Updates(fields)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
}
