package canvas

import (
	"encoding/json"
	"log"
	"strings"
	"time"
	"yingce/backend/internal/kernel"
)

func (s *Service) UserAssetsByIDs(userID string, ids []string) ([]json.RawMessage, error) {
	if len(ids) > 100 {
		return nil, kernel.BadAuthRequest("每次最多读取 100 个素材")
	}
	unique := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || len(id) > 80 {
			return nil, kernel.BadAuthRequest("素材 ID 无效")
		}
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	assets, err := s.repo.AssetsForUserIDs(userID, unique)
	if err != nil {
		return nil, err
	}
	result := make([]json.RawMessage, 0, len(assets))
	for _, asset := range assets {
		if payload := ClientAssetPayload(asset); len(payload) > 0 {
			result = append(result, payload)
		}
	}
	return result, nil
}

type CanvasLibrarySummary struct {
	ID           string           `json:"id"`
	ProjectID    string           `json:"projectId,omitempty"`
	Title        string           `json:"title"`
	Revision     int64            `json:"revision"`
	CreatedAt    time.Time        `json:"createdAt"`
	UpdatedAt    time.Time        `json:"updatedAt"`
	NodeCount    int              `json:"nodeCount"`
	PreviewNodes []map[string]any `json:"previewNodes"`
}

type CanvasLibraryPage struct {
	Projects []CanvasLibrarySummary `json:"projects"`
	Page     int                    `json:"page"`
	PageSize int                    `json:"pageSize"`
	Total    int64                  `json:"total"`
	HasMore  bool                   `json:"hasMore"`
}

func (s *Service) UserCanvasProjectsPage(userID string, page int, pageSize int, projectID string, search string, sort string) (CanvasLibraryPage, error) {
	if page < 1 {
		page = 1
	}
	if page > 1000000 {
		return CanvasLibraryPage{}, kernel.BadAuthRequest("页码超出范围")
	}
	if pageSize < 1 {
		pageSize = 40
	}
	if pageSize > 50 {
		pageSize = 50
	}
	projects, total, err := s.repo.UserCanvasProjectsPage(userID, page, pageSize, projectID, search, sort)
	if err != nil {
		return CanvasLibraryPage{}, err
	}
	result := CanvasLibraryPage{Projects: make([]CanvasLibrarySummary, 0, len(projects)), Page: page, PageSize: pageSize, Total: total, HasMore: int64(page)*int64(pageSize) < total}
	for _, project := range projects {
		var document struct {
			Nodes []struct {
				ID       string  `json:"id"`
				Type     string  `json:"type"`
				Title    string  `json:"title"`
				Width    float64 `json:"width"`
				Height   float64 `json:"height"`
				Metadata struct {
					StorageKey string `json:"storageKey"`
				} `json:"metadata"`
			} `json:"nodes"`
		}
		if err := json.Unmarshal([]byte(project.PayloadJSON), &document); err != nil {
			log.Printf("canvas page skip corrupted payload id=%s user=%s: %v", project.ID, userID, err)
			result.Projects = append(result.Projects, CanvasLibrarySummary{ID: project.ID, ProjectID: project.ProjectID, Title: project.Title, Revision: project.Revision, CreatedAt: project.CreatedAt, UpdatedAt: project.UpdatedAt, NodeCount: 0, PreviewNodes: []map[string]any{}})
			continue
		}
		preview := make([]map[string]any, 0, 4)
		for _, node := range document.Nodes {
			if len(preview) == 4 {
				break
			}
			if node.Type != "image" && node.Type != "video" {
				continue
			}
			item := map[string]any{
				"position": map[string]int{"x": 0, "y": 0},
				"id":       truncateCanvasPageLabel(node.ID, 256),
				"type":     node.Type,
				"title":    truncateCanvasPageLabel(node.Title, 256),
			}
			if node.Width != 0 {
				item["width"] = node.Width
			}
			if node.Height != 0 {
				item["height"] = node.Height
			}
			metadata := map[string]any{}
			if len(node.Metadata.StorageKey) > 0 && len(node.Metadata.StorageKey) <= 512 {
				metadata["storageKey"] = node.Metadata.StorageKey
			}
			item["metadata"] = metadata
			preview = append(preview, item)
		}
		result.Projects = append(result.Projects, CanvasLibrarySummary{ID: project.ID, ProjectID: project.ProjectID, Title: project.Title, Revision: project.Revision, CreatedAt: project.CreatedAt, UpdatedAt: project.UpdatedAt, NodeCount: len(document.Nodes), PreviewNodes: preview})
	}
	return result, nil
}

func truncateCanvasPageLabel(value string, maxRunes int) string {
	runes := []rune(value)
	if len(runes) <= maxRunes {
		return value
	}
	return string(runes[:maxRunes])
}
