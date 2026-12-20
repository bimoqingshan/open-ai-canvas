package app

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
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
	ids := make(map[string]bool, len(config.Slides))
	for i := range config.Slides {
		config.Slides[i].Eyebrow = strings.TrimSpace(config.Slides[i].Eyebrow)
		config.Slides[i].ActionURL = strings.TrimSpace(config.Slides[i].ActionURL)
		config.Slides[i].VideoURL = strings.TrimSpace(config.Slides[i].VideoURL)
		config.Slides[i].PosterURL = strings.TrimSpace(config.Slides[i].PosterURL)
		slide := config.Slides[i]
		if slide.ID == "" || len(slide.ID) > 80 || ids[slide.ID] || strings.TrimSpace(slide.Title) == "" || len([]rune(slide.Eyebrow)) > 24 || (slide.VideoURL == "" && slide.PosterURL == "") {
			return HomeCarouselConfig{}, BadAuthRequest("首页轮播项目无效")
		}
		if !isSafeCarouselURL(slide.ActionURL) || !isSafeCarouselURL(slide.VideoURL) || !isSafeCarouselURL(slide.PosterURL) {
			return HomeCarouselConfig{}, BadAuthRequest("首页轮播链接必须为相对路径或 http/https 地址")
		}
		ids[slide.ID] = true
	}
	for _, id := range config.RegionRefs.Primary {
		if !ids[id] {
			return HomeCarouselConfig{}, BadAuthRequest("首页轮播引用了不存在的项目")
		}
	}
	for _, id := range config.RegionRefs.Banner {
		if !ids[id] {
			return HomeCarouselConfig{}, BadAuthRequest("首页横幅引用了不存在的项目")
		}
	}
	for _, id := range config.RegionRefs.Support {
		if !ids[id] {
			return HomeCarouselConfig{}, BadAuthRequest("首页精选引用了不存在的项目")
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
	copy(slides, config.Slides)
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
	canvasBasics := newSlide("canvas-basics", "画布入门教程", "13 节短视频带你从零上手无限画布，跑通完整创作流程。", "/tutorials/canvas-basics/00-intro.mp4", "/tutorials/canvas-basics/cover.jpg", "画布入门视频教程封面")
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
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		return true
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(parsed.Scheme)
	return (scheme == "http" || scheme == "https") && parsed.Host != ""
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
