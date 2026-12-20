package model

import (
	"encoding/json"
	"strings"
)

// APICallLogResource indexes resource IDs referenced by video create api_call_logs.generation_content_json
// so resource cleanup avoids repeated LIKE '%...%' TOAST scans.
type APICallLogResource struct {
	APICallLogID string `json:"apiCallLogId" gorm:"primaryKey;size:36"`
	UserID       string `json:"userId" gorm:"size:36;index:idx_api_call_log_resources_user_res,priority:1"`
	ResourceID   string `json:"resourceId" gorm:"primaryKey;size:80;index:idx_api_call_log_resources_resource_id;index:idx_api_call_log_resources_user_res,priority:2"`
}

func (APICallLogResource) TableName() string { return "api_call_log_resources" }

// ExtractAPICallLogResourceIDs extracts the deduplicated resource IDs from a v1 generation_content_json snapshot.
func ExtractAPICallLogResourceIDs(generationContentJSON string) []string {
	if len(generationContentJSON) == 0 || len(generationContentJSON) > 256<<10 {
		return nil
	}
	var snapshot struct {
		Version    int `json:"version"`
		References []struct {
			ResourceID string `json:"resourceId"`
		} `json:"references"`
	}
	if json.Unmarshal([]byte(generationContentJSON), &snapshot) != nil || snapshot.Version != 1 || len(snapshot.References) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(snapshot.References))
	ids := make([]string, 0, len(snapshot.References))
	for _, ref := range snapshot.References {
		id := strings.TrimSpace(ref.ResourceID)
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids
}
