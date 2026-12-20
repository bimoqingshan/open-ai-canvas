package repository

import (
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"yingce/backend/internal/assets"
	"yingce/backend/internal/model"

	"gorm.io/gorm"
)

type officialCharacterSnapshotResources struct {
	Images []struct {
		ResourceID string `json:"resourceId"`
	} `json:"images"`
	Representations []struct {
		ResourceID string `json:"resourceId"`
	} `json:"representations"`
	Voice *struct {
		Profile struct {
			SampleResourceID string `json:"sampleResourceId"`
		} `json:"profile"`
	} `json:"voice"`
}

func officialCharacterSnapshotMatchedIDs(raw string, want map[string]struct{}) []string {
	if strings.TrimSpace(raw) == "" || len(want) == 0 {
		return nil
	}
	var snapshot officialCharacterSnapshotResources
	if err := json.Unmarshal([]byte(raw), &snapshot); err != nil {
		slog.Warn("skip malformed official character_snapshot_json", "error", err)
		return nil
	}
	var matched []string
	for _, image := range append(snapshot.Images, snapshot.Representations...) {
		id := strings.TrimSpace(image.ResourceID)
		if _, ok := want[id]; ok {
			matched = append(matched, id)
		}
	}
	if snapshot.Voice != nil {
		id := strings.TrimSpace(snapshot.Voice.Profile.SampleResourceID)
		if _, ok := want[id]; ok {
			matched = append(matched, id)
		}
	}
	return matched
}

