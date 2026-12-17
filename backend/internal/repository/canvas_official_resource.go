package repository

import (
	"encoding/json"
	"errors"
	"strings"

	"yingce/backend/internal/assets"
	"yingce/backend/internal/model"

	"gorm.io/gorm"
)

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
	var candidates []model.OfficialAsset
	if err := r.db.Select("character_snapshot_json").Where("status = ? AND deleted_at IS NULL AND character_snapshot_json LIKE ?", model.OfficialAssetStatusPublished, "%"+id+"%").Find(&candidates).Error; err != nil {
		return false, err
	}
	for _, candidate := range candidates {
		var snapshot struct {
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
		if err := json.Unmarshal([]byte(candidate.CharacterSnapshotJSON), &snapshot); err != nil {
			return false, err
		}
		for _, image := range append(snapshot.Images, snapshot.Representations...) {
			if strings.TrimSpace(image.ResourceID) == id {
				return true, nil
			}
		}
		if snapshot.Voice != nil && strings.TrimSpace(snapshot.Voice.Profile.SampleResourceID) == id {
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
	var candidates []model.OfficialAsset
	if err := r.db.Select("character_snapshot_json").
		Where("status = ? AND deleted_at IS NULL AND character_snapshot_json <> ''", model.OfficialAssetStatusPublished).
		Find(&candidates).Error; err != nil {
		return nil, err
	}
	for _, candidate := range candidates {
		var snapshot struct {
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
		if err := json.Unmarshal([]byte(candidate.CharacterSnapshotJSON), &snapshot); err != nil {
			return nil, err
		}
		for _, image := range append(snapshot.Images, snapshot.Representations...) {
			id := strings.TrimSpace(image.ResourceID)
			if _, want := remaining[id]; want {
				result[id] = true
				delete(remaining, id)
			}
		}
		if snapshot.Voice != nil {
			id := strings.TrimSpace(snapshot.Voice.Profile.SampleResourceID)
			if _, want := remaining[id]; want {
				result[id] = true
				delete(remaining, id)
			}
		}
		if len(remaining) == 0 {
			break
		}
	}
	return result, nil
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
	wantSet := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		wantSet[id] = struct{}{}
	}
	referenced := assets.DocumentReferencedIDs(canvas.PayloadJSON, wantSet)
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
	for _, id := range retainedIDs {
		result[id] = true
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
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return official.Status == model.OfficialAssetStatusUnpublished && official.PublishedAt != nil, nil
}

// RetainedOfficialResourceByUser is used only for reading an existing canvas
// reference; the save path additionally requires the same canvas ID.
func (r *Repository) RetainedOfficialResourceByUser(userID, resourceID string) (bool, error) {
	userID = strings.TrimSpace(userID)
	resourceID = strings.TrimSpace(resourceID)
	if userID == "" || resourceID == "" {
		return false, nil
	}
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(resourceID)
	var canvases []model.CanvasProject
	if err := r.db.Select("id", "payload_json").
		Where("user_id = ? AND payload_json LIKE ? ESCAPE '\\'", userID, "%"+escaped+"%").
		Order("updated_at desc").
		Find(&canvases).Error; err != nil {
		return false, err
	}
	resourceSet := map[string]struct{}{resourceID: {}}
	for _, canvas := range canvases {
		if !assets.DocumentReferences(canvas.PayloadJSON, resourceSet) {
			continue
		}
		return r.isRetainedUnpublishedOfficialResource(resourceID)
	}
	return false, nil
}
