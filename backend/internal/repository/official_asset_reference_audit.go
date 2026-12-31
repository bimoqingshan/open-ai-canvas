package repository

import (
	"encoding/json"
	"strings"

	"yingce/backend/internal/assets"
	"yingce/backend/internal/model"
)

// OfficialAssetResourceIDs includes every shared image and voice sample in a character snapshot.
func OfficialAssetResourceIDs(asset *model.OfficialAsset) ([]string, error) {
	if asset == nil {
		return nil, nil
	}
	ids := map[string]struct{}{}
	add := func(id string) {
		if id = strings.TrimSpace(id); id != "" {
			ids[id] = struct{}{}
		}
	}
	add(asset.ResourceID)
	if raw := strings.TrimSpace(asset.CharacterSnapshotJSON); raw != "" {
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
			return nil, err
		}
		for _, image := range snapshot.Images {
			add(image.ResourceID)
		}
		for _, image := range snapshot.Representations {
			add(image.ResourceID)
		}
		if snapshot.Voice != nil {
			add(snapshot.Voice.Profile.SampleResourceID)
		}
	}
	return assets.SortedIDs(ids), nil
}

// OfficialAssetHasReferences is a conservative read-only audit; it does not authorize deletion.
func (r *Repository) OfficialAssetHasReferences(officialID string, resourceIDs []string) (bool, error) {
	count, err := r.OfficialAssetImportCount(officialID)
	if err != nil || count > 0 {
		return count > 0, err
	}
	ids := map[string]struct{}{}
	for _, id := range resourceIDs {
		if id = strings.TrimSpace(id); id != "" {
			ids[id] = struct{}{}
		}
	}
	// 先查带索引的关联表，命中时无需扫描任何大 JSON 文档。
	if len(ids) > 0 {
		sanitizedIDs := assets.SortedIDs(ids)
		for _, table := range []struct {
			model  any
			column string
		}{
			{&model.AssetRepresentation{}, "resource_id IN ?"},
			{&model.VoiceProfile{}, "sample_resource_id IN ?"},
			{&model.CanvasSnapshotResource{}, "resource_id IN ?"},
			{&model.UserAppearance{}, "assistant_resource_id IN ?"},
		} {
			var n int64
			if err := r.db.Model(table.model).Where(table.column, sanitizedIDs).Count(&n).Error; err != nil {
				return false, err
			}
			if n > 0 {
				return true, nil
			}
		}
	}
	const batchSize = 100
	scanBatches := func(modelPtr any, payloadCol string) (bool, error) {
		type docRow struct {
			ID      string `gorm:"column:id"`
			Payload string `gorm:"column:payload"`
		}
		lastID := ""
		for {
			var batch []docRow
			query := r.db.Model(modelPtr).Select("id, " + payloadCol + " AS payload").Order("id ASC").Limit(batchSize)
			if lastID != "" {
				query = query.Where("id > ?", lastID)
			}
			if err := query.Scan(&batch).Error; err != nil {
				return false, err
			}
			if len(batch) == 0 {
				return false, nil
			}
			for _, row := range batch {
				found, refErr := officialAssetDocumentReferences(row.Payload, officialID, ids)
				if refErr != nil || found {
					return found, refErr
				}
			}
			if len(batch) < batchSize {
				return false, nil
			}
			lastID = batch[len(batch)-1].ID
		}
	}
	for _, target := range []struct {
		modelPtr   any
		payloadCol string
	}{
		{&model.CanvasProject{}, "payload_json"},
		{&model.CanvasSnapshot{}, "payload_json"},
		{&model.Asset{}, "payload_json"},
		{&model.AssetVersion{}, "definition_json"},
	} {
		found, scanErr := scanBatches(target.modelPtr, target.payloadCol)
		if scanErr != nil || found {
			return found, scanErr
		}
	}
	return false, nil
}

func officialAssetDocumentReferences(raw, officialID string, resourceIDs map[string]struct{}) (bool, error) {
	if strings.TrimSpace(raw) == "" {
		return false, nil
	}
	// 快速子串预检：不含 officialID 也不含任意目标 resourceID 时跳过昂贵的 json.Unmarshal。
	maybeReferenced := officialID != "" && strings.Contains(raw, officialID)
	if !maybeReferenced {
		for id := range resourceIDs {
			if strings.Contains(raw, id) {
				maybeReferenced = true
				break
			}
		}
	}
	if !maybeReferenced {
		if !json.Valid([]byte(raw)) {
			var invalid any
			return false, json.Unmarshal([]byte(raw), &invalid)
		}
		return false, nil
	}
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return false, err
	}
	var containsReference func(any) bool
	containsReference = func(v any) bool {
		switch x := v.(type) {
		case map[string]any:
			if id, ok := x["officialAssetId"].(string); ok && id == officialID {
				return true
			}
			for _, child := range x {
				if containsReference(child) {
					return true
				}
			}
		case []any:
			for _, child := range x {
				if containsReference(child) {
					return true
				}
			}
		case string:
			value := strings.TrimSpace(x)
			if _, ok := resourceIDs[value]; ok {
				return true
			}
			if id := assets.ResourceID(value); id != "" {
				if _, ok := resourceIDs[id]; ok {
					return true
				}
			}
		}
		return false
	}
	if containsReference(value) {
		return true, nil
	}
	refs, err := assets.CollectDocumentResourceReferences(raw)
	if err != nil {
		return false, err
	}
	for _, ref := range refs {
		if _, found := resourceIDs[ref.ResourceID]; found {
			return true, nil
		}
	}
	return false, nil
}
