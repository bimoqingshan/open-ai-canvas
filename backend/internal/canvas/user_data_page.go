package canvas

import (
	"encoding/json"
	"log"
	"strings"
	"time"
	"yingce/backend/internal/kernel"
	"yingce/backend/internal/model"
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
	EdgeCount    int              `json:"-"`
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
		if project.PreviewNodesJSON != "" {
			preview := make([]map[string]any, 0, 4)
			if err := json.Unmarshal([]byte(project.PreviewNodesJSON), &preview); err != nil {
				log.Printf("canvas page skip corrupted preview summary id=%s user=%s: %v", project.ID, userID, err)
				preview = []map[string]any{}
			}
			result.Projects = append(result.Projects, CanvasLibrarySummary{
				ID: project.ID, ProjectID: project.ProjectID, Title: project.Title, Revision: project.Revision,
				CreatedAt: project.CreatedAt, UpdatedAt: project.UpdatedAt, NodeCount: project.NodeCount, EdgeCount: project.EdgeCount, PreviewNodes: preview,
			})
			continue
		}
		nodeCount, edgeCount, previewJSON := model.ComputeCanvasProjectSummaryWithEdges(project.PayloadJSON)
		preview := make([]map[string]any, 0, 4)
		if err := json.Unmarshal([]byte(previewJSON), &preview); err != nil {
			log.Printf("canvas page skip corrupted payload id=%s user=%s: %v", project.ID, userID, err)
			preview = []map[string]any{}
		}
		result.Projects = append(result.Projects, CanvasLibrarySummary{
			ID: project.ID, ProjectID: project.ProjectID, Title: project.Title, Revision: project.Revision,
			CreatedAt: project.CreatedAt, UpdatedAt: project.UpdatedAt, NodeCount: nodeCount, EdgeCount: edgeCount, PreviewNodes: preview,
		})
	}
	return result, nil
}
