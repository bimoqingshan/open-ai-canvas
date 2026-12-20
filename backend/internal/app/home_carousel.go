package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
)

var legacyHomeCarouselWebpAssetExpr = regexp.MustCompile(`^/(short-drama-styles|home-banner|tutorials/canvas-basics(?:/(?:chapters|posters))?)/([a-zA-Z0-9_-]+)\.jpg$`)

func normalizeHomeCarouselLegacyAssetURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if match := legacyHomeCarouselWebpAssetExpr.FindStringSubmatch(trimmed); len(match) == 3 {
		return "/" + match[1] + "/" + match[2] + ".webp"
	}
	return trimmed
}

func normalizeHomeCarouselConfigAssets(config *HomeCarouselConfig) {
	if config == nil {
		return
	}
	for i := range config.Slides {
		config.Slides[i].PosterURL = normalizeHomeCarouselLegacyAssetURL(config.Slides[i].PosterURL)
	}
}

const (
	maxHomeCarouselDetailContentBytes     = 64 << 10
	maxHomeCarouselDetailContentDepth     = 20
	maxHomeCarouselDetailContentTextRunes = 4000
	maxHomeCarouselURLBytes               = 2048
)

type HomeCarouselConfig struct {
	AutoplayEnabled bool                   `json:"autoplayEnabled"`
	IntervalMS      int                    `json:"intervalMs"`
	Slides          []HomeCarouselSlide    `json:"slides"`
	RegionRefs      HomeCarouselRegionRefs `json:"regionRefs"`
}

type HomeCarouselRegionRefs struct {
	Primary []string `json:"primary"`
	Banner  []string `json:"banner"`
	Support []string `json:"support"`
}

type HomeCarouselSlide struct {
	ID                string          `json:"id"`
	Enabled           bool            `json:"enabled"`
	Eyebrow           string          `json:"eyebrow,omitempty"`
	Title             string          `json:"title"`
	Description       string          `json:"description"`
	VideoURL          string          `json:"videoUrl"`
	PosterURL         string          `json:"posterUrl"`
	AltText           string          `json:"altText"`
	DetailEnabled     bool            `json:"detailEnabled"`
	DetailTitle       string          `json:"detailTitle"`
	DetailContent     json.RawMessage `json:"detailContent"`
	DetailButtonLabel string          `json:"detailButtonLabel"`
	ActionLabel       string          `json:"actionLabel"`
	ActionURL         string          `json:"actionUrl"`
}

func (s *Service) PublicHomeCarousel() (HomeCarouselConfig, error) {
	config, err := s.homeCarouselConfig()
	if err != nil {
		return HomeCarouselConfig{}, err
	}
	active := make([]HomeCarouselSlide, 0, len(config.Slides))
	activeIDs := make(map[string]bool, len(config.Slides))
	for _, slide := range config.Slides {
		if slide.Enabled {
			active = append(active, slide)
			activeIDs[slide.ID] = true
		}
	}
	config.Slides = active
	config.RegionRefs = HomeCarouselRegionRefs{
		Primary: filterActiveSlideRefs(config.RegionRefs.Primary, activeIDs),
		Banner:  filterActiveSlideRefs(config.RegionRefs.Banner, activeIDs),
		Support: filterActiveSlideRefs(config.RegionRefs.Support, activeIDs),
	}
	return config, nil
}

func filterActiveSlideRefs(refs []string, activeIDs map[string]bool) []string {
	if len(refs) == 0 {
		return []string{}
	}
	filtered := make([]string, 0, len(refs))
	for _, id := range refs {
		if activeIDs[id] {
			filtered = append(filtered, id)
		}
	}
	return filtered
}

func (s *Service) AdminHomeCarousel(actor *model.User) (HomeCarouselConfig, error) {
	if err := s.RequireAdmin(actor); err != nil {
		return HomeCarouselConfig{}, err
	}
	return s.homeCarouselConfigFresh()
}

