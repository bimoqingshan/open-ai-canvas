package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"yingce/backend/internal/assets"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"

	"gorm.io/gorm"
)

type AdminResourceQuery struct {
	Keyword   string
	Kind      string
	Status    string
	Provider  string
	UserQuery string
	Page      int
	Limit     int
}

type AdminStorageResourceView struct {
	ID            string               `json:"id"`
	UserID        string               `json:"userId"`
	UserName      string               `json:"userName"`
	Kind          string               `json:"kind"`
	Status        model.ResourceStatus `json:"status"`
	Provider      string               `json:"provider"`
	Bucket        string               `json:"bucket,omitempty"`
	ObjectKey     string               `json:"objectKey"`
	MimeType      string               `json:"mimeType"`
	Size          int64                `json:"size"`
	PhysicalBytes int64                `json:"physicalBytes"`
	Width         int                  `json:"width"`
	Height        int                  `json:"height"`
	DurationMs    int64                `json:"durationMs"`
	FileURL       string               `json:"fileUrl"`
	CreatedAt     time.Time            `json:"createdAt"`
	UpdatedAt     time.Time            `json:"updatedAt"`
}

type AdminResourcePage struct {
	Items []AdminStorageResourceView `json:"items"`
	Total int64                      `json:"total"`
	Page  int                        `json:"page"`
	Limit int                        `json:"pageSize"`
}

type AdminStorageStats struct {
	repository.ResourceStorageSummary
	ByKind     []repository.ResourceKindStat     `json:"byKind"`
	ByProvider []repository.ResourceProviderStat `json:"byProvider"`
	// Offload 是对象存储写入失败后先保存在本地、等待补传的生成作品。
	Offload repository.ResourceOffloadSummary `json:"offload"`
}

func (s *Service) AdminResourcePage(actor *model.User, query AdminResourceQuery) (*AdminResourcePage, error) {
	return s.AdminResourcePageContext(context.Background(), actor, query)
}

func (s *Service) AdminResourcePageContext(ctx context.Context, actor *model.User, query AdminResourceQuery) (*AdminResourcePage, error) {
	if err := s.RequireAdmin(actor); err != nil {
		return nil, err
	}
	filter, page, limit, err := normalizeAdminResourceQuery(query)
	if err != nil {
		return nil, err
	}
	repo := s.repo.WithContext(ctx)
	resources, total, err := repo.AdminResources(filter)
	if err != nil {
		return nil, err
	}
	userIDs := make([]string, 0, len(resources))
	seen := make(map[string]struct{}, len(resources))
	for _, resource := range resources {
		if _, exists := seen[resource.UserID]; exists {
			continue
		}
		seen[resource.UserID] = struct{}{}
		userIDs = append(userIDs, resource.UserID)
	}
	users, err := repo.UsersByIDs(userIDs)
	if err != nil {
		return nil, err
	}
	items := make([]AdminStorageResourceView, 0, len(resources))
	for _, resource := range resources {
		provider := normalizedResourceProvider(resource.Provider)
		items = append(items, AdminStorageResourceView{
			ID: resource.ID, UserID: resource.UserID, UserName: adminResourceUserName(users[resource.UserID]),
			Kind: resource.Kind, Status: resource.Status, Provider: provider, Bucket: resource.Bucket,
			ObjectKey: resource.ObjectKey, MimeType: resource.MimeType, Size: resource.Size,
			PhysicalBytes: readyResourceBytes(resource), Width: resource.Width, Height: resource.Height, DurationMs: resource.DurationMs,
			FileURL: "/api/admin/resources/" + resource.ID + "/file", CreatedAt: resource.CreatedAt, UpdatedAt: resource.UpdatedAt,
		})
	}
	return &AdminResourcePage{Items: items, Total: total, Page: page, Limit: limit}, nil
}

const (
	adminStorageStatsCacheTTL     = 30 * time.Second
	adminStorageStatsQueryTimeout = 30 * time.Second
)

func cloneAdminStorageStats(src *AdminStorageStats) *AdminStorageStats {
	if src == nil {
		return nil
	}
	dst := *src
	dst.ByKind = slices.Clone(src.ByKind)
	dst.ByProvider = slices.Clone(src.ByProvider)
	if src.Offload.OldestPending != nil {
		oldest := *src.Offload.OldestPending
		dst.Offload.OldestPending = &oldest
	}
	return &dst
}

func (s *Service) AdminStorageStats(actor *model.User) (*AdminStorageStats, error) {
	return s.AdminStorageStatsContext(context.Background(), actor)
}

