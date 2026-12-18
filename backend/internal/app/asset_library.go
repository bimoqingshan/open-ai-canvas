package app

import (
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"

	"gorm.io/gorm"
)

type UserAssetPage struct {
	Assets         []json.RawMessage `json:"assets"`
	KindCounts     map[string]int64  `json:"kindCounts"`
	CategoryCounts map[string]int64  `json:"categoryCounts"`
	FolderCounts   map[string]int64  `json:"folderCounts"`
	Page           int               `json:"page"`
	PageSize       int               `json:"pageSize"`
	Total          int64             `json:"total"`
	HasMore        bool              `json:"hasMore"`
}

type UserAssetPageFilter struct {
	Kind          string
	Category      string
	FolderID      *string
	Uncategorized bool
	Status        string
	Query         string
}

type CreateAssetFolderRequest struct {
	Name string `json:"name"`
}

type UpdateAssetFolderRequest struct {
	Name string `json:"name"`
}

type MoveUserAssetsRequest struct {
	AssetIDs []string `json:"assetIds"`
	FolderID string   `json:"folderId"`
}

func (s *Service) UserAssetsPage(userID string, page int, pageSize int, filter UserAssetPageFilter) (UserAssetPage, error) {
	page, pageSize = normalizeProjectPage(page, pageSize, 120)
	repoFilter := repository.UserAssetPageFilter{
		Kind: filter.Kind, Category: filter.Category, FolderID: filter.FolderID,
		Uncategorized: filter.Uncategorized, Status: filter.Status, Query: filter.Query,
	}
	assets, total, err := s.repo.UserAssetsPage(userID, page, pageSize, repoFilter)
	if err != nil {
		return UserAssetPage{}, err
	}
	charAssetIDs := make([]string, 0)
	charVersionIDs := make([]string, 0)
	for _, asset := range assets {
		if asset.Kind == "entity" && asset.Category == model.AssetCategoryCharacter && asset.PrimaryVersionID != "" {
			charAssetIDs = append(charAssetIDs, asset.ID)
			charVersionIDs = append(charVersionIDs, asset.PrimaryVersionID)
		}
	}
	var charCards map[string]CharacterCardSummary
	if len(charAssetIDs) > 0 {
		charCards = s.batchCharacterCards(userID, charAssetIDs, charVersionIDs)
	}
	rawAssets := make([]json.RawMessage, 0, len(assets))
	for _, asset := range assets {
		payload := clientAssetListPayload(asset)
		if len(payload) == 0 {
			continue
		}
		if asset.Kind == "entity" && asset.Category == model.AssetCategoryCharacter {
			if card, ok := charCards[asset.PrimaryVersionID]; ok {
				payload = marshalCharacterAssetListPayload(card, payload)
			} else {
				payload = s.characterAssetListPayload(userID, asset, payload)
			}
		}
		rawAssets = append(rawAssets, payload)
	}
	kindRows, categoryRows, folderRows, err := s.repo.UserAssetFacets(userID, filter.Status)
	if err != nil {
		return UserAssetPage{}, err
	}
	return UserAssetPage{
		Assets: rawAssets, KindCounts: assetFacetMap(kindRows), CategoryCounts: assetFacetMap(categoryRows), FolderCounts: assetFacetMap(folderRows),
		Page: page, PageSize: pageSize, Total: total, HasMore: int64(page)*int64(pageSize) < total,
	}, nil
}

func (s *Service) batchCharacterCards(userID string, assetIDs []string, versionIDs []string) map[string]CharacterCardSummary {
	versions, err := s.repo.AssetVersionsForAssets(assetIDs)
	if err != nil {
		return nil
	}
	versionByID := make(map[string]model.AssetVersion, len(versions))
	for _, version := range versions {
		versionByID[version.ID] = version
	}
	reps, err := s.repo.AssetRepresentationsByVersionIDs(versionIDs)
	if err != nil {
		return nil
	}
	repsByVersion := make(map[string][]model.AssetRepresentation, len(versionIDs))
	for _, rep := range reps {
		repsByVersion[rep.AssetVersionID] = append(repsByVersion[rep.AssetVersionID], rep)
	}
	bindingsByVersion, err := s.repo.CharacterVoiceBindingsByVersionIDs(versionIDs)
	if err != nil {
		return nil
	}
	profileIDs := make([]string, 0, len(bindingsByVersion))
	for _, binding := range bindingsByVersion {
		if binding.VoiceProfileID != "" {
			profileIDs = append(profileIDs, binding.VoiceProfileID)
		}
	}
	var profilesByID map[string]model.VoiceProfile
	if len(profileIDs) > 0 {
		profilesByID, err = s.repo.VoiceProfilesByIDs(userID, profileIDs)
		if err != nil {
			return nil
		}
	}
	cards := make(map[string]CharacterCardSummary, len(versionIDs))
	for _, versionID := range versionIDs {
		version, ok := versionByID[versionID]
		if !ok {
			continue
		}
		var bindingPtr *model.CharacterVoiceBinding
		if binding, hasBinding := bindingsByVersion[versionID]; hasBinding {
			bindingCopy := binding
			bindingPtr = &bindingCopy
		}
		var profilePtr *model.VoiceProfile
		if bindingPtr != nil && bindingPtr.VoiceProfileID != "" {
			if profile, hasProfile := profilesByID[bindingPtr.VoiceProfileID]; hasProfile {
				profileCopy := profile
				profilePtr = &profileCopy
			}
		}
		card, cardErr := buildCharacterCardSummary(&version, repsByVersion[versionID], bindingPtr, profilePtr)
		if cardErr == nil {
			cards[versionID] = card
		}
	}
	return cards
}

