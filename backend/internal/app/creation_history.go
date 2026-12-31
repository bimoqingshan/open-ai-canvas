package app

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

type CreationHistoryMessage struct {
	ID       string         `json:"id"`
	Revision int64          `json:"revision"`
	Data     map[string]any `json:"data"`
	Deleted  bool           `json:"deleted,omitempty"`
}
type CreationHistoryMetadata struct {
	Revision int64  `json:"revision"`
	Title    string `json:"title"`
	CanvasID string `json:"canvasId,omitempty"`
}
type CreationHistoryMutation struct {
	Metadata     *CreationHistoryMetadata `json:"metadata,omitempty"`
	Messages     []CreationHistoryMessage `json:"messages,omitempty"`
	Delete       bool                     `json:"delete,omitempty"`
	BaseRevision *int64                   `json:"baseRevision,omitempty"`
}
type CreationHistoryDetail struct {
	model.CreationConversation
	Messages  []CreationHistoryMessage `json:"messages"`
	Conflicts []string                 `json:"conflicts"`
	Partial   bool                     `json:"partial,omitempty"`
}

var historyID = regexp.MustCompile(`^[a-zA-Z0-9_:\-]{1,160}$`)

func (s *Service) ListCreationHistory(userID, after string) (map[string]any, error) {
	if userID == "" || (after != "" && !historyID.MatchString(after)) {
		return nil, BadAuthRequest("无效的创作历史查询")
	}
	rows, err := s.repo.CreationConversationPage(userID, after)
	next := ""
	if len(rows) == 100 {
		next = rows[len(rows)-1].ID
	}
	return map[string]any{"items": rows, "next": next}, err
}

func historyDetail(repo *repository.Repository, userID, id string) (*CreationHistoryDetail, error) {
	row, err := repo.CreationConversation(userID, id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, NotFound("创作对话不存在")
	}
	if err != nil {
		return nil, err
	}
	detail := &CreationHistoryDetail{CreationConversation: *row, Messages: []CreationHistoryMessage{}, Conflicts: []string{}}
	if row.Deleted {
		return detail, nil
	}
	messages, err := repo.CreationConversationMessages(userID, id)
	if err != nil {
		return nil, err
	}
	for _, message := range messages {
		data := map[string]any{}
		if !message.Deleted {
			if err := json.Unmarshal([]byte(message.PayloadJSON), &data); err != nil {
				return nil, err
			}
		}
		detail.Messages = append(detail.Messages, CreationHistoryMessage{ID: message.ID, Revision: message.Revision, Data: data, Deleted: message.Deleted})
	}
	return detail, nil
}

func (s *Service) GetCreationHistory(userID, id string) (*CreationHistoryDetail, error) {
	if userID == "" || !historyID.MatchString(id) {
		return nil, BadAuthRequest("无效的创作对话 ID")
	}
	var detail *CreationHistoryDetail
	err := s.repo.ReadCreationConversationSnapshot(func(repo *repository.Repository) error {
		var err error
		detail, err = historyDetail(repo, userID, id)
		return err
	})
	return detail, err
}

// 插件可定义图片参数名，历史仅保留扁平的参数值，不存渠道配置。
var historyImageParameterName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)

func validateHistoryImageParameters(raw string) error {
	var options map[string]any
	if err := json.Unmarshal([]byte(raw), &options); err != nil || len(options) == 0 {
		return BadAuthRequest("无效的创作图片参数")
	}
	for name, value := range options {
		if !historyImageParameterName.MatchString(name) {
			return BadAuthRequest("无效的创作图片参数名称")
		}
		switch strings.ToLower(strings.ReplaceAll(name, "_", "")) {
		case "config", "apikey", "secretkey", "authorization", "cookie", "headers", "baseurl", "token", "accesstoken", "refreshtoken":
			return BadAuthRequest("图片参数不能包含渠道配置")
		}
		switch value.(type) {
		case string, float64, bool:
		default:
			return BadAuthRequest("无效的创作图片参数值")
		}
	}
	return validateCreationContent(options)
}

