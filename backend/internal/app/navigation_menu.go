package app

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"yingce/backend/internal/model"
)

const maxNavigationMenuItems = 30

var navigationMenuIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

var reservedNavigationMenuIDs = map[string]struct{}{
	"home": {}, "assets": {}, "canvas": {}, "projects": {}, "teams": {}, "ecommerce": {},
	"toolbox-image": {}, "toolbox-video": {}, "skills": {}, "plugins": {}, "tasks": {},
	"learning": {}, "community-works": {}, "challenges": {}, "contact-us": {},
}

type NavigationMenuItemInput struct {
	ID           string                        `json:"id"`
	Title        string                        `json:"title"`
	Path         string                        `json:"path"`
	GroupTitle   string                        `json:"groupTitle"`
	GroupOrder   int                           `json:"groupOrder"`
	SortOrder    int                           `json:"sortOrder"`
	Icon         string                        `json:"icon"`
	Enabled      bool                          `json:"enabled"`
	ContactCards []model.NavigationContactCard `json:"contactCards"`
}

const navigationMenuCacheTTL = 30 * time.Second

func cloneNavigationMenuItems(items []model.NavigationMenuItem) []model.NavigationMenuItem {
	cloned := make([]model.NavigationMenuItem, len(items))
	for i, item := range items {
		cloned[i] = item
		if len(item.ContactCards) > 0 {
			cloned[i].ContactCards = append([]model.NavigationContactCard(nil), item.ContactCards...)
		} else {
			cloned[i].ContactCards = []model.NavigationContactCard{}
		}
	}
	return cloned
}

func (s *Service) invalidateNavigationMenuCache() {
	if s == nil {
		return
	}
	s.navigationMenuMu.Lock()
	s.navigationMenuCache = nil
	s.navigationMenuCachedAt = time.Time{}
	s.navigationMenuMu.Unlock()
}

func (s *Service) PublicNavigationMenu() ([]model.NavigationMenuItem, error) {
	now := time.Now()
	s.navigationMenuMu.RLock()
	if s.navigationMenuCache != nil && now.Sub(s.navigationMenuCachedAt) < navigationMenuCacheTTL {
		cached := cloneNavigationMenuItems(s.navigationMenuCache)
		s.navigationMenuMu.RUnlock()
		return cached, nil
	}
	s.navigationMenuMu.RUnlock()

	val, err, _ := s.navigationMenuGroup.Do("navigation_menu", func() (any, error) {
		s.navigationMenuMu.RLock()
		if s.navigationMenuCache != nil && time.Since(s.navigationMenuCachedAt) < navigationMenuCacheTTL {
			cached := cloneNavigationMenuItems(s.navigationMenuCache)
			s.navigationMenuMu.RUnlock()
			return cached, nil
		}
		s.navigationMenuMu.RUnlock()

		items, err := s.repo.NavigationMenuItems(true)
		if err != nil {
			return nil, err
		}
		copyItems := cloneNavigationMenuItems(items)
		s.navigationMenuMu.Lock()
		s.navigationMenuCache = copyItems
		s.navigationMenuCachedAt = time.Now()
		s.navigationMenuMu.Unlock()
		return cloneNavigationMenuItems(items), nil
	})
	if err != nil {
		return nil, err
	}
	return cloneNavigationMenuItems(val.([]model.NavigationMenuItem)), nil
}

func (s *Service) AdminNavigationMenu(actor *model.User) ([]model.NavigationMenuItem, error) {
	if err := s.RequireAdmin(actor); err != nil {
		return nil, err
	}
	return s.repo.NavigationMenuItems(false)
}

func (s *Service) SaveAdminNavigationMenu(actor *model.User, inputs []NavigationMenuItemInput) ([]model.NavigationMenuItem, error) {
	if err := s.RequireAdmin(actor); err != nil {
		return nil, err
	}
	if len(inputs) > maxNavigationMenuItems {
		return nil, BadAuthRequest(fmt.Sprintf("导航菜单最多配置 %d 项", maxNavigationMenuItems))
	}
	currentItems, err := s.repo.NavigationMenuItems(false)
	if err != nil {
		return nil, err
	}
	currentByID := make(map[string]model.NavigationMenuItem, len(currentItems))
	for _, current := range currentItems {
		currentByID[current.ID] = current
	}
	items := make([]model.NavigationMenuItem, 0, len(inputs))
	seen := make(map[string]struct{}, len(inputs))
	totalCount := len(currentByID)
	now := time.Now().UTC()
	for _, input := range inputs {
		item, err := normalizeNavigationMenuItem(input)
		if err != nil {
			return nil, err
		}
		current, exists := currentByID[item.ID]
		if _, reserved := reservedNavigationMenuIDs[item.ID]; reserved && !current.BuiltIn && item.ID != "contact-us" {
			return nil, BadAuthRequest("该菜单标识由系统保留，请使用新的标识")
		}
		if _, duplicate := seen[item.ID]; duplicate {
			return nil, BadAuthRequest("菜单标识不能重复")
		}
		seen[item.ID] = struct{}{}
		if exists {
			item.BuiltIn = current.BuiltIn
			item.CreatedAt = current.CreatedAt
		} else {
			totalCount++
			if totalCount > maxNavigationMenuItems {
				return nil, BadAuthRequest(fmt.Sprintf("导航菜单最多配置 %d 项", maxNavigationMenuItems))
			}
			item.CreatedAt = now
		}
		item.UpdatedAt = now
		items = append(items, *item)
	}
	if err := s.repo.SaveNavigationMenuItems(items); err != nil {
		return nil, err
	}
	s.invalidateNavigationMenuCache()
	return items, nil
}

