package app

import (
	"errors"
	"net/url"
	"strings"
	"time"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

func (s *Service) CommunityWorkLikes(id string, actor *model.User) (repository.CommunityWorkLikeState, error) {
	var userID string
	if actor != nil {
		userID = actor.ID
	}
	state, err := s.repo.CommunityWorkLikeState(strings.TrimSpace(id), userID)
	return state, communityActivityError(err)
}

func (s *Service) SetCommunityWorkLike(actor *model.User, id string, liked bool) (repository.CommunityWorkLikeState, error) {
	if actor == nil {
		return repository.CommunityWorkLikeState{}, Unauthorized("请先登录")
	}
	state, err := s.repo.SetCommunityWorkLike(strings.TrimSpace(id), actor.ID, liked)
	return state, communityActivityError(err)
}

func communityActivityError(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return NotFound("社区作品不存在")
	}
	return err
}

func (s *Service) RecordCommunityProcessView(actor *model.User, id, token string) error {
	if actor == nil {
		return Unauthorized("请先登录")
	}
	work, err := s.approvedCommunityWork(id)
	if err != nil {
		return err
	}
	canvasURL, err := s.publicCommunityCanvasURL(*work)
	if err != nil {
		return err
	}
	if canvasURL == "" || canvasURL != "/share/canvas/"+url.PathEscape(token) {
		return NotFound("创作过程不可用")
	}
	return s.repo.RecordCommunityProcessView(work.ID, actor.ID, time.Now().UTC())
}

type CommunityActivityItem struct {
	ID         string    `json:"id"`
	Title      string    `json:"title"`
	Creator    string    `json:"creatorName"`
	CanvasURL  string    `json:"canvasUrl,omitempty"`
	OccurredAt time.Time `json:"occurredAt"`
}

type CommunityActivityPage struct {
	Works   []CommunityActivityItem `json:"works"`
	HasMore bool                    `json:"hasMore"`
}

func (s *Service) MyCommunityActivity(actor *model.User, history bool, page, pageSize int) (*CommunityActivityPage, error) {
	if actor == nil {
		return nil, Unauthorized("请先登录")
	}
	if page < 1 || pageSize < 1 || pageSize > 48 || page-1 > int(^uint(0)>>1)/pageSize {
		return nil, BadAuthRequest("社区活动分页参数无效，每页最多 48 项")
	}
	rows, err := s.repo.CommunityActivity(actor.ID, history, (page-1)*pageSize, pageSize+1)
	if err != nil {
		return nil, err
	}
	pageRows := rows[:min(len(rows), pageSize)]
	var canvasURLs map[string]string
	if history && len(pageRows) > 0 {
		works := make([]model.CommunityWork, len(pageRows))
		for i, row := range pageRows {
			works[i] = row.CommunityWork
		}
		canvasURLs, err = s.publicCommunityCanvasURLs(works)
		if err != nil {
			return nil, err
		}
	}
	result := &CommunityActivityPage{Works: make([]CommunityActivityItem, 0, len(pageRows)), HasMore: len(rows) > pageSize}
	for _, row := range pageRows {
		item := CommunityActivityItem{ID: row.ID, Title: row.Title, Creator: row.CreatorName, OccurredAt: row.OccurredAt}
		if history {
			item.CanvasURL = canvasURLs[row.ID]
			if item.CanvasURL == "" {
				continue
			}
		}
		result.Works = append(result.Works, item)
	}
	return result, nil
}