func validateHistorySettings(value any) error {
	settings, ok := value.(map[string]any)
	if !ok {
		return BadAuthRequest("无效的创作参数")
	}
	for key, raw := range settings {
		v, ok := raw.(string)
		if !ok {
			return BadAuthRequest("无效的创作参数值")
		}
		switch key {
		case "ratio", "seconds", "quality", "videoQuality", "count", "imageResolution":
		case "videoReferenceMode":
			if v != "auto" && v != "all" && v != "frames" {
				return BadAuthRequest("无效的视频参考模式")
			}
		case "imageParameters":
			if err := validateHistoryImageParameters(v); err != nil {
				return err
			}
		default:
			return BadAuthRequest("不支持的创作参数")
		}
	}
	return nil
}

func validateHistorySkillReference(record map[string]any) error {
	id := historyString(record["id"])
	if !strings.HasPrefix(id, "skill:") || !historyID.MatchString(strings.TrimPrefix(id, "skill:")) {
		return BadAuthRequest("无效的技能引用")
	}
	for field, value := range record {
		switch field {
		case "id", "kind", "nodeId", "label", "title", "text":
			if _, ok := value.(string); !ok {
				return BadAuthRequest("无效的技能引用字段")
			}
		case "pinned", "active":
			if _, ok := value.(bool); !ok {
				return BadAuthRequest("无效的技能引用状态")
			}
		case "mentionToken":
			if value != "@["+id+"]" {
				return BadAuthRequest("技能引用与标识不一致")
			}
		default:
			return BadAuthRequest("技能引用包含未支持的字段")
		}
	}
	return nil
}