func (s *Service) SaveAdminNavigationMenuItem(actor *model.User, input NavigationMenuItemInput) (*model.NavigationMenuItem, error) {
	items, err := s.SaveAdminNavigationMenu(actor, []NavigationMenuItemInput{input})
	if err != nil {
		return nil, err
	}
	return &items[0], nil
}

func (s *Service) DeleteAdminNavigationMenuItem(actor *model.User, id string) error {
	if err := s.RequireAdmin(actor); err != nil {
		return err
	}
	items, err := s.repo.NavigationMenuItems(false)
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.ID == id {
			if item.BuiltIn {
				return BadAuthRequest("内置菜单不能删除，可关闭全站显示")
			}
			if err := s.repo.DeleteNavigationMenuItem(id); err != nil {
				return err
			}
			s.invalidateNavigationMenuCache()
			return nil
		}
	}
	return BadAuthRequest("菜单不存在")
}

func normalizeNavigationMenuItem(input NavigationMenuItemInput) (*model.NavigationMenuItem, error) {
	input.ID = strings.TrimSpace(input.ID)
	input.Title = strings.TrimSpace(input.Title)
	input.Path = strings.TrimSpace(input.Path)
	input.GroupTitle = strings.TrimSpace(input.GroupTitle)
	input.Icon = strings.TrimSpace(input.Icon)
	if !navigationMenuIDPattern.MatchString(input.ID) {
		return nil, BadAuthRequest("菜单标识只能使用小写字母、数字和连字符")
	}
	isContactMenu := input.ID == "contact-us"
	if input.Title == "" || len([]rune(input.Title)) > 80 || (!isContactMenu && input.GroupTitle == "") || len([]rune(input.GroupTitle)) > 80 {
		return nil, BadAuthRequest("菜单名称和分组名称不能为空且最多 80 个字符")
	}
	if len(input.Path) > 512 || !strings.HasPrefix(input.Path, "/linghua/") || strings.ContainsAny(input.Path, "\\?#\r\n") || (isContactMenu && input.Path != "/linghua/contact") {
		return nil, BadAuthRequest("Linghua 菜单地址必须以 /linghua/ 开头")
	}
	if input.Icon == "" || len(input.Icon) > 40 {
		return nil, BadAuthRequest("请选择有效的菜单图标")
	}
	if len(input.ContactCards) > 6 {
		return nil, BadAuthRequest("联系我们最多配置 6 张卡片")
	}
	if input.ContactCards == nil {
		input.ContactCards = []model.NavigationContactCard{}
	}
	for index := range input.ContactCards {
		card := &input.ContactCards[index]
		card.Title = strings.TrimSpace(card.Title)
		card.Description = strings.TrimSpace(card.Description)
		card.ImageURL = strings.TrimSpace(card.ImageURL)
		if card.Title == "" || len([]rune(card.Title)) > 80 || len([]rune(card.Description)) > 240 || !validNavigationContactImageURL(card.ImageURL) {
			return nil, BadAuthRequest("联系我们卡片内容无效")
		}
	}
	return &model.NavigationMenuItem{
		ID:           input.ID,
		Title:        input.Title,
		Path:         input.Path,
		GroupTitle:   input.GroupTitle,
		GroupOrder:   input.GroupOrder,
		SortOrder:    input.SortOrder,
		Icon:         input.Icon,
		Enabled:      input.Enabled,
		ContactCards: input.ContactCards,
	}, nil
}

func validNavigationContactImageURL(raw string) bool {
	if raw == "" {
		return true
	}
	if len(raw) > 2048 || hasBackslashOrControl(raw) || strings.HasPrefix(raw, "//") {
		return false
	}
	return strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "https://") || strings.HasPrefix(raw, "http://")
}