// characterAssetListPayload 给素材库里的角色卡补上当前版本的形象与声音。
// 角色资产的 payload 只存设定，形象/声音在版本表里；不补的话列表卡片和档案只能显示空图标。
// 只下发 resource: 存储键，展示时由前端换取授权地址，不经后端中转字节。
func (s *Service) characterAssetListPayload(userID string, asset model.Asset, raw json.RawMessage) json.RawMessage {
	card, err := s.characterCard(userID, &asset)
	if err != nil {
		return raw
	}
	return marshalCharacterAssetListPayload(card, raw)
}

func marshalCharacterAssetListPayload(card CharacterCardSummary, raw json.RawMessage) json.RawMessage {
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil || payload == nil {
		return raw
	}
	data, _ := payload["data"].(map[string]any)
	if data == nil {
		data = map[string]any{}
	}
	data["definition"] = card.Definition
	data["version"] = card.Version
	data["visualStatus"], data["voiceStatus"] = card.VisualStatus, card.VoiceStatus
	if cover := characterCoverResourceID(card); cover != "" {
		data["coverStorageKey"] = "resource:" + cover
	}
	if card.Voice != nil {
		data["voiceName"] = card.Voice.Profile.Name
		if card.Voice.Profile.SampleResourceID != "" {
			data["voiceSampleStorageKey"] = "resource:" + card.Voice.Profile.SampleResourceID
		}
	}
	payload["data"] = data
	encoded, err := json.Marshal(payload)
	if err != nil {
		return raw
	}
	return encoded
}

func characterCoverResourceID(card CharacterCardSummary) string {
	for _, role := range []string{"turnaround_sheet", "primary", "front"} {
		for _, representation := range card.Representations {
			if representation.Role == role && representation.ResourceID != "" {
				return representation.ResourceID
			}
		}
	}
	return ""
}

func assetFacetMap(rows []repository.UserAssetFacetRow) map[string]int64 {
	result := make(map[string]int64, len(rows))
	for _, row := range rows {
		result[row.Key] = row.Count
	}
	return result
}

func (s *Service) AssetFolders(userID string) ([]model.AssetFolder, error) {
	return s.repo.AssetFolders(userID)
}

func (s *Service) CreateAssetFolder(userID string, req CreateAssetFolderRequest) (model.AssetFolder, error) {
	name, nameKey, err := normalizeAssetFolderName(req.Name)
	if err != nil {
		return model.AssetFolder{}, err
	}
	exists, err := s.repo.AssetFolderNameExists(userID, nameKey, "")
	if err != nil {
		return model.AssetFolder{}, err
	}
	if exists {
		return model.AssetFolder{}, BadAuthRequest("已存在同名素材分类")
	}
	position, err := s.repo.NextAssetFolderPosition(userID)
	if err != nil {
		return model.AssetFolder{}, err
	}
	now := time.Now().UTC()
	folder := model.AssetFolder{ID: newID(), UserID: userID, Name: name, NameKey: nameKey, Position: position, CreatedAt: now, UpdatedAt: now}
	if err := s.repo.CreateAssetFolder(&folder); err != nil {
		return model.AssetFolder{}, err
	}
	return folder, nil
}

func (s *Service) UpdateAssetFolder(userID string, folderID string, req UpdateAssetFolderRequest) (model.AssetFolder, error) {
	folder, err := s.repo.AssetFolderForUser(userID, strings.TrimSpace(folderID))
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.AssetFolder{}, BadAuthRequest("素材分类不存在")
		}
		return model.AssetFolder{}, err
	}
	name, nameKey, err := normalizeAssetFolderName(req.Name)
	if err != nil {
		return model.AssetFolder{}, err
	}
	exists, err := s.repo.AssetFolderNameExists(userID, nameKey, folder.ID)
	if err != nil {
		return model.AssetFolder{}, err
	}
	if exists {
		return model.AssetFolder{}, BadAuthRequest("已存在同名素材分类")
	}
	folder.Name = name
	folder.NameKey = nameKey
	folder.UpdatedAt = time.Now().UTC()
	if err := s.repo.UpdateAssetFolder(folder); err != nil {
		return model.AssetFolder{}, err
	}
	return *folder, nil
}

func (s *Service) DeleteAssetFolder(userID string, folderID string) error {
	unlock := s.lockUserStorage(userID)
	defer unlock()
	err := s.repo.DeleteAssetFolder(userID, strings.TrimSpace(folderID))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return BadAuthRequest("素材分类不存在")
	}
	return err
}

func (s *Service) MoveUserAssetsToFolder(userID string, req MoveUserAssetsRequest) error {
	ids := uniqueNonemptyStrings(req.AssetIDs)
	if len(ids) == 0 {
		return BadAuthRequest("请选择要移动的素材")
	}
	if len(ids) > 200 {
		return BadAuthRequest("一次最多移动 200 个素材")
	}
	unlock := s.lockUserStorage(userID)
	defer unlock()
	folderID := strings.TrimSpace(req.FolderID)
	if folderID != "" {
		if _, err := s.repo.AssetFolderForUser(userID, folderID); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return BadAuthRequest("目标素材分类不存在")
			}
			return err
		}
	}
	if err := s.repo.MoveUserAssetsToFolder(userID, ids, folderID); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return BadAuthRequest("部分素材不存在或不属于当前用户")
		}
		return err
	}
	return nil
}

func normalizeAssetFolderName(value string) (string, string, error) {
	name := strings.TrimSpace(value)
	if name == "" {
		return "", "", BadAuthRequest("请输入素材分类名称")
	}
	if utf8.RuneCountInString(name) > 40 {
		return "", "", BadAuthRequest("素材分类名称不能超过 40 个字符")
	}
	return name, strings.ToLower(name), nil
}

func uniqueNonemptyStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}