func (s *Service) UpdateAdminHomeCarousel(actor *model.User, config HomeCarouselConfig) (HomeCarouselConfig, error) {
	if err := s.RequireAdmin(actor); err != nil {
		return HomeCarouselConfig{}, err
	}
	if config.IntervalMS < 3000 || config.IntervalMS > 15000 || len(config.Slides) == 0 || len(config.Slides) > 8 {
		return HomeCarouselConfig{}, BadAuthRequest("首页轮播配置无效")
	}
	slidesByID := make(map[string]HomeCarouselSlide, len(config.Slides))
	for i := range config.Slides {
		config.Slides[i].Eyebrow = strings.TrimSpace(config.Slides[i].Eyebrow)
		config.Slides[i].Title = strings.TrimSpace(config.Slides[i].Title)
		config.Slides[i].Description = strings.TrimSpace(config.Slides[i].Description)
		config.Slides[i].AltText = strings.TrimSpace(config.Slides[i].AltText)
		config.Slides[i].DetailTitle = strings.TrimSpace(config.Slides[i].DetailTitle)
		config.Slides[i].DetailButtonLabel = strings.TrimSpace(config.Slides[i].DetailButtonLabel)
		config.Slides[i].ActionLabel = strings.TrimSpace(config.Slides[i].ActionLabel)
		config.Slides[i].ActionURL = strings.TrimSpace(config.Slides[i].ActionURL)
		config.Slides[i].VideoURL = strings.TrimSpace(config.Slides[i].VideoURL)
		config.Slides[i].PosterURL = normalizeHomeCarouselLegacyAssetURL(config.Slides[i].PosterURL)
		slide := config.Slides[i]
		if _, exists := slidesByID[slide.ID]; slide.ID == "" || len(slide.ID) > 80 || exists ||
			slide.Title == "" || utf8.RuneCountInString(slide.Title) > 200 ||
			utf8.RuneCountInString(slide.Eyebrow) > 24 ||
			utf8.RuneCountInString(slide.Description) > 1000 ||
			utf8.RuneCountInString(slide.AltText) > 200 ||
			utf8.RuneCountInString(slide.DetailTitle) > 200 ||
			utf8.RuneCountInString(slide.DetailButtonLabel) > 80 ||
			utf8.RuneCountInString(slide.ActionLabel) > 80 ||
			(slide.VideoURL == "" && slide.PosterURL == "") {
			return HomeCarouselConfig{}, BadAuthRequest("首页轮播项目无效")
		}
		if len(slide.ActionURL) > maxHomeCarouselURLBytes || len(slide.VideoURL) > maxHomeCarouselURLBytes || len(slide.PosterURL) > maxHomeCarouselURLBytes ||
			!isSafeCarouselURL(slide.ActionURL) || !isSafeCarouselURL(slide.VideoURL) || !isSafeCarouselURL(slide.PosterURL) {
			return HomeCarouselConfig{}, BadAuthRequest("首页轮播链接必须为相对路径或 https 地址")
		}
		if err := validateHomeCarouselDetailContent(slide.DetailContent); err != nil {
			return HomeCarouselConfig{}, err
		}
		slidesByID[slide.ID] = slide
	}
	for _, id := range config.RegionRefs.Primary {
		if _, ok := slidesByID[id]; !ok {
			return HomeCarouselConfig{}, BadAuthRequest("首页轮播引用了不存在的项目")
		}
	}
	for _, id := range config.RegionRefs.Banner {
		slide, ok := slidesByID[id]
		if !ok {
			return HomeCarouselConfig{}, BadAuthRequest("首页横幅引用了不存在的项目")
		}
		if slide.PosterURL == "" {
			return HomeCarouselConfig{}, BadAuthRequest("首页横幅和精选项目必须配置封面图")
		}
	}
	for _, id := range config.RegionRefs.Support {
		slide, ok := slidesByID[id]
		if !ok {
			return HomeCarouselConfig{}, BadAuthRequest("首页精选引用了不存在的项目")
		}
		if slide.PosterURL == "" {
			return HomeCarouselConfig{}, BadAuthRequest("首页横幅和精选项目必须配置封面图")
		}
	}
	if len(config.RegionRefs.Primary) == 0 {
		return HomeCarouselConfig{}, BadAuthRequest("首页主视觉至少需要一个项目")
	}
	data, err := json.Marshal(config)
	if err != nil {
		return HomeCarouselConfig{}, err
	}
	setting := &model.HomeCarouselSetting{ID: "home", ConfigJSON: string(data), UpdatedBy: actor.ID, UpdatedAt: time.Now().UTC()}
	if err := s.repo.SaveHomeCarouselSetting(setting); err != nil {
		return HomeCarouselConfig{}, err
	}
	s.invalidateHomeCarouselConfigCache()
	return config, nil
}