func (s *Service) AdminStorageStatsContext(ctx context.Context, actor *model.User) (*AdminStorageStats, error) {
	if err := s.RequireAdmin(actor); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.adminStorageStatsMu.Lock()
	if s.adminStorageStatsCache != nil && time.Since(s.adminStorageStatsAt) < adminStorageStatsCacheTTL {
		cached := cloneAdminStorageStats(s.adminStorageStatsCache)
		s.adminStorageStatsMu.Unlock()
		return cached, nil
	}
	s.adminStorageStatsMu.Unlock()

	ch := s.adminStorageStatsGroup.DoChan("admin_storage_stats", func() (any, error) {
		s.adminStorageStatsMu.Lock()
		if s.adminStorageStatsCache != nil && time.Since(s.adminStorageStatsAt) < adminStorageStatsCacheTTL {
			cached := cloneAdminStorageStats(s.adminStorageStatsCache)
			s.adminStorageStatsMu.Unlock()
			return cached, nil
		}
		s.adminStorageStatsMu.Unlock()

		queryCtx, cancel := context.WithTimeout(context.Background(), adminStorageStatsQueryTimeout)
		defer cancel()
		repo := s.repo.WithContext(queryCtx)
		summary, byKind, byProvider, err := repo.ResourceStorageBreakdown()
		if err != nil {
			return nil, err
		}
		offload, err := repo.ResourceOffloadSummary()
		if err != nil {
			return nil, err
		}
		stats := &AdminStorageStats{ResourceStorageSummary: summary, ByKind: byKind, ByProvider: byProvider, Offload: offload}
		s.adminStorageStatsMu.Lock()
		s.adminStorageStatsCache = cloneAdminStorageStats(stats)
		s.adminStorageStatsAt = time.Now()
		s.adminStorageStatsMu.Unlock()
		return stats, nil
	})

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return cloneAdminStorageStats(res.Val.(*AdminStorageStats)), nil
	}
}

func (s *Service) OpenResourceRangeAsAdmin(actor *model.User, id string, rangeHeader string) (*ResourceStream, error) {
	if err := s.RequireAdmin(actor); err != nil {
		return nil, err
	}
	resource, err := s.repo.Resource(strings.TrimSpace(id))
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, NotFound("资源不存在")
		}
		return nil, err
	}
	resource.Provider = normalizedResourceProvider(resource.Provider)
	return s.openResourceRange(resource.UserID, resource, rangeHeader)
}

func (s *Service) PrepareResourceDeliveryAsAdmin(actor *model.User, id string, options ResourceAccessOptions, rangeHeader string) (*ResourceDelivery, error) {
	return s.PrepareResourceDeliveryAsAdminContext(context.Background(), actor, id, options, rangeHeader)
}

func (s *Service) PrepareResourceDeliveryAsAdminContext(ctx context.Context, actor *model.User, id string, options ResourceAccessOptions, rangeHeader string) (*ResourceDelivery, error) {
	if err := s.RequireAdmin(actor); err != nil {
		return nil, err
	}
	resource, err := s.repo.Resource(strings.TrimSpace(id))
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, NotFound("资源不存在")
		}
		return nil, err
	}
	resource.Provider = normalizedResourceProvider(resource.Provider)
	options, err = assets.NormalizeAccessOptions(options, false)
	if err != nil {
		return nil, err
	}
	return s.prepareResourceDeliveryContext(ctx, resource.UserID, resource, options, rangeHeader)
}

func normalizeAdminResourceQuery(query AdminResourceQuery) (repository.AdminResourceFilter, int, int, error) {
	page, limit := normalizeAdminPage(query.Page, query.Limit)
	filter := repository.AdminResourceFilter{
		Keyword:   strings.TrimSpace(query.Keyword),
		Kind:      strings.ToLower(strings.TrimSpace(query.Kind)),
		Status:    strings.ToLower(strings.TrimSpace(query.Status)),
		Provider:  strings.ToLower(strings.TrimSpace(query.Provider)),
		UserQuery: strings.TrimSpace(query.UserQuery),
		Limit:     limit,
		Offset:    (page - 1) * limit,
	}
	if filter.Kind != "" && !oneOf(filter.Kind, "image", "video", "audio", "file", "live2d") {
		return repository.AdminResourceFilter{}, 0, 0, BadAuthRequest("资源类型筛选无效")
	}
	if filter.Status != "" && !oneOf(filter.Status, string(model.ResourceStatusPending), string(model.ResourceStatusReady), string(model.ResourceStatusFailed), string(model.ResourceStatusDeleted)) {
		return repository.AdminResourceFilter{}, 0, 0, BadAuthRequest("资源状态筛选无效")
	}
	if filter.Provider != "" && filter.Provider != "local" && !supportedOSSProvider(filter.Provider) {
		return repository.AdminResourceFilter{}, 0, 0, BadAuthRequest("资源存储位置筛选无效")
	}
	if len(filter.Keyword) > 200 || len(filter.UserQuery) > 160 {
		return repository.AdminResourceFilter{}, 0, 0, BadAuthRequest("资源筛选条件过长")
	}
	return filter, page, limit, nil
}

func normalizedResourceProvider(provider string) string {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" {
		return "local"
	}
	return provider
}

func readyResourceBytes(resource model.Resource) int64 {
	if resource.Status != model.ResourceStatusReady {
		return 0
	}
	return resource.Size
}

func adminResourceUserName(user model.User) string {
	if value := strings.TrimSpace(user.DisplayName); value != "" {
		return value
	}
	if value := strings.TrimSpace(user.Username); value != "" {
		return value
	}
	return user.ID
}

func oneOf(value string, allowed ...string) bool {
	for _, item := range allowed {
		if value == item {
			return true
		}
	}
	return false
}