// PublishedOfficialResource checks the server's records, never a client-supplied
// officialAssetId, before treating another user's resource as public.
func (r *Repository) PublishedOfficialResource(id string) (bool, error) {
	resource, err := r.Resource(id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if resource.Status != model.ResourceStatusReady {
		return false, nil
	}
	var count int64
	if err := r.db.Model(&model.OfficialAsset{}).Where("resource_id = ? AND status = ? AND deleted_at IS NULL", id, model.OfficialAssetStatusPublished).Count(&count).Error; err != nil {
		return false, err
	}
	if count > 0 {
		return true, nil
	}
	if hasTableCached(r.db, &model.OfficialAssetResource{}) {
		if err := r.db.Table("official_assets").
			Joins("JOIN official_asset_resources ON official_asset_resources.official_asset_id = official_assets.id").
			Where("official_asset_resources.resource_id = ? AND official_assets.status = ? AND official_assets.deleted_at IS NULL", id, model.OfficialAssetStatusPublished).
			Count(&count).Error; err != nil {
			return false, err
		}
		return count > 0, nil
	}
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(id)
	var candidates []model.OfficialAsset
	if err := r.db.Select("character_snapshot_json").Where("status = ? AND deleted_at IS NULL AND character_snapshot_json LIKE ? ESCAPE '\\'", model.OfficialAssetStatusPublished, "%"+escaped+"%").Find(&candidates).Error; err != nil {
		return false, err
	}
	want := map[string]struct{}{strings.TrimSpace(id): {}}
	for _, candidate := range candidates {
		if len(officialCharacterSnapshotMatchedIDs(candidate.CharacterSnapshotJSON, want)) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// PublishedOfficialResourceIDs batch-checks which resource IDs are ready and
// published as official assets (either top-level resource_id or inside a
// published character snapshot), avoiding N+1 queries during canvas saves.
func (r *Repository) PublishedOfficialResourceIDs(ids []string) (map[string]bool, error) {
	result := make(map[string]bool, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	var readyIDs []string
	if err := r.db.Model(&model.Resource{}).
		Where("id IN ? AND status = ?", ids, model.ResourceStatusReady).
		Pluck("id", &readyIDs).Error; err != nil {
		return nil, err
	}
	if len(readyIDs) == 0 {
		return result, nil
	}
	var directIDs []string
	if err := r.db.Model(&model.OfficialAsset{}).
		Where("resource_id IN ? AND status = ? AND deleted_at IS NULL", readyIDs, model.OfficialAssetStatusPublished).
		Pluck("resource_id", &directIDs).Error; err != nil {
		return nil, err
	}
	for _, id := range directIDs {
		result[id] = true
	}
	remaining := make(map[string]struct{}, len(readyIDs))
	for _, id := range readyIDs {
		if !result[id] {
			remaining[id] = struct{}{}
		}
	}
	if len(remaining) == 0 {
		return result, nil
	}
	if hasTableCached(r.db, &model.OfficialAssetResource{}) {
		remainingIDs := make([]string, 0, len(remaining))
		for id := range remaining {
			remainingIDs = append(remainingIDs, id)
		}
		var indexedIDs []string
		if err := r.db.Table("official_asset_resources").
			Joins("JOIN official_assets ON official_assets.id = official_asset_resources.official_asset_id").
			Where("official_asset_resources.resource_id IN ? AND official_assets.status = ? AND official_assets.deleted_at IS NULL", remainingIDs, model.OfficialAssetStatusPublished).
			Distinct("official_asset_resources.resource_id").
			Pluck("official_asset_resources.resource_id", &indexedIDs).Error; err != nil {
			return nil, err
		}
		for _, id := range indexedIDs {
			result[id] = true
		}
		return result, nil
	}
	if err := r.matchOfficialCharacterSnapshots(model.OfficialAssetStatusPublished, false, remaining, result); err != nil {
		return nil, err
	}
	return result, nil
}

func (r *Repository) matchOfficialCharacterSnapshots(status model.OfficialAssetStatus, requirePublishedAt bool, remaining map[string]struct{}, result map[string]bool) error {
	if len(remaining) == 0 {
		return nil
	}
	patterns := make([]string, 0, len(remaining))
	for id := range remaining {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			patterns = append(patterns, trimmed)
		}
	}
	if len(patterns) == 0 {
		return nil
	}
	return forEachPatternChunk(patterns, func(chunk []string) error {
		if len(remaining) == 0 {
			return nil
		}
		cond, args := whereColumnsLikePatterns([]string{"character_snapshot_json"}, chunk)
		query := r.db.Select("character_snapshot_json").
			Where("status = ? AND deleted_at IS NULL AND character_snapshot_json <> ''", status).
			Where(cond, args...)
		if requirePublishedAt {
			query = query.Where("published_at IS NOT NULL")
		}
		var candidates []model.OfficialAsset
		if err := query.Find(&candidates).Error; err != nil {
			return err
		}
		for _, candidate := range candidates {
			for _, id := range officialCharacterSnapshotMatchedIDs(candidate.CharacterSnapshotJSON, remaining) {
				result[id] = true
				delete(remaining, id)
			}
			if len(remaining) == 0 {
				break
			}
		}
		return nil
	})
}

// RetainedCanvasOfficialResourceIDs batch-checks which resource IDs were already
// referenced by this user's persisted canvas and belong to an unpublished
// official asset, loading the CanvasProject row only once.
func (r *Repository) RetainedCanvasOfficialResourceIDs(userID, canvasID string, ids []string) (map[string]bool, error) {
	result := make(map[string]bool, len(ids))
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(canvasID) == "" || len(ids) == 0 {
		return result, nil
	}
	canvas, err := r.CanvasProjectForUser(userID, canvasID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	return r.RetainedCanvasOfficialResourceIDsFromPayload(canvas.PayloadJSON, ids)
}

// RetainedCanvasOfficialResourceIDsFromPayload checks unpublished official asset
// retention against an already-loaded canvas payload without re-reading CanvasProject.
func (r *Repository) RetainedCanvasOfficialResourceIDsFromPayload(payloadJSON string, ids []string) (map[string]bool, error) {
	result := make(map[string]bool, len(ids))
	if strings.TrimSpace(payloadJSON) == "" || len(ids) == 0 {
		return result, nil
	}
	wantSet := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		wantSet[id] = struct{}{}
	}
	referenced := assets.DocumentReferencedIDs(payloadJSON, wantSet)
	if len(referenced) == 0 {
		return result, nil
	}
	referencedIDs := make([]string, 0, len(referenced))
	for id := range referenced {
		referencedIDs = append(referencedIDs, id)
	}
	var readyIDs []string
	if err := r.db.Model(&model.Resource{}).
		Where("id IN ? AND status = ?", referencedIDs, model.ResourceStatusReady).
		Pluck("id", &readyIDs).Error; err != nil {
		return nil, err
	}
	if len(readyIDs) == 0 {
		return result, nil
	}
	var retainedIDs []string
	if err := r.db.Model(&model.OfficialAsset{}).
		Where("resource_id IN ? AND status = ? AND published_at IS NOT NULL AND deleted_at IS NULL", readyIDs, model.OfficialAssetStatusUnpublished).
		Pluck("resource_id", &retainedIDs).Error; err != nil {
		return nil, err
	}
	remaining := make(map[string]struct{}, len(readyIDs))
	for _, id := range readyIDs {
		remaining[id] = struct{}{}
	}
	for _, id := range retainedIDs {
		result[id] = true
		delete(remaining, id)
	}
	if len(remaining) == 0 {
		return result, nil
	}
	// 同步扫描已下架官方角色的 character_snapshot_json（副图/形态/音色样本），避免下架角色后存量画布保存报 409。
	if err := r.matchOfficialCharacterSnapshots(model.OfficialAssetStatusUnpublished, true, remaining, result); err != nil {
		return nil, err
	}
	return result, nil
}

// RetainedCanvasOfficialResource grants access only when the server already
// saved the reference in this user's canvas before the asset was unpublished.
func (r *Repository) RetainedCanvasOfficialResource(userID, canvasID, resourceID string) (bool, error) {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(canvasID) == "" {
		return false, nil
	}
	canvas, err := r.CanvasProjectForUser(userID, canvasID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !assets.DocumentReferences(canvas.PayloadJSON, map[string]struct{}{resourceID: {}}) {
		return false, nil
	}
	return r.isRetainedUnpublishedOfficialResource(resourceID)
}

func (r *Repository) isRetainedUnpublishedOfficialResource(resourceID string) (bool, error) {
	resource, err := r.Resource(resourceID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if resource.Status != model.ResourceStatusReady {
		return false, nil
	}
	official, err := r.OfficialAssetByResourceID(resourceID)
	if err == nil && official.Status == model.OfficialAssetStatusUnpublished && official.PublishedAt != nil {
		return true, nil
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return false, err
	}
	if hasTableCached(r.db, &model.OfficialAssetResource{}) {
		var hit int
		if err := r.db.Model(&model.OfficialAssetResource{}).
			Select("1").
			Joins("INNER JOIN official_assets ON official_assets.id = official_asset_resources.official_asset_id").
			Where("official_asset_resources.resource_id = ? AND official_assets.status = ? AND official_assets.published_at IS NOT NULL AND official_assets.deleted_at IS NULL",
				strings.TrimSpace(resourceID), model.OfficialAssetStatusUnpublished).
			Limit(1).
			Scan(&hit).Error; err != nil {
			return false, err
		}
		if hit == 1 {
			return true, nil
		}
	}
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(resourceID)
	var candidates []model.OfficialAsset
	if err := r.db.Select("character_snapshot_json").
		Where("status = ? AND published_at IS NOT NULL AND deleted_at IS NULL AND character_snapshot_json LIKE ? ESCAPE '\\'", model.OfficialAssetStatusUnpublished, "%"+escaped+"%").
		Find(&candidates).Error; err != nil {
		return false, err
	}
	want := map[string]struct{}{strings.TrimSpace(resourceID): {}}
	for _, candidate := range candidates {
		if len(officialCharacterSnapshotMatchedIDs(candidate.CharacterSnapshotJSON, want)) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// CanvasReferencedResourcesForUser finds the subset of resourceIDs referenced in
// userID's canvases using chunked SQL LIKE pre-filtering (matching PostgreSQL's
// pg_trgm GIN index on payload_json) and keyset pagination instead of OFFSET.
func (r *Repository) CanvasReferencedResourcesForUser(userID string, resourceIDs []string) (map[string]bool, error) {
	result := make(map[string]bool, len(resourceIDs))
	userID = strings.TrimSpace(userID)
	if userID == "" || len(resourceIDs) == 0 {
		return result, nil
	}
	unique := make([]string, 0, len(resourceIDs))
	remaining := make(map[string]struct{}, len(resourceIDs))
	for _, id := range resourceIDs {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		if _, exists := remaining[trimmed]; exists {
			continue
		}
		remaining[trimmed] = struct{}{}
		unique = append(unique, trimmed)
	}
	if len(unique) == 0 {
		return result, nil
	}
	const idChunkSize = 20
	const batchSize = 10
	for start := 0; start < len(unique); start += idChunkSize {
		end := start + idChunkSize
		if end > len(unique) {
			end = len(unique)
		}
		chunk := make([]string, 0, end-start)
		for _, id := range unique[start:end] {
			if _, stillNeeded := remaining[id]; stillNeeded {
				chunk = append(chunk, id)
			}
		}
		if len(chunk) == 0 {
			continue
		}
		clauses := make([]string, 0, len(chunk))
		args := make([]any, 0, len(chunk))
		for _, id := range chunk {
			clauses = append(clauses, "payload_json LIKE ? ESCAPE '\\'")
			args = append(args, "%"+escapeLikeValue(id)+"%")
		}
		likeExpr := "(" + strings.Join(clauses, " OR ") + ")"
		var cursorTime time.Time
		var cursorID string
		hasCursor := false
		for {
			stillNeeded := false
			for _, id := range chunk {
				if _, ok := remaining[id]; ok {
					stillNeeded = true
					break
				}
			}
			if !stillNeeded {
				break
			}
			query := r.db.Select("id", "updated_at", "payload_json").
				Where("user_id = ?", userID).
				Where(likeExpr, args...)
			if hasCursor {
				query = query.Where("(updated_at < ? OR (updated_at = ? AND id < ?))", cursorTime, cursorTime, cursorID)
			}
			var canvases []model.CanvasProject
			if err := query.Order("updated_at desc, id desc").Limit(batchSize).Find(&canvases).Error; err != nil {
				return nil, err
			}
			for _, canvas := range canvases {
				for _, id := range chunk {
					if _, ok := remaining[id]; !ok {
						continue
					}
					if !strings.Contains(canvas.PayloadJSON, id) {
						continue
					}
					if assets.DocumentReferences(canvas.PayloadJSON, map[string]struct{}{id: {}}) {
						result[id] = true
						delete(remaining, id)
					}
				}
			}
			if len(canvases) < batchSize {
				break
			}
			last := canvases[len(canvases)-1]
			cursorTime = last.UpdatedAt
			cursorID = last.ID
			hasCursor = true
		}
		if len(remaining) == 0 {
			return result, nil
		}
	}
	return result, nil
}

// CanvasReferencesResourceForUser checks whether any canvas owned by userID references
// resourceID using keyset-paginated batch scanning instead of OFFSET pagination.
func (r *Repository) CanvasReferencesResourceForUser(userID, resourceID string) (bool, error) {
	userID = strings.TrimSpace(userID)
	resourceID = strings.TrimSpace(resourceID)
	if userID == "" || resourceID == "" {
		return false, nil
	}
	matched, err := r.CanvasReferencedResourcesForUser(userID, []string{resourceID})
	if err != nil {
		return false, err
	}
	return matched[resourceID], nil
}

// RetainedOfficialResourceByUser is used only for reading an existing canvas
// reference; the save path additionally requires the same canvas ID.
func (r *Repository) RetainedOfficialResourceByUser(userID, resourceID string) (bool, error) {
	referenced, err := r.CanvasReferencesResourceForUser(userID, resourceID)
	if err != nil || !referenced {
		return false, err
	}
	return r.isRetainedUnpublishedOfficialResource(resourceID)
}