// Explicit message schemas keep provider credentials, configurations and temporary URLs out of history.
func historyPayload(input map[string]any, id string) (string, []string, time.Time, error) {
	allowed := strings.Fields("id role mode content reasoning createdAt status model resultStorageKeys error generationErrorCode generationOperation attachments references settings taskIds clientOperationId retryOf attemptGroupId generationStage generationEffectKeys errorKind mediaRecoverable syncInterrupted")
	allowedSet := map[string]bool{}
	for _, key := range allowed {
		allowedSet[key] = true
	}
	for key := range input {
		if !allowedSet[key] {
			return "", nil, time.Time{}, BadAuthRequest("创作消息包含未支持的字段")
		}
	}
	if input["id"] != id || (input["role"] != "user" && input["role"] != "assistant") {
		return "", nil, time.Time{}, BadAuthRequest("无效的创作消息")
	}
	if _, ok := input["content"].(string); !ok {
		return "", nil, time.Time{}, BadAuthRequest("缺少消息正文")
	}
	created, err := time.Parse(time.RFC3339Nano, historyString(input["createdAt"]))
	if err != nil {
		return "", nil, time.Time{}, BadAuthRequest("无效的消息时间")
	}
	resources := map[string]bool{}
	validateKey := func(value any) bool {
		key, ok := value.(string)
		if !ok || !strings.HasPrefix(key, "resource:") || !historyID.MatchString(strings.TrimPrefix(key, "resource:")) {
			return false
		}
		resources[strings.TrimPrefix(key, "resource:")] = true
		return true
	}
	for key, value := range input {
		switch key {
		case "mediaRecoverable", "syncInterrupted":
			if _, ok := value.(bool); !ok {
				return "", nil, time.Time{}, BadAuthRequest("无效的消息状态")
			}
		case "attachments", "references":
			items, ok := value.([]any)
			if !ok || len(items) > 100 {
				return "", nil, time.Time{}, BadAuthRequest("无效的消息引用")
			}
			fields := strings.Fields("id name type storageKey previewStorageKey bytes width height durationMs nodeId kind label title text active sourceType assetId category mentionToken attachmentId toolId toolType toolIcon")
			for _, item := range items {
				record, ok := item.(map[string]any)
				if !ok {
					return "", nil, time.Time{}, BadAuthRequest("无效的消息引用")
				}
				if key == "references" && record["kind"] == "skill" {
					if err := validateHistorySkillReference(record); err != nil {
						return "", nil, time.Time{}, err
					}
					continue
				}
				for field, v := range record {
					if !slices.Contains(fields, field) {
						return "", nil, time.Time{}, BadAuthRequest("消息引用包含临时地址或未支持的字段")
					}
					if field == "storageKey" || field == "previewStorageKey" {
						if !validateKey(v) {
							return "", nil, time.Time{}, BadAuthRequest("消息媒体必须使用云端资源引用")
						}
					} else {
						switch v.(type) {
						case string, bool, float64:
						default:
							return "", nil, time.Time{}, BadAuthRequest("无效的消息引用字段")
						}
					}
				}
				if key == "attachments" && !validateKey(record["storageKey"]) {
					return "", nil, time.Time{}, BadAuthRequest("附件缺少云端资源引用")
				}
			}
		case "resultStorageKeys", "taskIds", "generationEffectKeys":
			items, ok := value.([]any)
			if !ok || len(items) > 100 {
				return "", nil, time.Time{}, BadAuthRequest("无效的消息标识列表")
			}
			for _, item := range items {
				if key == "resultStorageKeys" {
					if !validateKey(item) {
						return "", nil, time.Time{}, BadAuthRequest("结果缺少云端资源引用")
					}
				} else if _, ok := item.(string); !ok {
					return "", nil, time.Time{}, BadAuthRequest("无效的消息标识")
				}
			}
		case "settings":
			if err := validateHistorySettings(value); err != nil {
				return "", nil, time.Time{}, err
			}
		default:
			if _, ok := value.(string); !ok {
				return "", nil, time.Time{}, BadAuthRequest("无效的消息字段")
			}
		}
	}
	encoded, err := json.Marshal(input)
	if err != nil || len(encoded) > 256<<10 {
		return "", nil, time.Time{}, BadAuthRequest("单条创作消息超过 256 KiB")
	}
	ids := []string{}
	for id := range resources {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return string(encoded), ids, created, nil
}

func historyString(value any) string { text, _ := value.(string); return text }

func (s *Service) SyncCreationHistory(userID, id string, req CreationHistoryMutation) (*CreationHistoryDetail, error) {
	if userID == "" || !historyID.MatchString(id) || len(req.Messages) > 100 {
		return nil, BadAuthRequest("无效的创作历史同步请求")
	}
	if req.Metadata != nil && (req.Metadata.Revision < 0 || utf8.RuneCountInString(req.Metadata.Title) > 120 || strings.TrimSpace(req.Metadata.Title) == "") {
		return nil, BadAuthRequest("无效的创作标题")
	}
	if req.Delete && (req.Metadata != nil || len(req.Messages) > 0) {
		return nil, BadAuthRequest("删除不能混合其他修改")
	}
	conflicts := []string{}
	var result *CreationHistoryDetail
	err := s.repo.MutateCreationConversation(userID, id, func(row *model.CreationConversation, repo *repository.Repository) error {
		if row.Deleted {
			result = &CreationHistoryDetail{CreationConversation: *row, Messages: []CreationHistoryMessage{}, Conflicts: []string{}}
			return nil
		}
		if req.Delete {
			row.Deleted = true
			row.Title = ""
			row.CanvasID = ""
			row.Revision++
			row.UpdatedAt = time.Now().UTC()
			if err := repo.ClearCreationConversationMessages(userID, id); err != nil {
				return err
			}
			result = &CreationHistoryDetail{CreationConversation: *row, Messages: []CreationHistoryMessage{}, Conflicts: []string{}}
			return nil
		}
		changed := false
		baseRevision := row.Revision
		useDelta := req.BaseRevision != nil && *req.BaseRevision == baseRevision
		if metadata := req.Metadata; metadata != nil {
			if metadata.Title == row.Title && metadata.CanvasID == row.CanvasID { /* idempotent retry */
			} else if metadata.Revision != row.MetadataRevision {
				conflicts = append(conflicts, "metadata")
			} else {
				if metadata.CanvasID != "" {
					if _, err := repo.CanvasProjectMetadataForUser(userID, metadata.CanvasID); err != nil {
						return BadAuthRequest("关联画布不存在或无权访问")
					}
				}
				row.Title = metadata.Title
				row.CanvasID = metadata.CanvasID
				row.MetadataRevision++
				changed = true
			}
		}
		totalCount, totalBytes, sequence, err := repo.CreationConversationMessageStats(userID, id)
		if err != nil {
			return err
		}
		seen := make(map[string]bool, len(req.Messages))
		reqIDs := make([]string, 0, len(req.Messages))
		for _, item := range req.Messages {
			if !historyID.MatchString(item.ID) || item.Revision < 0 || seen[item.ID] {
				return BadAuthRequest("无效或重复的消息 ID")
			}
			seen[item.ID] = true
			reqIDs = append(reqIDs, item.ID)
		}
		existingMsgs, err := repo.CreationConversationMessagesByIDs(userID, id, reqIDs)
		if err != nil {
			return err
		}
		byID := make(map[string]model.CreationConversationMessage, len(existingMsgs))
		for _, item := range existingMsgs {
			byID[item.ID] = item
		}
		// Pre-validate payloads and collect all referenced resource/task IDs across the batch
		// so we acquire resources FOR UPDATE once in global sorted ID order (avoiding deadlocks & N+1).
		type preparedMsg struct {
			payload   string
			resources []string
			taskIDs   []string
			created   time.Time
		}
		prepared := make(map[string]preparedMsg, len(req.Messages))
		allResourceSet := map[string]struct{}{}
		allTaskSet := map[string]struct{}{}
		for _, item := range req.Messages {
			old := byID[item.ID]
			if old.Revision == 0 && totalCount >= 5000 {
				return BadAuthRequest("创作对话已达到历史容量上限")
			}
			if old.Deleted || item.Deleted {
				continue
			}
			payload, resources, created, pErr := historyPayload(item.Data, item.ID)
			if pErr != nil {
				return pErr
			}
			var taskIDs []string
			if tasks, ok := item.Data["taskIds"].([]any); ok && len(tasks) > 0 {
				taskIDs = make([]string, 0, len(tasks))
				for _, taskID := range tasks {
					idStr := historyString(taskID)
					if idStr == "" {
						return BadAuthRequest("关联任务不存在或无权访问")
					}
					taskIDs = append(taskIDs, idStr)
				}
			}
			prepared[item.ID] = preparedMsg{payload: payload, resources: resources, taskIDs: taskIDs, created: created}
			if old.PayloadJSON == payload || old.Revision != item.Revision {
				continue
			}
			for _, resID := range resources {
				allResourceSet[resID] = struct{}{}
			}
			for _, taskID := range taskIDs {
				allTaskSet[taskID] = struct{}{}
			}
		}
		var ownedResources map[string]model.Resource
		if len(allResourceSet) > 0 {
			sortedResourceIDs := make([]string, 0, len(allResourceSet))
			for resID := range allResourceSet {
				sortedResourceIDs = append(sortedResourceIDs, resID)
			}
			sort.Strings(sortedResourceIDs)
			ownedList, resErr := repo.CreationHistoryResources(userID, sortedResourceIDs)
			if resErr != nil {
				return resErr
			}
			ownedResources = make(map[string]model.Resource, len(ownedList))
			for _, resource := range ownedList {
				ownedResources[resource.ID] = resource
			}
		}
		var ownedTasks map[string]struct{}
		if len(allTaskSet) > 0 {
			sortedTaskIDs := make([]string, 0, len(allTaskSet))
			for taskID := range allTaskSet {
				sortedTaskIDs = append(sortedTaskIDs, taskID)
			}
			sort.Strings(sortedTaskIDs)
			var taskErr error
			ownedTasks, taskErr = repo.OwnedTaskIDSet(userID, sortedTaskIDs)
			if taskErr != nil {
				return taskErr
			}
		}
		for _, item := range req.Messages {
			old := byID[item.ID]
			if old.Revision == 0 && totalCount >= 5000 {
				return BadAuthRequest("创作对话已达到历史容量上限")
			}
			if old.Deleted {
				if !item.Deleted {
					conflicts = append(conflicts, item.ID)
				}
				continue
			}
			if item.Deleted {
				if len(item.Data) > 0 {
					return BadAuthRequest("删除消息不能混合正文")
				}
				if old.Revision != item.Revision {
					conflicts = append(conflicts, item.ID)
					continue
				}
				old.UserID, old.ConversationID, old.ID = userID, id, item.ID
				old.Revision++
				old.Deleted = true
				totalBytes -= int64(len(old.PayloadJSON))
				old.PayloadJSON = ""
				if err := repo.SaveCreationConversationMessage(&old, nil); err != nil {
					return err
				}
				byID[item.ID] = old
				changed = true
				continue
			}
			pm := prepared[item.ID]
			if old.PayloadJSON == pm.payload {
				continue
			}
			if old.Revision != item.Revision {
				conflicts = append(conflicts, item.ID)
				continue
			}
			if old.Revision > 0 {
				var previous map[string]any
				if err := json.Unmarshal([]byte(old.PayloadJSON), &previous); err != nil {
					return err
				}
				if previous["status"] == "done" && item.Data["status"] != "done" {
					conflicts = append(conflicts, item.ID)
					continue
				}
			}
			for _, resID := range pm.resources {
				resource, exists := ownedResources[resID]
				if !exists {
					return BadAuthRequest("消息引用的资源不存在或无权访问")
				}
				if resource.Status != model.ResourceStatusReady {
					return BadAuthRequest("消息引用的资源尚不可用")
				}
			}
			for _, idStr := range pm.taskIDs {
				if _, exists := ownedTasks[idStr]; !exists {
					return BadAuthRequest("关联任务不存在或无权访问")
				}
			}
			totalBytes += int64(len(pm.payload) - len(old.PayloadJSON))
			if totalBytes > 16<<20 || (old.Revision == 0 && totalCount >= 5000) {
				return BadAuthRequest("创作对话已达到历史容量上限")
			}
			message := model.CreationConversationMessage{UserID: userID, ConversationID: id, ID: item.ID, Revision: old.Revision + 1, PayloadJSON: pm.payload, CreatedAt: pm.created}
			if old.Revision > 0 {
				message.CreatedAt = old.CreatedAt
				message.Sequence = old.Sequence
			} else {
				sequence++
				message.Sequence = sequence
				totalCount++
			}
			if err := repo.SaveCreationConversationMessage(&message, pm.resources); err != nil {
				return err
			}
			byID[item.ID] = message
			changed = true
		}
		if changed {
			row.Revision++
			row.UpdatedAt = time.Now().UTC()
		}
		result = &CreationHistoryDetail{
			CreationConversation: *row,
			Messages:             []CreationHistoryMessage{},
			Conflicts:            conflicts,
		}
		if useDelta && len(conflicts) == 0 {
			result.Partial = true
			result.Messages = make([]CreationHistoryMessage, 0, len(reqIDs))
			for _, msgID := range reqIDs {
				message, ok := byID[msgID]
				if !ok {
					continue
				}
				data := map[string]any{}
				if !message.Deleted {
					if unmarshalErr := json.Unmarshal([]byte(message.PayloadJSON), &data); unmarshalErr != nil {
						return unmarshalErr
					}
				}
				result.Messages = append(result.Messages, CreationHistoryMessage{ID: message.ID, Revision: message.Revision, Data: data, Deleted: message.Deleted})
			}
		} else {
			ordered, loadErr := repo.CreationConversationMessages(userID, id)
			if loadErr != nil {
				return loadErr
			}
			result.Messages = make([]CreationHistoryMessage, 0, len(ordered))
			for _, message := range ordered {
				data := map[string]any{}
				if !message.Deleted {
					if unmarshalErr := json.Unmarshal([]byte(message.PayloadJSON), &data); unmarshalErr != nil {
						return unmarshalErr
					}
				}
				result.Messages = append(result.Messages, CreationHistoryMessage{ID: message.ID, Revision: message.Revision, Data: data, Deleted: message.Deleted})
			}
		}
		return nil
	})
	return result, err
}