const homeCarouselCacheTTL = 30 * time.Second

func cloneHomeCarouselConfig(config HomeCarouselConfig) HomeCarouselConfig {
	slides := make([]HomeCarouselSlide, len(config.Slides))
	for i, slide := range config.Slides {
		slide.DetailContent = bytes.Clone(slide.DetailContent)
		slides[i] = slide
	}
	config.Slides = slides
	config.RegionRefs.Primary = append([]string(nil), config.RegionRefs.Primary...)
	config.RegionRefs.Banner = append([]string(nil), config.RegionRefs.Banner...)
	config.RegionRefs.Support = append([]string(nil), config.RegionRefs.Support...)
	return config
}

func (s *Service) invalidateHomeCarouselConfigCache() {
	if s == nil {
		return
	}
	s.homeCarouselMu.Lock()
	s.homeCarouselCache = nil
	s.homeCarouselCachedAt = time.Time{}
	s.homeCarouselMu.Unlock()
}

func (s *Service) homeCarouselConfig() (HomeCarouselConfig, error) {
	now := time.Now()
	s.homeCarouselMu.RLock()
	if s.homeCarouselCache != nil && now.Sub(s.homeCarouselCachedAt) < homeCarouselCacheTTL {
		cached := cloneHomeCarouselConfig(*s.homeCarouselCache)
		s.homeCarouselMu.RUnlock()
		return cached, nil
	}
	s.homeCarouselMu.RUnlock()
	val, err, _ := s.homeCarouselGroup.Do("home_carousel", func() (any, error) {
		s.homeCarouselMu.RLock()
		if s.homeCarouselCache != nil && time.Since(s.homeCarouselCachedAt) < homeCarouselCacheTTL {
			cached := cloneHomeCarouselConfig(*s.homeCarouselCache)
			s.homeCarouselMu.RUnlock()
			return cached, nil
		}
		s.homeCarouselMu.RUnlock()
		return s.homeCarouselConfigFresh()
	})
	if err != nil {
		return HomeCarouselConfig{}, err
	}
	return cloneHomeCarouselConfig(val.(HomeCarouselConfig)), nil
}

func (s *Service) homeCarouselConfigFresh() (HomeCarouselConfig, error) {
	setting, err := s.repo.HomeCarouselSetting()
	var config HomeCarouselConfig
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return HomeCarouselConfig{}, err
		}
		config = defaultHomeCarouselConfig()
	} else if err := json.Unmarshal([]byte(setting.ConfigJSON), &config); err != nil {
		return HomeCarouselConfig{}, err
	}
	normalizeHomeCarouselConfigAssets(&config)
	copyVal := cloneHomeCarouselConfig(config)
	s.homeCarouselMu.Lock()
	s.homeCarouselCache = &copyVal
	s.homeCarouselCachedAt = time.Now()
	s.homeCarouselMu.Unlock()
	return cloneHomeCarouselConfig(config), nil
}

func defaultHomeCarouselConfig() HomeCarouselConfig {
	newSlide := func(id, title, description, videoURL, posterURL, altText string) HomeCarouselSlide {
		return HomeCarouselSlide{ID: id, Enabled: true, Title: title, Description: description, VideoURL: videoURL, PosterURL: posterURL, AltText: altText, DetailContent: json.RawMessage(`{"type":"doc","content":[]}`), DetailButtonLabel: "了解详情", ActionLabel: "开始创作", ActionURL: "/create"}
	}
	canvasBasics := newSlide("canvas-basics", "画布入门教程", "13 节短视频带你从零上手无限画布，跑通完整创作流程。", "/tutorials/canvas-basics/00-intro.mp4", "/tutorials/canvas-basics/cover.webp", "画布入门视频教程封面")
	canvasBasics.ActionLabel = "开始学习"
	canvasBasics.ActionURL = "/linghua/guide"
	return HomeCarouselConfig{
		AutoplayEnabled: true,
		IntervalMS:      6500,
		RegionRefs: HomeCarouselRegionRefs{
			Primary: []string{"minimax-h3", "director-studio", "fantasy-storytelling"},
			Banner:  []string{"seedance-2-5", "fantasy-storytelling", "minimax-h3"},
			Support: []string{"canvas-basics", "director-studio"},
		},
		Slides: []HomeCarouselSlide{
			newSlide("minimax-h3", "MiniMax-H3", "让运动、光线与空间保持同一个叙事方向。", "/home-banner/minimax-h3-wide.mp4", "/short-drama-styles/cyberpunk-neon.webp", "MiniMax-H3 视频生成推荐"),
			newSlide("seedance-2-5", "Seedance 2.5", "把动作、镜头与光线组织成连贯的动态画面。", "/home-banner/seedance-2-5-wide.mp4", "/short-drama-styles/urban-live-action.webp", "Seedance 2.5 视频生成推荐"),
			newSlide("director-studio", "导演工作台", "从人物、空间与光线出发，梳理镜头表达。", "/home-banner/director-studio-wide.mp4", "/short-drama-styles/suspense-noir.webp", "导演工作台推荐"),
			canvasBasics,
			newSlide("fantasy-storytelling", "奇幻叙事", "从一个画面开始，让故事继续向前。", "/home-banner/studio-feature-wide.mp4", "/short-drama-styles/fantasy-3d.webp", "奇幻视觉创作推荐"),
		},
	}
}

