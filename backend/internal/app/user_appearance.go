package app

import (
	"encoding/json"
	"errors"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
)

type UserAppearancePatch struct {
	AssistantAvatar *PersonalAvatarPreference `json:"assistantAvatar,omitempty"`
}

type PersonalAvatarPreference struct {
	Choice       string               `json:"choice"`
	CustomAvatar *PersonalAvatarAsset `json:"customAvatar,omitempty"`
}

type PersonalAvatarAsset struct {
	Type       string            `json:"type"`
	ResourceID string            `json:"resourceId"`
	Entry      string            `json:"entry,omitempty"`
	ClipStates map[string]string `json:"clipStates,omitempty"`
}

func (s *Service) UserAppearance(actor *model.User) (*UserAppearancePatch, error) {
	if err := requirePersonalAppearanceActor(actor); err != nil {
		return nil, err
	}
	row, err := s.repo.UserAppearance(actor.ID)
	if err != nil {
		return nil, err
	}
	view := &UserAppearancePatch{}
	if row.UserID != "" {
		if err := json.Unmarshal([]byte(row.AssistantAvatarJSON), &view.AssistantAvatar); err != nil {
			return nil, err
		}
	}
	return view, nil
}

func (s *Service) PatchUserAppearance(actor *model.User, patch UserAppearancePatch) (*UserAppearancePatch, error) {
	if err := requirePersonalAppearanceActor(actor); err != nil {
		return nil, err
	}
	avatar := patch.AssistantAvatar
	if avatar == nil {
		return nil, BadAuthRequest("请选择助手形象")
	}
	if err := s.validatePersonalAvatarPreference(actor, avatar); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(avatar)
	if err != nil {
		return nil, err
	}
	row := model.UserAppearance{UserID: actor.ID, AssistantAvatarJSON: string(encoded)}
	if avatar.CustomAvatar != nil {
		row.AssistantResourceID = avatar.CustomAvatar.ResourceID
	}
	err = s.repo.SaveUserAppearance(&row)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, NotFound("账号或外观资源已变化，请刷新重试")
	}
	if err != nil {
		return nil, err
	}
	return &patch, nil
}

func (s *Service) personalAppearanceResource(userID, id string) (*model.Resource, error) {
	if id == "" || len(id) > 36 {
		return nil, BadAuthRequest("外观资源编号无效")
	}
	resource, err := s.repo.ResourceForUser(userID, id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, NotFound("外观资源不存在")
	}
	if err != nil {
		return nil, err
	}
	if resource.Status != model.ResourceStatusReady || resource.Size <= 0 {
		return nil, BadAuthRequest("外观资源尚未就绪")
	}
	return resource, nil
}

func (s *Service) validatePersonalAvatarPreference(actor *model.User, avatar *PersonalAvatarPreference) error {
	switch avatar.Choice {
	case "site", "classic", "orb", "preset:bluefox", "preset:orangecat", "preset:robot", "preset:whitefox":
	case "custom":
		if avatar.CustomAvatar == nil {
			return BadAuthRequest("请先上传助手形象")
		}
	default:
		return BadAuthRequest("未知助手形象")
	}
	custom := avatar.CustomAvatar
	if custom == nil {
		return nil
	}
	resource, err := s.personalAppearanceResource(actor.ID, custom.ResourceID)
	if err != nil {
		return err
	}
	switch custom.Type {
	case "image":
		if custom.Entry != "" || len(custom.ClipStates) != 0 || resource.Kind != "image" || resource.Size > 10<<20 || (resource.MimeType != "image/png" && resource.MimeType != "image/jpeg" && resource.MimeType != "image/webp") {
			return BadAuthRequest("助手图片须为 10 MiB 以内的 PNG、JPEG 或 WebP")
		}
	case "live2d":
		if len(custom.ClipStates) != 0 {
			return BadAuthRequest("Live2D 不支持动画片段映射")
		}
		entry, err := s.validateLive2DResource(actor, resource.ID, "")
		if err != nil {
			return err
		}
		if custom.Entry != entry {
			return BadAuthRequest("Live2D 入口与模型不符")
		}
	case "bundle":
		if custom.Entry != "" {
			return BadAuthRequest("动画包不支持 Live2D 入口")
		}
		manifest, err := s.validateAgentAvatarBundleResource(actor, resource.ID, "")
		if err != nil {
			return err
		}
		for state, clip := range custom.ClipStates {
			if (!validAvatarState(state) && state != "waiting_user") || manifest.Clips[clip] == "" {
				return BadAuthRequest("动画状态或片段无效")
			}
		}
	default:
		return BadAuthRequest("未知助手资源类型")
	}
	return nil
}
