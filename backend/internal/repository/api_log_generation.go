package repository

import (
	"encoding/json"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"yingce/backend/internal/model"
)

const APICallLogResourceReferenceKind = "请求生成内容"

func (r *Repository) SyncAPICallLogResources(log *model.ApiCallLog) error {
	if log == nil || log.ID == "" || !hasTableCached(r.db, &model.APICallLogResource{}) {
		return nil
	}
	resIDs := model.ExtractAPICallLogResourceIDs(log.GenerationContentJSON)
	if len(resIDs) == 0 {
		return nil
	}
	rows := make([]model.APICallLogResource, 0, len(resIDs))
	for _, resID := range resIDs {
		rows = append(rows, model.APICallLogResource{
			APICallLogID: log.ID,
			UserID:       log.UserID,
			ResourceID:   resID,
		})
	}
	return r.db.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(&rows, 200).Error
}

// Snapshot references are owned by the log, so normal log retention/deletion
// releases them without retaining credentials or a second resource index.
func (r *Repository) APICallLogResourceReferences(userID string, resourceIDs []string) ([]ResourceDirectReference, error) {
	if userID != "" {
		return r.APICallLogResourceReferencesForUsers([]string{userID}, resourceIDs)
	}
	return r.apiCallLogResourceReferences(nil, resourceIDs)
}

// APICallLogResourceReferencesForUsers scopes the lookup to the specified
// owner user IDs so resource cleanup never scans every user's API call history.
func (r *Repository) APICallLogResourceReferencesForUsers(userIDs []string, resourceIDs []string) ([]ResourceDirectReference, error) {
	if len(resourceIDs) == 0 || len(userIDs) == 0 {
		return []ResourceDirectReference{}, nil
	}
	uniqueUsers := make([]string, 0, len(userIDs))
	seenUsers := make(map[string]struct{}, len(userIDs))
	for _, userID := range userIDs {
		if userID == "" {
			continue
		}
		if _, exists := seenUsers[userID]; exists {
			continue
		}
		seenUsers[userID] = struct{}{}
		uniqueUsers = append(uniqueUsers, userID)
	}
	if len(uniqueUsers) == 0 {
		return []ResourceDirectReference{}, nil
	}
	return r.apiCallLogResourceReferences(uniqueUsers, resourceIDs)
}

func (r *Repository) apiCallLogResourceReferences(userIDs []string, resourceIDs []string) ([]ResourceDirectReference, error) {
	result := []ResourceDirectReference{}
	if len(resourceIDs) == 0 {
		return result, nil
	}
	candidates := make(map[string]bool, len(resourceIDs))
	for _, id := range resourceIDs {
		candidates[id] = true
	}
	if hasTableCached(r.db, &model.APICallLogResource{}) {
		const chunkSize = 500
		for start := 0; start < len(resourceIDs); start += chunkSize {
			end := min(start+chunkSize, len(resourceIDs))
			var links []model.APICallLogResource
			q := r.db.Model(&model.APICallLogResource{}).
				Select("api_call_log_resources.api_call_log_id, api_call_log_resources.user_id, api_call_log_resources.resource_id").
				Joins("INNER JOIN api_call_logs ON api_call_logs.id = api_call_log_resources.api_call_log_id").
				Where("api_call_log_resources.resource_id IN ?", resourceIDs[start:end])
			if len(userIDs) == 1 {
				q = q.Where("api_call_log_resources.user_id = ?", userIDs[0])
			} else if len(userIDs) > 1 {
				q = q.Where("api_call_log_resources.user_id IN ?", userIDs)
			}
			if err := q.Find(&links).Error; err != nil {
				return nil, err
			}
			for _, link := range links {
				result = append(result, ResourceDirectReference{Kind: APICallLogResourceReferenceKind, ID: link.APICallLogID, Title: "视频请求原始媒体", ResourceID: link.ResourceID})
			}
		}
		return result, nil
	}
	var logs []model.ApiCallLog
	query := r.db.Select("id", "generation_content_json").Where("capability = ? AND request_kind = ? AND generation_content_json <> ''", "video", "create")
	if len(userIDs) == 1 {
		query = query.Where("user_id = ?", userIDs[0])
	} else if len(userIDs) > 1 {
		query = query.Where("user_id IN ?", userIDs)
	}
	if len(resourceIDs) > 25 || len(userIDs) == 1 {
		var probe []model.ApiCallLog
		if err := query.Session(&gorm.Session{}).Select("id").Limit(1).Find(&probe).Error; err != nil {
			return nil, err
		}
		if len(probe) == 0 {
			return result, nil
		}
	}
	for start := 0; start < len(resourceIDs); start += 25 {
		end := min(start+25, len(resourceIDs))
		batchIDs := resourceIDs[start:end]
		likeQuery := query.Session(&gorm.Session{})
		clauses := make([]string, 0, len(batchIDs))
		args := make([]any, 0, len(batchIDs))
		for _, id := range batchIDs {
			clauses = append(clauses, `generation_content_json LIKE ? ESCAPE '\'`)
			args = append(args, likeContainsPattern(id))
		}
		likeQuery = likeQuery.Where("("+strings.Join(clauses, " OR ")+")", args...)
		logs = nil
		if err := likeQuery.FindInBatches(&logs, 100, func(_ *gorm.DB, _ int) error {
			for _, log := range logs {
				var snapshot struct {
					Version    int `json:"version"`
					References []struct {
						ResourceID string `json:"resourceId"`
					} `json:"references"`
				}
				if len(log.GenerationContentJSON) > 256<<10 || json.Unmarshal([]byte(log.GenerationContentJSON), &snapshot) != nil || snapshot.Version != 1 {
					continue
				}
				seen := map[string]bool{}
				for _, ref := range snapshot.References {
					if candidates[ref.ResourceID] && !seen[ref.ResourceID] {
						result = append(result, ResourceDirectReference{Kind: APICallLogResourceReferenceKind, ID: log.ID, Title: "视频请求原始媒体", ResourceID: ref.ResourceID})
						seen[ref.ResourceID] = true
					}
				}
			}
			return nil
		}).Error; err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (r *Repository) HasArkPrivateAssetResourceBinding(userID, resourceID, arkAssetID string) (bool, error) {
	var count int64
	err := r.db.Model(&model.ArkPrivateAssetBinding{}).Where("user_id = ? AND resource_id = ? AND ark_asset_id = ? AND status = ?", userID, resourceID, arkAssetID, "active").Count(&count).Error
	return count > 0, err
}