type LearningSquareConfig struct {
	Enabled        bool     `json:"enabled"`
	Title          string   `json:"title"`
	Description    string   `json:"description"`
	VisibleSources []string `json:"visibleSources"`
}

func defaultLearningSquareConfig() LearningSquareConfig {
	return LearningSquareConfig{Enabled: true, Title: "灵感大厅", Description: "每天换一批推荐，新上架的排在前面。点开查看完整提示词，用喜欢的创意继续创作。", VisibleSources: []string{"original", "chatgpt-prompts", "seedance", "haohaoxue", "youmind"}}
}

func (s *Service) PublicLearningSquareConfig() (LearningSquareConfig, error) {
	return s.learningSquareConfig()
}

func (s *Service) AdminLearningSquareConfig(actor *model.User) (LearningSquareConfig, error) {
	if err := s.RequireAdmin(actor); err != nil {
		return LearningSquareConfig{}, err
	}
	return s.learningSquareConfigFresh()
}

func (s *Service) UpdateAdminLearningSquareConfig(actor *model.User, config LearningSquareConfig) (LearningSquareConfig, error) {
	if err := s.RequireAdmin(actor); err != nil {
		return LearningSquareConfig{}, err
	}
	config.Title = strings.TrimSpace(config.Title)
	config.Description = strings.TrimSpace(config.Description)
	if config.Title == "" || len([]rune(config.Title)) > 80 || len([]rune(config.Description)) > 500 {
		return LearningSquareConfig{}, BadAuthRequest("学习广场标题必填且不能超过 80 个字，说明不能超过 500 个字")
	}
	allowed := map[string]bool{"original": true, "chatgpt-prompts": true, "seedance": true, "haohaoxue": true, "youmind": true}
	seen := map[string]bool{}
	for _, source := range config.VisibleSources {
		if !allowed[source] || seen[source] {
			return LearningSquareConfig{}, BadAuthRequest("学习广场来源配置无效")
		}
		seen[source] = true
	}
	data, err := json.Marshal(config)
	if err != nil {
		return LearningSquareConfig{}, err
	}
	setting := &model.LearningSquareSetting{ID: "learning-square", ConfigJSON: string(data), UpdatedBy: actor.ID, UpdatedAt: time.Now().UTC()}
	if err := s.repo.SaveLearningSquareSetting(setting); err != nil {
		return LearningSquareConfig{}, err
	}
	s.invalidateLearningSquareConfigCache()
	return config, nil
}

func cloneLearningSquareConfig(config LearningSquareConfig) LearningSquareConfig {
	config.VisibleSources = append([]string(nil), config.VisibleSources...)
	return config
}

func (s *Service) invalidateLearningSquareConfigCache() {
	if s == nil {
		return
	}
	s.learningSquareMu.Lock()
	s.learningSquareCache = nil
	s.learningSquareCachedAt = time.Time{}
	s.learningSquareMu.Unlock()
}

func isSafeCarouselURL(raw string) bool {
	if raw == "" {
		return true
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return false
		}
	}
	if strings.HasPrefix(raw, "/") {
		return !strings.HasPrefix(raw, "//") && !strings.Contains(raw, "\\")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return strings.EqualFold(parsed.Scheme, "https") && parsed.Hostname() != "" && parsed.User == nil
}

