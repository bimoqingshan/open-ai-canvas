package app

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"yingce/backend/internal/imagebilling"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"

	"gorm.io/gorm"
)

const (
	ExternalTokenPrefix      = "lhtv_"
	ExternalMaxActiveTokens  = 20
	ExternalMaxTotalTokens   = 100
	ExternalScopeRead        = "read"
	ExternalScopeGenerate    = "generate"
	ExternalScopeAssets      = "assets"
	ExternalScopeCanvas      = "canvas"
	ExternalScopeDrama       = "drama"
	ExternalScopeSkills      = "skills"
	externalTouchMinInterval = time.Minute
)

var validExternalScopes = []string{
	ExternalScopeRead,
	ExternalScopeGenerate,
	ExternalScopeAssets,
	ExternalScopeCanvas,
	ExternalScopeDrama,
	ExternalScopeSkills,
}

type ExternalAccessTokenView struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	TokenPrefix string     `json:"tokenPrefix"`
	Scopes      []string   `json:"scopes"`
	Status      string     `json:"status"`
	ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
	LastUsedAt  *time.Time `json:"lastUsedAt,omitempty"`
	LastUsedIP  string     `json:"lastUsedIp,omitempty"`
	RevokedAt   *time.Time `json:"revokedAt,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
}

func (v *ExternalAccessTokenView) HasScope(scope string) bool {
	if v == nil {
		return true
	}
	return slices.Contains(v.Scopes, scope)
}

type CreateExternalAccessTokenRequest struct {
	Name          string   `json:"name"`
	Scopes        []string `json:"scopes"`
	ExpiresInDays int      `json:"expiresInDays"`
}

type CreateExternalAccessTokenResult struct {
	Token      ExternalAccessTokenView `json:"token"`
	PlainToken string                  `json:"plainToken"`
}

type ExternalCLIWhoAmIResponse struct {
	User         ExternalCLIUserSummary   `json:"user"`
	Wallet       ExternalCLIWalletSummary `json:"wallet"`
	Token        *ExternalAccessTokenView `json:"token,omitempty"`
	AuthMode     string                   `json:"authMode"`
	BrandName    string                   `json:"brandName"`
	ServerOrigin string                   `json:"serverOrigin"`
	APIBaseURL   string                   `json:"apiBaseUrl"`
	Capabilities []string                 `json:"capabilities"`
	ModelCounts  map[string]int           `json:"modelCounts"`
}

type ExternalCLIUserSummary struct {
	ID          string         `json:"id"`
	Username    string         `json:"username"`
	DisplayName string         `json:"displayName"`
	Role        model.UserRole `json:"role"`
}

type ExternalCLIWalletSummary struct {
	Enabled               bool   `json:"enabled"`
	AvailableMicrocredits int64  `json:"availableMicrocredits"`
	ReservedMicrocredits  int64  `json:"reservedMicrocredits"`
	AvailableCredits      string `json:"availableCredits"`
}

type ExternalCLIModelItem struct {
	ID                    string                        `json:"id"`
	ChannelID             string                        `json:"channelId"`
	ChannelName           string                        `json:"channelName"`
	ModelKey              string                        `json:"modelKey"`
	DisplayName           string                        `json:"displayName"`
	Capability            string                        `json:"capability"`
	Description           string                        `json:"description,omitempty"`
	PriceLabel            string                        `json:"priceLabel,omitempty"`
	PricingMode           string                        `json:"pricingMode,omitempty"`
	DisplayPrice          *int64                        `json:"displayPrice,omitempty"`
	DisplayPriceCredits   string                        `json:"displayPriceCredits,omitempty"`
	ReferenceVideoBilling bool                          `json:"referenceVideoBilling,omitempty"`
	PriceTiers            []PublicChannelModelPriceTier `json:"priceTiers"`
	Available             bool                          `json:"available"`
	DefaultOptions        map[string]any                `json:"defaultOptions,omitempty"`
	CapabilityConfig      map[string]any                `json:"capabilityConfig,omitempty"`
	Tags                  []model.ChannelModelTag       `json:"tags,omitempty"`
}

type ExternalCLIModelsResponse struct {
	Total           int                    `json:"total"`
	Counts          map[string]int         `json:"counts"`
	PricingUnit     string                 `json:"pricingUnit"`
	PricingScale    int64                  `json:"pricingScale"`
	PricingGuidance string                 `json:"pricingGuidance"`
	Models          []ExternalCLIModelItem `json:"models"`
}

type ExternalCLIGenerateRequest struct {
	Type             string         `json:"type"`
	Prompt           string         `json:"prompt"`
	ChannelID        string         `json:"channelId,omitempty"`
	Model            string         `json:"model,omitempty"`
	ProjectID        string         `json:"projectId,omitempty"`
	AspectRatio      string         `json:"aspectRatio,omitempty"`
	Size             string         `json:"size,omitempty"`
	Resolution       string         `json:"resolution,omitempty"`
	Quality          string         `json:"quality,omitempty"`
	Count            int            `json:"count,omitempty"`
	Duration         int            `json:"duration,omitempty"`
	GenerateAudio    *bool          `json:"generateAudio,omitempty"`
	Voice            string         `json:"voice,omitempty"`
	AudioFormat      string         `json:"audioFormat,omitempty"`
	AudioSpeed       string         `json:"audioSpeed,omitempty"`
	SystemPrompt     string         `json:"systemPrompt,omitempty"`
	ImageResourceIDs []string       `json:"imageResourceIds,omitempty"`
	VideoResourceIDs []string       `json:"videoResourceIds,omitempty"`
	AudioResourceIDs []string       `json:"audioResourceIds,omitempty"`
	IdempotencyKey   string         `json:"idempotencyKey,omitempty"`
	Input            map[string]any `json:"input,omitempty"`
	TraceID          string         `json:"-"`
	RequestID        string         `json:"-"`
}

type ExternalCLITaskOutput struct {
	Kind         string `json:"kind"`
	ResourceID   string `json:"resourceId,omitempty"`
	DownloadPath string `json:"downloadPath,omitempty"`
	URL          string `json:"url,omitempty"`
	MimeType     string `json:"mimeType,omitempty"`
	Width        int    `json:"width,omitempty"`
	Height       int    `json:"height,omitempty"`
	DurationMs   int64  `json:"durationMs,omitempty"`
	Text         string `json:"text,omitempty"`
}

type ExternalCLITaskView struct {
	ID          string                  `json:"id"`
	Type        string                  `json:"type"`
	Status      model.TaskStatus        `json:"status"`
	Stage       string                  `json:"stage"`
	Progress    int                     `json:"progress"`
	Prompt      string                  `json:"prompt"`
	Model       string                  `json:"model"`
	ProjectID   string                  `json:"projectId,omitempty"`
	Error       string                  `json:"error,omitempty"`
	TextOutput  string                  `json:"textOutput,omitempty"`
	Outputs     []ExternalCLITaskOutput `json:"outputs"`
	CreatedAt   time.Time               `json:"createdAt"`
	StartedAt   *time.Time              `json:"startedAt,omitempty"`
	CompletedAt *time.Time              `json:"completedAt,omitempty"`
	UpdatedAt   time.Time               `json:"updatedAt"`
}

type ExternalCLICanvasSummary struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	NodeCount int       `json:"nodeCount"`
	EdgeCount int       `json:"edgeCount"`
	Revision  int64     `json:"revision"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type ExternalCLICanvasDetail struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Revision  int64           `json:"revision"`
	NodeCount int             `json:"nodeCount"`
	EdgeCount int             `json:"edgeCount"`
	Mode      string          `json:"mode,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	Node      json.RawMessage `json:"node,omitempty"`
	*ExternalCLICanvasOverview
}

type ExternalCLICanvasOverview struct {
	Nodes                []map[string]any  `json:"nodes"`
	Connections          []json.RawMessage `json:"connections"`
	TruncatedNodes       bool              `json:"truncatedNodes"`
	TruncatedConnections bool              `json:"truncatedConnections"`
}

type ExternalCLISkillDetail struct {
	Skill    *SkillItem             `json:"skill"`
	Files    []SkillPackageFileItem `json:"files"`
	SkillMD  string                 `json:"skillMd,omitempty"`
	FilePath string                 `json:"filePath,omitempty"`
}

func (s *Service) ListExternalAccessTokens(user *model.User) ([]ExternalAccessTokenView, error) {
	if user == nil {
		return nil, Unauthorized("请先登录")
	}
	records, err := s.repo.ListExternalAccessTokens(user.ID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	views := make([]ExternalAccessTokenView, 0, len(records))
	for _, record := range records {
		views = append(views, externalTokenView(record, now))
	}
	return views, nil
}

func (s *Service) CreateExternalAccessToken(user *model.User, req CreateExternalAccessTokenRequest) (*CreateExternalAccessTokenResult, error) {
	if user == nil {
		return nil, Unauthorized("请先登录")
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, BadAuthRequest("请输入密钥名称")
	}
	if utf8.RuneCountInString(name) > 60 {
		return nil, BadAuthRequest("密钥名称不能超过 60 个字符")
	}
	scopes, err := normalizeExternalScopes(req.Scopes)
	if err != nil {
		return nil, err
	}
	if req.ExpiresInDays < 0 || req.ExpiresInDays > 365 {
		return nil, BadAuthRequest("有效期必须在 0（永不过期）到 365 天之间")
	}
	now := time.Now().UTC()
	plainToken, err := generateExternalPlainToken()
	if err != nil {
		return nil, fmt.Errorf("生成接入密钥失败：%w", err)
	}
	scopesBytes, err := json.Marshal(scopes)
	if err != nil {
		return nil, err
	}
	var expiresAt *time.Time
	if req.ExpiresInDays > 0 {
		value := now.Add(time.Duration(req.ExpiresInDays) * 24 * time.Hour)
		expiresAt = &value
	}
	record := model.ExternalAccessToken{
		ID:          newID(),
		UserID:      user.ID,
		Name:        name,
		TokenPrefix: maskExternalToken(plainToken),
		TokenHash:   hashExternalToken(plainToken),
		ScopesJSON:  string(scopesBytes),
		ExpiresAt:   expiresAt,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := s.repo.CreateExternalAccessTokenWithLimit(&record, now, ExternalMaxActiveTokens, ExternalMaxTotalTokens); err != nil {
		if errors.Is(err, repository.ErrExternalAccessTokenActiveLimitExceeded) {
			return nil, BadAuthRequest(fmt.Sprintf("单个账号最多保留 %d 个有效接入密钥，请先吊销或删除闲置密钥", ExternalMaxActiveTokens))
		}
		if errors.Is(err, repository.ErrExternalAccessTokenTotalLimitExceeded) {
			return nil, BadAuthRequest(fmt.Sprintf("单个账号最多保存 %d 条接入密钥记录，请先删除不再使用的历史密钥", ExternalMaxTotalTokens))
		}
		return nil, err
	}
	return &CreateExternalAccessTokenResult{
		Token:      externalTokenView(record, now),
		PlainToken: plainToken,
	}, nil
}

func (s *Service) RevokeExternalAccessToken(user *model.User, id string) (*ExternalAccessTokenView, error) {
	if user == nil {
		return nil, Unauthorized("请先登录")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, BadAuthRequest("缺少密钥 ID")
	}
	now := time.Now().UTC()
	record, err := s.repo.ExternalAccessTokenByID(user.ID, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, NotFound("接入密钥不存在")
		}
		return nil, err
	}
	if record.RevokedAt == nil {
		if _, err := s.repo.RevokeExternalAccessToken(user.ID, id, now); err != nil {
			return nil, err
		}
		record.RevokedAt = &now
		record.UpdatedAt = now
	}
	view := externalTokenView(*record, now)
	return &view, nil
}

func (s *Service) DeleteExternalAccessToken(user *model.User, id string) error {
	if user == nil {
		return Unauthorized("请先登录")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return BadAuthRequest("缺少密钥 ID")
	}
	deleted, err := s.repo.DeleteExternalAccessToken(user.ID, id)
	if err != nil {
		return err
	}
	if !deleted {
		return NotFound("接入密钥不存在")
	}
	return nil
}

func (s *Service) AuthenticateExternalAccessToken(rawToken string, clientIP string) (*model.User, *ExternalAccessTokenView, error) {
	rawToken = strings.TrimSpace(rawToken)
	if !strings.HasPrefix(rawToken, ExternalTokenPrefix) || len(rawToken) < len(ExternalTokenPrefix)+16 {
		return nil, nil, Unauthorized("无效的接入密钥")
	}
	record, err := s.repo.ExternalAccessTokenByHash(hashExternalToken(rawToken))
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, Unauthorized("接入密钥无效或已删除")
		}
		return nil, nil, err
	}
	now := time.Now().UTC()
	if record.RevokedAt != nil {
		return nil, nil, Unauthorized("该接入密钥已被吊销，请重新生成")
	}
	if record.ExpiresAt != nil && !record.ExpiresAt.After(now) {
		return nil, nil, Unauthorized("该接入密钥已过期，请重新生成")
	}
	user, err := s.repo.User(record.UserID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, Unauthorized("密钥关联账号不存在")
		}
		return nil, nil, err
	}
	if user.Status != model.UserStatusActive {
		return nil, nil, Forbidden("当前账号不可用")
	}
	trimmedIP := strings.TrimSpace(clientIP)
	if len(trimmedIP) > 64 {
		trimmedIP = trimmedIP[:64]
	}
	if record.LastUsedAt == nil || now.Sub(*record.LastUsedAt) >= externalTouchMinInterval || record.LastUsedIP != trimmedIP {
		_ = s.repo.TouchExternalAccessTokenUsage(record.ID, now, trimmedIP)
		record.LastUsedAt = &now
		record.LastUsedIP = trimmedIP
	}
	view := externalTokenView(*record, now)
	return user, &view, nil
}

func (s *Service) ExternalCLIWhoAmI(user *model.User, token *ExternalAccessTokenView, origin string) (*ExternalCLIWhoAmIResponse, error) {
	return s.ExternalCLIWhoAmIWithOptions(user, token, origin, true)
}

func (s *Service) ExternalCLIWhoAmIWithOptions(user *model.User, token *ExternalAccessTokenView, origin string, includeModelCounts bool) (*ExternalCLIWhoAmIResponse, error) {
	if user == nil {
		return nil, Unauthorized("请先登录")
	}
	brandName := "LingHuaTV"
	if appearance, err := s.Appearance(); err == nil && appearance != nil && strings.TrimSpace(appearance.BrandName) != "" {
		brandName = strings.TrimSpace(appearance.BrandName)
	}
	wallet := ExternalCLIWalletSummary{AvailableCredits: "0"}
	if enabled, err := s.FeatureEnabled(FeatureCredits); err == nil && enabled {
		wallet.Enabled = true
		if account, accErr := s.repo.CreditAccount(user.ID); accErr == nil && account != nil {
			wallet.AvailableMicrocredits = account.AvailableMicrocredits
			wallet.ReservedMicrocredits = account.ReservedMicrocredits
			wallet.AvailableCredits = formatExternalCredits(account.AvailableMicrocredits)
		}
	}
	modelCounts := map[string]int{"image": 0, "video": 0, "text": 0, "audio": 0}
	if includeModelCounts {
		if modelsResp, err := s.ExternalCLIModels(user, ""); err == nil && modelsResp != nil {
			modelCounts = modelsResp.Counts
		}
	}
	authMode := "session"
	if token != nil {
		authMode = "token"
	}
	cleanOrigin := strings.TrimRight(strings.TrimSpace(origin), "/")
	apiBase := "/api"
	if cleanOrigin != "" {
		apiBase = cleanOrigin + "/api"
	}
	return &ExternalCLIWhoAmIResponse{
		User: ExternalCLIUserSummary{
			ID:          user.ID,
			Username:    user.Username,
			DisplayName: user.DisplayName,
			Role:        user.Role,
		},
		Wallet:       wallet,
		Token:        token,
		AuthMode:     authMode,
		BrandName:    brandName,
		ServerOrigin: cleanOrigin,
		APIBaseURL:   apiBase,
		Capabilities: slices.Clone(validExternalScopes),
		ModelCounts:  modelCounts,
	}, nil
}

func (s *Service) ExternalCLIModels(user *model.User, capabilityFilter string) (*ExternalCLIModelsResponse, error) {
	return s.ExternalCLISearchModels(user, capabilityFilter, "", "")
}

func (s *Service) ExternalCLISearchModels(user *model.User, capabilityFilter, query, channelID string) (*ExternalCLIModelsResponse, error) {
	if user == nil {
		return nil, Unauthorized("请先登录")
	}
	catalog, err := s.ModelCatalogForUser(user, nil)
	if err != nil {
		return nil, err
	}
	filter := normalizeExternalCapability(capabilityFilter)
	query = strings.ToLower(strings.TrimSpace(query))
	channelID = strings.TrimSpace(channelID)
	counts := map[string]int{"image": 0, "video": 0, "text": 0, "audio": 0}
	items := make([]ExternalCLIModelItem, 0)
	for _, ch := range catalog.Channels {
		if channelID != "" && channelID != ch.ID {
			continue
		}
		channelName := strings.TrimSpace(ch.DisplayName)
		if channelName == "" {
			channelName = strings.TrimSpace(ch.Name)
		}
		for _, m := range ch.Models {
			if query != "" && !strings.Contains(strings.ToLower(m.ID), query) && !strings.Contains(strings.ToLower(m.ModelKey), query) && !strings.Contains(strings.ToLower(m.DisplayName), query) {
				continue
			}
			capName := strings.ToLower(strings.TrimSpace(m.Capability))
			if capName != "" {
				counts[capName]++
			}
			if filter != "" && capName != filter {
				continue
			}
			displayName := strings.TrimSpace(m.DisplayName)
			if displayName == "" {
				displayName = m.ModelKey
			}
			priceTiers := externalCLIPriceTiersWithCredits(m.PriceTiers)
			var displayPrice *int64
			displayPriceCredits := ""
			if m.DisplayPrice != nil {
				value := *m.DisplayPrice
				displayPrice = &value
				displayPriceCredits = formatCreditAmount(value)
			}
			priceLabel := formatExternalCLIModelPriceLabel(capName, priceTiers, m.ReferenceVideoBilling, m.PriceLabel)
			items = append(items, ExternalCLIModelItem{
				ID:                    m.ID,
				ChannelID:             ch.ID,
				ChannelName:           channelName,
				ModelKey:              m.ModelKey,
				DisplayName:           displayName,
				Capability:            capName,
				Description:           m.Description,
				PriceLabel:            priceLabel,
				PricingMode:           m.PricingMode,
				DisplayPrice:          displayPrice,
				DisplayPriceCredits:   displayPriceCredits,
				ReferenceVideoBilling: m.ReferenceVideoBilling,
				PriceTiers:            priceTiers,
				Available:             m.Available,
				DefaultOptions:        m.DefaultOptions,
				CapabilityConfig:      m.CapabilityConfig,
				Tags:                  m.Tags,
			})
		}
	}
	return &ExternalCLIModelsResponse{
		Total:           len(items),
		Counts:          counts,
		PricingUnit:     "credits",
		PricingScale:    CreditScale,
		PricingGuidance: "所有 *Microcredits 字段单位为微积分，1 积分 = 1,000,000 微积分；价格已按当前账号所属用户组换算为实扣积分。请优先使用 priceLabel 与 priceTiers 中已换算好的 *Credits 字段（priceCredits / inputPriceCredits / outputPriceCredits 等）。",
		Models:          items,
	}, nil
}

func (s *Service) ExternalCLIModel(user *model.User, id, channelID string) (*ExternalCLIModelItem, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, BadAuthRequest("缺少模型 ID")
	}
	result, err := s.ExternalCLISearchModels(user, "", id, channelID)
	if err != nil {
		return nil, err
	}
	for i := range result.Models {
		if result.Models[i].ID == id {
			return &result.Models[i], nil
		}
	}
	return nil, NotFound("未找到该模型，请从当前账号的模型列表中选择 ID")
}

func (s *Service) ExternalCLIGenerate(user *model.User, req ExternalCLIGenerateRequest) (*ExternalCLITaskView, error) {
	if user == nil {
		return nil, Unauthorized("请先登录")
	}
	capability := normalizeExternalCapability(req.Type)
	if capability == "" {
		return nil, BadAuthRequest("type 必须是 image、video、text 或 audio")
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return nil, BadAuthRequest("prompt 不能为空")
	}
	taskType := "canvas_" + capability
	input := map[string]any{}
	for k, v := range req.Input {
		if isDisallowedExternalCLIInputKey(k) {
			return nil, BadAuthRequest("input 不允许传入内部或媒体字段：" + k)
		}
		input[k] = v
	}
	if len(req.ImageResourceIDs) > 32 || len(req.VideoResourceIDs) > 32 || len(req.AudioResourceIDs) > 32 {
		return nil, BadAuthRequest("单类参考资源数量不能超过 32 个")
	}
	var imageCount, videoCount, audioCount int
	if len(req.ImageResourceIDs) > 0 {
		mediaList, mediaErr := s.hydrateExternalCLIMedia(user.ID, req.ImageResourceIDs, "image")
		if mediaErr != nil {
			return nil, mediaErr
		}
		imageCount = len(mediaList)
		input["referenceImages"] = mediaList
	}
	if len(req.VideoResourceIDs) > 0 {
		mediaList, mediaErr := s.hydrateExternalCLIMedia(user.ID, req.VideoResourceIDs, "video")
		if mediaErr != nil {
			return nil, mediaErr
		}
		videoCount = len(mediaList)
		input["referenceVideos"] = mediaList
	}
	if len(req.AudioResourceIDs) > 0 {
		mediaList, mediaErr := s.hydrateExternalCLIMedia(user.ID, req.AudioResourceIDs, "audio")
		if mediaErr != nil {
			return nil, mediaErr
		}
		audioCount = len(mediaList)
		input["referenceAudios"] = mediaList
	}
	selected, err := s.resolveExternalCLIModel(user, capability, req.ChannelID, req.Model, imageCount, videoCount, audioCount)
	if err != nil {
		return nil, err
	}
	operation, err := s.resolveExternalCLIGenerateOperation(capability, selected, imageCount, videoCount, audioCount)
	if err != nil {
		return nil, err
	}
	config, _ := input["config"].(map[string]any)
	if config == nil {
		config = map[string]any{}
	}
	config["channelId"] = selected.ChannelID
	config["model"] = selected.ModelKey
	size := strings.TrimSpace(req.Size)
	if size == "" {
		size = strings.TrimSpace(req.AspectRatio)
	}
	if size != "" {
		config["size"] = size
	}
	if res := strings.TrimSpace(req.Resolution); res != "" {
		if capability == "video" {
			config["vquality"] = res
		} else {
			config["imageResolution"] = res
		}
	}
	if quality := strings.TrimSpace(req.Quality); quality != "" {
		if capability == "video" {
			config["vquality"] = quality
		} else {
			config["quality"] = quality
		}
	}
	if req.Count > 0 {
		config["count"] = strconv.Itoa(req.Count)
	}
	if req.Duration > 0 {
		config["videoSeconds"] = strconv.Itoa(req.Duration)
	}
	if req.GenerateAudio != nil {
		config["videoGenerateAudio"] = strconv.FormatBool(*req.GenerateAudio)
	}
	if voice := strings.TrimSpace(req.Voice); voice != "" {
		config["audioVoice"] = voice
	}
	if format := strings.TrimSpace(req.AudioFormat); format != "" {
		config["audioFormat"] = format
	}
	if speed := strings.TrimSpace(req.AudioSpeed); speed != "" {
		config["audioSpeed"] = speed
	}
	if systemPrompt := strings.TrimSpace(req.SystemPrompt); systemPrompt != "" {
		config["systemPrompt"] = systemPrompt
	}
	metadata := map[string]any{
		"source": "external_cli",
	}
	if capability == "video" {
		metadata["videoEditOperation"] = operation
	}
	input["mode"] = capability
	input["prompt"] = prompt
	input["config"] = config
	input["metadata"] = metadata

	task, err := s.CreateTask(user.ID, CreateTaskRequest{
		ProjectID:      strings.TrimSpace(req.ProjectID),
		Type:           taskType,
		Operation:      operation,
		Prompt:         prompt,
		Provider:       "system",
		Model:          selected.ModelKey,
		IdempotencyKey: strings.TrimSpace(req.IdempotencyKey),
		Input:          input,
		TraceID:        req.TraceID,
		RequestID:      req.RequestID,
	})
	if err != nil {
		return nil, err
	}
	view := buildExternalCLITaskView(*task)
	return &view, nil
}

func (s *Service) ExternalCLITasks(user *model.User, limit int, activeOnly bool, projectID string) ([]ExternalCLITaskView, error) {
	if user == nil {
		return nil, Unauthorized("请先登录")
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	summaries, err := s.TasksWithOptions(user.ID, TaskListOptions{
		Limit:      limit,
		ProjectID:  strings.TrimSpace(projectID),
		ActiveOnly: activeOnly,
	})
	if err != nil {
		return nil, err
	}
	items := make([]ExternalCLITaskView, 0, len(summaries))
	for _, summary := range summaries {
		items = append(items, ExternalCLITaskView{
			ID:          summary.ID,
			Type:        summary.Type,
			Status:      summary.Status,
			Stage:       summary.Stage,
			Progress:    summary.Progress,
			Prompt:      summary.Prompt,
			Model:       summary.Model,
			ProjectID:   summary.ProjectID,
			Error:       summary.Error,
			Outputs:     []ExternalCLITaskOutput{},
			CreatedAt:   summary.CreatedAt,
			StartedAt:   summary.StartedAt,
			CompletedAt: summary.CompletedAt,
			UpdatedAt:   summary.UpdatedAt,
		})
	}
	return items, nil
}

func (s *Service) ExternalCLITask(user *model.User, id string) (*ExternalCLITaskView, error) {
	if user == nil {
		return nil, Unauthorized("请先登录")
	}
	task, err := s.Task(user.ID, strings.TrimSpace(id))
	if err != nil {
		return nil, NotFound("任务不存在")
	}
	view := buildExternalCLITaskView(*task.Task)
	return &view, nil
}

type ExternalCLIResourceQuery struct {
	Kind     string `form:"kind" json:"kind"`
	Page     *int   `form:"page" json:"page"`
	PageSize *int   `form:"pageSize" json:"pageSize"`
}

type externalCLIResourceView struct {
	ID         string               `json:"id"`
	Kind       string               `json:"kind"`
	Status     model.ResourceStatus `json:"status"`
	MimeType   string               `json:"mimeType"`
	Size       int64                `json:"size"`
	Width      int                  `json:"width"`
	Height     int                  `json:"height"`
	DurationMs int64                `json:"durationMs"`
	CreatedAt  time.Time            `json:"createdAt"`
}

func externalCLIResource(r *model.Resource) externalCLIResourceView {
	return externalCLIResourceView{
		ID: r.ID, Kind: r.Kind, Status: r.Status, MimeType: r.MimeType, Size: r.Size,
		Width: r.Width, Height: r.Height, DurationMs: r.DurationMs, CreatedAt: r.CreatedAt,
	}
}

var externalResourceKinds = []string{"image", "video", "audio", "file"}

func (s *Service) ExternalCLIListResources(user *model.User, req ExternalCLIResourceQuery) (map[string]any, error) {
	if user == nil {
		return nil, Unauthorized("请先登录")
	}
	kinds := externalResourceKinds
	if kind := strings.TrimSpace(req.Kind); kind != "" {
		if !slices.Contains(kinds, kind) {
			return nil, BadAuthRequest("kind 必须是 image、video、audio 或 file")
		}
		kinds = []string{kind}
	}
	page, pageSize := 1, 20
	if req.Page != nil {
		page = *req.Page
	}
	if req.PageSize != nil {
		pageSize = *req.PageSize
	}
	if page < 1 || page > 100000 || pageSize < 1 || pageSize > 50 {
		return nil, BadAuthRequest("page 必须为 1–100000，pageSize 必须为 1–50")
	}
	rows, total, err := s.repo.UserResourcesPage(user.ID, kinds, page, pageSize)
	if err != nil {
		return nil, err
	}
	items := make([]externalCLIResourceView, len(rows))
	for i := range rows {
		items[i] = externalCLIResource(&rows[i])
	}
	return map[string]any{
		"items": items, "page": page, "pageSize": pageSize,
		"total": total, "hasMore": int64(page*pageSize) < total,
	}, nil
}

func (s *Service) ExternalCLIGetResource(user *model.User, id string) (map[string]any, error) {
	if user == nil {
		return nil, Unauthorized("请先登录")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, BadAuthRequest("缺少 resourceId")
	}
	resource, err := s.Resource(user.ID, id)
	if err != nil {
		return nil, err
	}
	if resource.Status == model.ResourceStatusDeleted || !slices.Contains(externalResourceKinds, resource.Kind) {
		return nil, NotFound("资源不存在")
	}
	return map[string]any{"resource": externalCLIResource(resource)}, nil
}

type ExternalCLICanvasQuery struct {
	Query    string `form:"q" json:"q"`
	Page     *int   `form:"page" json:"page"`
	PageSize *int   `form:"pageSize" json:"pageSize"`
}

func (s *Service) ExternalCLIListCanvases(user *model.User, req ExternalCLICanvasQuery) (map[string]any, error) {
	query := strings.TrimSpace(req.Query)
	if query == "" && req.Page == nil && req.PageSize == nil {
		items, err := s.ExternalCLICanvases(user)
		return map[string]any{"items": items}, err
	}
	if user == nil {
		return nil, Unauthorized("请先登录")
	}
	page, pageSize := 1, 20
	if req.Page != nil {
		page = *req.Page
	}
	if req.PageSize != nil {
		pageSize = *req.PageSize
	}
	if page < 1 || page > 100000 || pageSize < 1 {
		return nil, BadAuthRequest("分页参数无效")
	}
	result, err := s.UserCanvasProjectsPage(user.ID, page, pageSize, "", query, "updated")
	if err != nil {
		return nil, err
	}
	items := make([]ExternalCLICanvasSummary, 0, len(result.Projects))
	for _, project := range result.Projects {
		name := strings.TrimSpace(project.Title)
		if name == "" {
			name = "未命名画布"
		}
		items = append(items, ExternalCLICanvasSummary{
			ID: project.ID, Name: name, NodeCount: project.NodeCount, EdgeCount: project.EdgeCount,
			Revision: project.Revision, UpdatedAt: project.UpdatedAt,
		})
	}
	return map[string]any{
		"items": items, "page": result.Page, "pageSize": result.PageSize,
		"total": result.Total, "hasMore": result.HasMore,
	}, nil
}

func (s *Service) ExternalCLICanvases(user *model.User) ([]ExternalCLICanvasSummary, error) {
	if user == nil {
		return nil, Unauthorized("请先登录")
	}
	metas, err := s.repo.CanvasSummaryMetaList(user.ID)
	if err == nil {
		result := make([]ExternalCLICanvasSummary, 0, len(metas))
		for _, meta := range metas {
			id := strings.TrimSpace(meta.ID)
			if id == "" {
				continue
			}
			name := strings.TrimSpace(meta.Title)
			if name == "" {
				name = "未命名画布"
			}
			result = append(result, ExternalCLICanvasSummary{
				ID:        id,
				Name:      name,
				NodeCount: meta.NodeCount,
				EdgeCount: meta.EdgeCount,
				Revision:  meta.Revision,
				UpdatedAt: meta.UpdatedAt,
			})
		}
		return result, nil
	}
	result := make([]ExternalCLICanvasSummary, 0)
	err = s.repo.ForEachCanvasProject(user.ID, 16, func(project model.CanvasProject) error {
		var doc struct {
			ID          string     `json:"id"`
			Name        string     `json:"name"`
			Title       string     `json:"title"`
			Nodes       []struct{} `json:"nodes"`
			Connections []struct{} `json:"connections"`
			Edges       []struct{} `json:"edges"`
		}
		if err := json.Unmarshal([]byte(project.PayloadJSON), &doc); err != nil {
			return nil
		}
		id := strings.TrimSpace(doc.ID)
		if id == "" {
			id = strings.TrimSpace(project.ID)
		}
		if id == "" {
			return nil
		}
		name := strings.TrimSpace(doc.Title)
		if name == "" {
			name = strings.TrimSpace(doc.Name)
		}
		if name == "" {
			name = "未命名画布"
		}
		edgeCount := len(doc.Connections)
		if edgeCount == 0 {
			edgeCount = len(doc.Edges)
		}
		result = append(result, ExternalCLICanvasSummary{
			ID:        id,
			Name:      name,
			NodeCount: len(doc.Nodes),
			EdgeCount: edgeCount,
			Revision:  project.Revision,
			UpdatedAt: project.UpdatedAt,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Service) ExternalCLICanvasDetail(user *model.User, id string) (*ExternalCLICanvasDetail, error) {
	return s.ExternalCLIReadCanvas(user, id, "", "")
}

func (s *Service) externalCanvasSnapshot(user *model.User, id string, target any) (json.RawMessage, *model.CanvasProject, error) {
	if user == nil {
		return nil, nil, Unauthorized("请先登录")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, nil, BadAuthRequest("缺少画布 ID")
	}
	raw, meta, err := s.UserCanvasProjectWithMetadata(user.ID, id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, NotFound("画布不存在或已删除")
	}
	if err != nil {
		return nil, nil, err
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return nil, nil, fmt.Errorf("解析画布数据失败：%w", err)
	}
	return raw, meta, nil
}

func (s *Service) ExternalCLIReadCanvas(user *model.User, id, mode, nodeID string) (*ExternalCLICanvasDetail, error) {
	mode, nodeID = strings.TrimSpace(mode), strings.TrimSpace(nodeID)
	if mode != "" && nodeID != "" {
		return nil, BadAuthRequest("mode 与 nodeId 不能同时指定")
	}
	if mode != "" && mode != "full" && mode != "summary" {
		return nil, BadAuthRequest("mode 仅支持 summary 或 full")
	}
	var doc struct {
		Name        string            `json:"name"`
		Nodes       []json.RawMessage `json:"nodes"`
		Connections []json.RawMessage `json:"connections"`
		Edges       []json.RawMessage `json:"edges"`
	}
	raw, meta, err := s.externalCanvasSnapshot(user, id, &doc)
	if err != nil {
		return nil, err
	}
	if len(doc.Connections) == 0 && len(doc.Edges) > 0 {
		doc.Connections = doc.Edges
	}
	detail := &ExternalCLICanvasDetail{
		ID:        meta.ID,
		Name:      firstNonEmpty(meta.Title, doc.Name),
		Revision:  meta.Revision,
		NodeCount: len(doc.Nodes),
		EdgeCount: len(doc.Connections),
		Mode:      mode,
	}
	if nodeID != "" {
		for _, item := range doc.Nodes {
			var node struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(item, &node); err != nil {
				return nil, err
			}
			if node.ID == nodeID {
				detail.Mode, detail.Node = "node", item
				return detail, nil
			}
		}
		return nil, NotFound("画布节点不存在：" + nodeID)
	}
	if mode != "summary" {
		detail.Payload = raw
		return detail, nil
	}
	const maxNodes, maxConnections = 120, 200
	detail.ExternalCLICanvasOverview = &ExternalCLICanvasOverview{
		Nodes:                make([]map[string]any, 0, min(detail.NodeCount, maxNodes)),
		Connections:          append([]json.RawMessage{}, doc.Connections[:min(detail.EdgeCount, maxConnections)]...),
		TruncatedNodes:       detail.NodeCount > maxNodes,
		TruncatedConnections: detail.EdgeCount > maxConnections,
	}
	for _, item := range doc.Nodes[:min(detail.NodeCount, maxNodes)] {
		var node map[string]any
		if err := json.Unmarshal(item, &node); err != nil {
			return nil, err
		}
		metadata, _ := node["metadata"].(map[string]any)
		content, _ := metadata["content"].(string)
		if canvasCapabilityRegistry.SupportsGenerationMode(stringValue(node["type"])) {
			// 媒体的 content 是输出地址。摘要应显示用户的输入，完整节点保留原始字段。
			content, _ = cloudAgentMediaPrompt(metadata)
		}
		brief := map[string]any{
			"id": node["id"], "type": node["type"], "title": node["title"],
			"position": node["position"], "content": truncateRunes(content, 240),
		}
		if resourceID := firstNonEmpty(canvasResourceID(stringValue(metadata["storageKey"])), validCanvasResourceID(stringValue(metadata["resourceId"]))); resourceID != "" {
			brief["resourceId"] = resourceID
		}
		detail.Nodes = append(detail.Nodes, brief)
	}
	return detail, nil
}

func (s *Service) ExternalCLISkillDetail(user *model.User, id string) (*ExternalCLISkillDetail, error) {
	if user == nil {
		return nil, Unauthorized("请先登录")
	}
	id = strings.TrimSpace(id)
	skill, err := s.SkillDetail(user.ID, id)
	if err != nil {
		return nil, err
	}
	files, _ := s.SkillPackageFiles(user.ID, id)
	detail := &ExternalCLISkillDetail{
		Skill: skill,
		Files: files,
	}
	for _, f := range files {
		lower := strings.ToLower(strings.TrimSpace(f.Path))
		if lower == "skill.md" || strings.HasSuffix(lower, "/skill.md") {
			if content, readErr := s.SkillPackageFile(user.ID, id, f.Path); readErr == nil && content != nil {
				detail.SkillMD = content.Content
				detail.FilePath = f.Path
			}
			break
		}
	}
	if detail.SkillMD == "" && strings.TrimSpace(skill.Instruction) != "" {
		detail.SkillMD = skill.Instruction
	}
	return detail, nil
}

func externalCLIVideoOperations(item ExternalCLIModelItem) ([]string, string) {
	videoMap, ok := item.CapabilityConfig["video"].(map[string]any)
	if !ok {
		return nil, ""
	}
	var ops []string
	switch raw := videoMap["operations"].(type) {
	case []string:
		ops = raw
	case []any:
		ops = make([]string, 0, len(raw))
		for _, v := range raw {
			if s, ok := v.(string); ok {
				ops = append(ops, s)
			}
		}
	}
	defaultOp, _ := videoMap["defaultOperation"].(string)
	return ops, defaultOp
}

func (s *Service) resolveExternalCLIGenerateOperation(capability string, selected *ExternalCLIModelItem, images, videos, audios int) (string, error) {
	switch capability {
	case "video":
		item, err := s.repo.ChannelModelByKey(selected.ChannelID, selected.ModelKey)
		if err != nil {
			return "", InvalidModelSelection("指定的模型不存在")
		}
		profile, err := normalizedChannelModelCapability(item, s.protocolRegistry())
		if err != nil {
			return "", err
		}
		if profile == nil || profile.Video == nil {
			return "", ModelCapabilityNotSupported("所选模型与视频生成能力不匹配")
		}
		op := cloudAgentVideoOperation(profile.Video.Operations, profile.Video.DefaultOperation, images, videos, audios)
		if op == "" {
			return "", ModelCapabilityNotSupported("所选视频模型不支持当前输入方式")
		}
		return op, nil
	case "image":
		return "image", nil
	case "text":
		return "text", nil
	case "audio":
		return "audio", nil
	default:
		return "", BadAuthRequest("type 必须是 image、video、text 或 audio")
	}
}

func (s *Service) resolveExternalCLIModel(user *model.User, capability string, channelID string, modelHint string, imageCount, videoCount, audioCount int) (*ExternalCLIModelItem, error) {
	catalog, err := s.ExternalCLIModels(user, capability)
	if err != nil {
		return nil, err
	}
	if len(catalog.Models) == 0 {
		return nil, BadAuthRequest(fmt.Sprintf("当前账号没有可用的 %s 模型，请先在平台配置或联系管理员", capability))
	}
	channelID = strings.TrimSpace(channelID)
	modelHint = strings.TrimSpace(modelHint)
	if channelID == "" && modelHint == "" {
		if capability == "video" {
			for index := range catalog.Models {
				item := catalog.Models[index]
				if !item.Available {
					continue
				}
				ops, defaultOp := externalCLIVideoOperations(item)
				if cloudAgentVideoOperation(ops, defaultOp, imageCount, videoCount, audioCount) != "" {
					return &catalog.Models[index], nil
				}
			}
		}
		for index := range catalog.Models {
			if catalog.Models[index].Available {
				return &catalog.Models[index], nil
			}
		}
		return &catalog.Models[0], nil
	}
	for index := range catalog.Models {
		item := catalog.Models[index]
		if channelID != "" && item.ChannelID != channelID {
			continue
		}
		if modelHint == "" ||
			strings.EqualFold(item.ModelKey, modelHint) ||
			strings.EqualFold(item.ID, modelHint) ||
			strings.EqualFold(item.DisplayName, modelHint) {
			return &catalog.Models[index], nil
		}
	}
	return nil, BadAuthRequest(fmt.Sprintf("未找到匹配的 %s 模型（model=%q, channelId=%q），请先执行 linghua models --type %s 查看可用列表", capability, modelHint, channelID, capability))
}

var disallowedExternalCLIInputKeys = map[string]struct{}{
	"metadata":        {},
	"agentrequests":   {},
	"referenceimages": {},
	"referencevideos": {},
	"referenceaudios": {},
	"mask":            {},
	"referenceaudio":  {},
	"referencevideo":  {},
	"firstframe":      {},
	"lastframe":       {},
	"startframe":      {},
	"endframe":        {},
	"sourceimage":     {},
	"sourcevideo":     {},
	"sourceaudio":     {},
	"inputimage":      {},
	"inputvideo":      {},
	"inputaudio":      {},
}

func isDisallowedExternalCLIInputKey(key string) bool {
	_, blocked := disallowedExternalCLIInputKeys[strings.ToLower(strings.TrimSpace(key))]
	return blocked
}

func (s *Service) hydrateExternalCLIMedia(userID string, resourceIDs []string, kind string) ([]providerMedia, error) {
	cleaned := make([]string, 0, len(resourceIDs))
	for _, rawID := range resourceIDs {
		if id := strings.TrimSpace(rawID); id != "" {
			cleaned = append(cleaned, id)
		}
	}
	if len(cleaned) == 0 {
		return []providerMedia{}, nil
	}
	rows, err := s.repo.ResourcesForUserIDs(userID, cleaned)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]model.Resource, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
	}
	media := make([]providerMedia, 0, len(cleaned))
	for _, id := range cleaned {
		res, ok := byID[id]
		if !ok {
			return nil, NotFound(fmt.Sprintf("参考资源不存在或无权访问：%s", id))
		}
		if res.Status != model.ResourceStatusReady {
			return nil, BadAuthRequest(fmt.Sprintf("参考资源尚未就绪：%s", id))
		}
		if kind != "" && !strings.EqualFold(strings.TrimSpace(res.Kind), kind) {
			return nil, BadAuthRequest(fmt.Sprintf("参考资源类型不匹配：%s（期望 %s，实际 %s）", id, kind, res.Kind))
		}
		media = append(media, providerMedia{
			ID:               res.ID,
			Name:             res.ObjectKey,
			Type:             kind,
			URL:              res.PublicURL,
			StorageKey:       "resource:" + res.ID,
			SourceResourceID: res.ID,
			MimeType:         res.MimeType,
			Bytes:            res.Size,
			Width:            res.Width,
			Height:           res.Height,
			DurationMs:       res.DurationMs,
		})
	}
	return media, nil
}

func buildExternalCLITaskView(task model.Task) ExternalCLITaskView {
	view := ExternalCLITaskView{
		ID:          task.ID,
		Type:        task.Type,
		Status:      task.Status,
		Stage:       task.Stage,
		Progress:    task.Progress,
		Prompt:      task.Prompt,
		Model:       task.Model,
		ProjectID:   task.ProjectID,
		Error:       task.Error,
		Outputs:     []ExternalCLITaskOutput{},
		CreatedAt:   task.CreatedAt,
		StartedAt:   task.StartedAt,
		CompletedAt: task.CompletedAt,
		UpdatedAt:   task.UpdatedAt,
	}
	if strings.TrimSpace(task.ResultJSON) == "" {
		if strings.TrimSpace(task.TextDraft) != "" {
			view.TextOutput = task.TextDraft
		}
		return view
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(task.ResultJSON), &payload); err != nil {
		return view
	}
	if text, ok := payload["text"].(string); ok && text != "" {
		view.TextOutput = text
		view.Outputs = append(view.Outputs, ExternalCLITaskOutput{Kind: "text", Text: text})
	} else if content, ok := payload["content"].(string); ok && content != "" {
		view.TextOutput = content
		view.Outputs = append(view.Outputs, ExternalCLITaskOutput{Kind: "text", Text: content})
	}
	appendResourceOutput := func(kind string, raw map[string]any) {
		resID := strings.TrimSpace(stringValue(raw["resourceId"]))
		if resID == "" {
			resID = strings.TrimSpace(stringValue(raw["id"]))
		}
		urlVal := strings.TrimSpace(stringValue(raw["url"]))
		if resID == "" && urlVal == "" {
			return
		}
		out := ExternalCLITaskOutput{
			Kind:     kind,
			URL:      urlVal,
			MimeType: strings.TrimSpace(stringValue(raw["mimeType"])),
		}
		if resID != "" {
			out.ResourceID = resID
			out.DownloadPath = "/api/linghua/cli/resources/" + resID + "/file"
		}
		if w, ok := raw["width"].(float64); ok {
			out.Width = int(w)
		}
		if h, ok := raw["height"].(float64); ok {
			out.Height = int(h)
		}
		if d, ok := raw["durationMs"].(float64); ok {
			out.DurationMs = int64(d)
		}
		view.Outputs = append(view.Outputs, out)
	}
	for _, kind := range []string{"image", "video", "audio"} {
		items, _ := payload[kind+"s"].([]any)
		if len(items) == 0 {
			if primary, ok := payload[kind].(map[string]any); ok {
				appendResourceOutput(kind, primary)
			}
			continue
		}
		for _, item := range items {
			if media, ok := item.(map[string]any); ok {
				appendResourceOutput(kind, media)
			}
		}
	}
	if len(view.Outputs) == 0 {
		if resID := strings.TrimSpace(stringValue(payload["resourceId"])); resID != "" {
			kind := strings.TrimPrefix(task.Type, "canvas_")
			if kind == "" {
				kind = "file"
			}
			appendResourceOutput(kind, payload)
		}
	}
	return view
}

func normalizeExternalCapability(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "image", "canvas_image", "img":
		return "image"
	case "video", "canvas_video", "vid":
		return "video"
	case "text", "canvas_text", "chat":
		return "text"
	case "audio", "canvas_audio", "tts", "music":
		return "audio"
	default:
		return ""
	}
}

func normalizeExternalScopes(input []string) ([]string, error) {
	if len(input) == 0 {
		return slices.Clone(validExternalScopes), nil
	}
	seen := make(map[string]bool, len(input))
	out := make([]string, 0, len(input))
	for _, raw := range input {
		scope := strings.ToLower(strings.TrimSpace(raw))
		if scope == "" {
			continue
		}
		if !slices.Contains(validExternalScopes, scope) {
			return nil, BadAuthRequest("不支持的权限范围：" + scope)
		}
		if !seen[scope] {
			seen[scope] = true
			out = append(out, scope)
		}
	}
	if len(out) == 0 {
		return nil, BadAuthRequest("请至少选择一个权限范围")
	}
	return out, nil
}

func externalTokenView(record model.ExternalAccessToken, now time.Time) ExternalAccessTokenView {
	var scopes []string
	if err := json.Unmarshal([]byte(record.ScopesJSON), &scopes); err != nil || len(scopes) == 0 {
		scopes = []string{}
	}
	status := "active"
	if record.RevokedAt != nil {
		status = "revoked"
	} else if record.ExpiresAt != nil && !record.ExpiresAt.After(now) {
		status = "expired"
	}
	return ExternalAccessTokenView{
		ID:          record.ID,
		Name:        record.Name,
		TokenPrefix: record.TokenPrefix,
		Scopes:      scopes,
		Status:      status,
		ExpiresAt:   record.ExpiresAt,
		LastUsedAt:  record.LastUsedAt,
		LastUsedIP:  record.LastUsedIP,
		RevokedAt:   record.RevokedAt,
		CreatedAt:   record.CreatedAt,
	}
}

func generateExternalPlainToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return ExternalTokenPrefix + base64.RawURLEncoding.EncodeToString(buf), nil
}

func hashExternalToken(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

func maskExternalToken(plain string) string {
	if len(plain) <= 14 {
		return plain
	}
	return plain[:10] + "..." + plain[len(plain)-4:]
}

func formatExternalCredits(microcredits int64) string {
	sign := ""
	if microcredits < 0 {
		sign = "-"
		microcredits = -microcredits
	}
	whole := microcredits / 1_000_000
	frac := microcredits % 1_000_000
	if frac == 0 {
		return fmt.Sprintf("%s%d", sign, whole)
	}
	trimmed := strings.TrimRight(fmt.Sprintf("%06d", frac), "0")
	return fmt.Sprintf("%s%d.%s", sign, whole, trimmed)
}

func externalCLIPriceTiersWithCredits(tiers []PublicChannelModelPriceTier) []PublicChannelModelPriceTier {
	if len(tiers) == 0 {
		return []PublicChannelModelPriceTier{}
	}
	result := make([]PublicChannelModelPriceTier, len(tiers))
	copy(result, tiers)
	for i := range result {
		t := &result[i]
		switch t.BillingMode {
		case "fixed_request", "per_second":
			t.UnitPriceCredits = formatCreditAmount(t.UnitPriceMicrocredits)
			if t.ReferenceVideoUnitPriceMicrocredits > 0 {
				t.ReferenceVideoUnitPriceCredits = formatCreditAmount(t.ReferenceVideoUnitPriceMicrocredits)
			}
		case "token":
			t.InputTokenPriceCredits = formatCreditAmount(t.InputTokenPriceMicrocredits)
			t.OutputTokenPriceCredits = formatCreditAmount(t.OutputTokenPriceMicrocredits)
			if t.CachedTokenPriceMicrocredits > 0 {
				t.CachedTokenPriceCredits = formatCreditAmount(t.CachedTokenPriceMicrocredits)
			}
			if t.CacheWriteTokenPriceMicrocredits > 0 {
				t.CacheWriteTokenPriceCredits = formatCreditAmount(t.CacheWriteTokenPriceMicrocredits)
			}
			if t.ReferenceVideoOutputTokenPriceMicrocredits > 0 {
				t.ReferenceVideoOutputTokenPriceCredits = formatCreditAmount(t.ReferenceVideoOutputTokenPriceMicrocredits)
			}
		default:
			if t.UnitPriceMicrocredits > 0 {
				t.UnitPriceCredits = formatCreditAmount(t.UnitPriceMicrocredits)
			}
		}
	}
	return result
}

func formatExternalCreditRange(values []int64) string {
	if len(values) == 0 {
		return ""
	}
	minVal, maxVal := values[0], values[0]
	for _, v := range values[1:] {
		if v < minVal {
			minVal = v
		}
		if v > maxVal {
			maxVal = v
		}
	}
	if minVal == maxVal {
		return formatCreditAmount(minVal)
	}
	return fmt.Sprintf("%s-%s", formatCreditAmount(minVal), formatCreditAmount(maxVal))
}

func formatExternalCLIModelPriceLabel(capability string, tiers []PublicChannelModelPriceTier, referenceVideoBilling bool, fallback string) string {
	if len(tiers) == 0 {
		return firstNonEmpty(strings.TrimSpace(fallback), "未配置")
	}
	var (
		fixedPrices        []int64
		perSecondPrices    []int64
		refPerSecondPrices []int64
		tokenInputPrices   []int64
		tokenOutputPrices  []int64
		refTokenPrices     []int64
		hasTokenTiers      bool
		hasTokenRules      bool
		hasImageUsage      bool
		imageOutputPrices  []int64
		imageInputPrices   []int64
		imageUsageTiers    int
		imageFreeInputs    int64
	)
	for _, tier := range tiers {
		switch tier.BillingMode {
		case "fixed_request":
			fixedPrices = append(fixedPrices, tier.UnitPriceMicrocredits)
		case "per_second":
			perSecondPrices = append(perSecondPrices, tier.UnitPriceMicrocredits)
			if referenceVideoBilling && tier.ReferenceVideoUnitPriceMicrocredits > 0 {
				refPerSecondPrices = append(refPerSecondPrices, tier.ReferenceVideoUnitPriceMicrocredits)
			}
		case "token":
			hasTokenTiers = true
			tokenInputPrices = append(tokenInputPrices, tier.InputTokenPriceMicrocredits)
			tokenOutputPrices = append(tokenOutputPrices, tier.OutputTokenPriceMicrocredits)
			if len(tier.TokenPriceRules) > 0 {
				hasTokenRules = true
				for _, rule := range tier.TokenPriceRules {
					tokenInputPrices = append(tokenInputPrices, rule.InputTokenPriceMicrocredits)
					tokenOutputPrices = append(tokenOutputPrices, rule.OutputTokenPriceMicrocredits)
				}
			}
			if referenceVideoBilling && tier.ReferenceVideoOutputTokenPriceMicrocredits > 0 {
				refTokenPrices = append(refTokenPrices, tier.ReferenceVideoOutputTokenPriceMicrocredits)
			}
		case imagebilling.Mode:
			hasImageUsage = true
			imageUsageTiers++
			if tier.ImagePricing != nil {
				imageFreeInputs = tier.ImagePricing.FreeInputImages
				if tier.ImagePricing.InputPriceMicrocredits > 0 {
					imageInputPrices = append(imageInputPrices, tier.ImagePricing.InputPriceMicrocredits)
				}
				for _, outTier := range tier.ImagePricing.OutputTiers {
					imageOutputPrices = append(imageOutputPrices, outTier.UnitPriceMicrocredits)
				}
			}
		}
	}

	parts := make([]string, 0, 4)
	if len(fixedPrices) > 0 {
		parts = append(parts, formatExternalCreditRange(fixedPrices)+" 积分/次")
	}
	if len(perSecondPrices) > 0 {
		seg := formatExternalCreditRange(perSecondPrices) + " 积分/秒"
		if len(refPerSecondPrices) > 0 {
			seg += fmt.Sprintf("（带参考视频 %s 积分/秒）", formatExternalCreditRange(refPerSecondPrices))
		}
		parts = append(parts, seg)
	}
	if hasTokenTiers {
		var seg string
		if capability == "video" {
			seg = fmt.Sprintf("输出 %s 积分/百万视频 Token", formatExternalCreditRange(tokenOutputPrices))
			if len(refTokenPrices) > 0 {
				seg += fmt.Sprintf("（带参考视频 %s 积分/百万视频 Token）", formatExternalCreditRange(refTokenPrices))
			}
		} else {
			seg = fmt.Sprintf("输入 %s / 输出 %s 积分/百万 Token", formatExternalCreditRange(tokenInputPrices), formatExternalCreditRange(tokenOutputPrices))
			if hasTokenRules {
				seg += "（含分时/上下文规则）"
			}
		}
		parts = append(parts, seg)
	}
	if hasImageUsage {
		details := make([]string, 0, 2)
		if len(imageInputPrices) > 0 {
			inputSeg := fmt.Sprintf("输入 %s 积分/张", formatExternalCreditRange(imageInputPrices))
			if imageUsageTiers == 1 && imageFreeInputs > 0 {
				inputSeg += fmt.Sprintf("，前 %d 张免费", imageFreeInputs)
			}
			details = append(details, inputSeg)
		}
		if len(imageOutputPrices) > 0 {
			details = append(details, fmt.Sprintf("输出 %s 积分/张", formatExternalCreditRange(imageOutputPrices)))
		}
		if len(details) > 0 {
			parts = append(parts, fmt.Sprintf("按图片用量计费（%s）", strings.Join(details, "，")))
		} else {
			parts = append(parts, "按图片用量计费")
		}
	}
	if len(parts) == 0 {
		return firstNonEmpty(strings.TrimSpace(fallback), "未配置")
	}
	return strings.Join(parts, " · ")
}