func validateHomeCarouselDetailContent(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if len(trimmed) > maxHomeCarouselDetailContentBytes {
		return BadAuthRequest("首页轮播详情内容不能超过 64KB")
	}
	var root map[string]any
	if err := json.Unmarshal(trimmed, &root); err != nil || root == nil {
		return BadAuthRequest("首页轮播详情内容格式无效")
	}
	if docType, _ := root["type"].(string); docType != "doc" {
		return BadAuthRequest("首页轮播详情内容格式无效")
	}
	textRunes := 0
	var walk func(node map[string]any, depth int) error
	walk = func(node map[string]any, depth int) error {
		if depth > maxHomeCarouselDetailContentDepth {
			return BadAuthRequest("首页轮播详情内容层级过深")
		}
		nodeType, ok := node["type"].(string)
		if !ok || strings.TrimSpace(nodeType) == "" {
			return BadAuthRequest("首页轮播详情内容格式无效")
		}
		if textVal, hasText := node["text"]; hasText && textVal != nil {
			text, ok := textVal.(string)
			if !ok {
				return BadAuthRequest("首页轮播详情内容格式无效")
			}
			textRunes += utf8.RuneCountInString(text)
			if textRunes > maxHomeCarouselDetailContentTextRunes {
				return BadAuthRequest("首页轮播详情内容不能超过 4000 个字")
			}
		}
		if marksVal, hasMarks := node["marks"]; hasMarks && marksVal != nil {
			marks, ok := marksVal.([]any)
			if !ok {
				return BadAuthRequest("首页轮播详情内容格式无效")
			}
			for _, item := range marks {
				mark, ok := item.(map[string]any)
				if !ok {
					return BadAuthRequest("首页轮播详情内容格式无效")
				}
				if markType, _ := mark["type"].(string); markType == "link" {
					attrs, _ := mark["attrs"].(map[string]any)
					hrefRaw, _ := attrs["href"].(string)
					href := strings.TrimSpace(hrefRaw)
					if href == "" || len(href) > maxHomeCarouselURLBytes || !isSafeCarouselURL(href) {
						return BadAuthRequest("首页轮播详情链接必须为相对路径或 https 地址")
					}
				}
			}
		}
		if contentVal, hasContent := node["content"]; hasContent && contentVal != nil {
			children, ok := contentVal.([]any)
			if !ok {
				return BadAuthRequest("首页轮播详情内容格式无效")
			}
			for _, childItem := range children {
				child, ok := childItem.(map[string]any)
				if !ok {
					return BadAuthRequest("首页轮播详情内容格式无效")
				}
				if err := walk(child, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(root, 0)
}

func (s *Service) learningSquareConfig() (LearningSquareConfig, error) {
	now := time.Now()
	s.learningSquareMu.RLock()
	if s.learningSquareCache != nil && now.Sub(s.learningSquareCachedAt) < homeCarouselCacheTTL {
		cached := cloneLearningSquareConfig(*s.learningSquareCache)
		s.learningSquareMu.RUnlock()
		return cached, nil
	}
	s.learningSquareMu.RUnlock()
	val, err, _ := s.learningSquareGroup.Do("learning_square", func() (any, error) {
		s.learningSquareMu.RLock()
		if s.learningSquareCache != nil && time.Since(s.learningSquareCachedAt) < homeCarouselCacheTTL {
			cached := cloneLearningSquareConfig(*s.learningSquareCache)
			s.learningSquareMu.RUnlock()
			return cached, nil
		}
		s.learningSquareMu.RUnlock()
		return s.learningSquareConfigFresh()
	})
	if err != nil {
		return LearningSquareConfig{}, err
	}
	return cloneLearningSquareConfig(val.(LearningSquareConfig)), nil
}

func (s *Service) learningSquareConfigFresh() (LearningSquareConfig, error) {
	setting, err := s.repo.LearningSquareSetting()
	var config LearningSquareConfig
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return LearningSquareConfig{}, err
		}
		config = defaultLearningSquareConfig()
	} else if err := json.Unmarshal([]byte(setting.ConfigJSON), &config); err != nil {
		return LearningSquareConfig{}, err
	}
	copyVal := cloneLearningSquareConfig(config)
	s.learningSquareMu.Lock()
	s.learningSquareCache = &copyVal
	s.learningSquareCachedAt = time.Now()
	s.learningSquareMu.Unlock()
	return cloneLearningSquareConfig(config), nil
}
