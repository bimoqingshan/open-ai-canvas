package model

import (
	"encoding/json"
	"strings"
)

// TaskListSummary 存储任务列表渲染所需的轻量摘要，避免列表轮询读取 input_json / result_json 大字段。
type TaskListSummary struct {
	ClientContext    *TaskListClientContext `json:"clientContext,omitempty"`
	PreviewURL       string                 `json:"previewUrl,omitempty"`
	PreviewKind      string                 `json:"previewKind,omitempty"`
	PreviewPosterURL string                 `json:"previewPosterUrl,omitempty"`
}

type TaskListClientContext struct {
	NodeID           string `json:"nodeId,omitempty"`
	AssetTitle       string `json:"assetTitle,omitempty"`
	ConversationID   string `json:"conversationId,omitempty"`
	MessageID        string `json:"messageId,omitempty"`
	BatchID          string `json:"batchId,omitempty"`
	BatchIndex       int    `json:"batchIndex,omitempty"`
	BatchCount       int    `json:"batchCount,omitempty"`
	DomainProjectID  string `json:"domainProjectId,omitempty"`
	ChapterID        string `json:"chapterId,omitempty"`
	ChapterOperation string `json:"chapterOperation,omitempty"`
	ShotID           string `json:"shotId,omitempty"`
	WorkflowStepID   string `json:"workflowStepId,omitempty"`
	ArtifactType     string `json:"artifactType,omitempty"`
}

// ComputeTaskListSummaryJSON 生成非空的 JSON 摘要（空摘要返回 "{}"），
// 使 TasksPage 可用 COALESCE(list_summary_json, ”) <> ” 精确跳过 TOAST 大字段读取。
func ComputeTaskListSummaryJSON(taskType string, inputJSON string, resultJSON string) string {
	var summary TaskListSummary
	summary.ClientContext = computeTaskListClientContext(inputJSON)
	summary.PreviewURL, summary.PreviewKind, summary.PreviewPosterURL = computeTaskListMediaPreview(resultJSON, taskType)
	encoded, err := json.Marshal(summary)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

func computeTaskListClientContext(raw string) *TaskListClientContext {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var input struct {
		Metadata struct {
			Source          string `json:"source"`
			NodeID          string `json:"nodeId"`
			AssetTitle      string `json:"assetTitle"`
			ConversationID  string `json:"conversationId"`
			MessageID       string `json:"messageId"`
			BatchIndex      int    `json:"batchIndex"`
			BatchCount      int    `json:"batchCount"`
			DomainProjectID string `json:"domainProjectId"`
			ChapterID       string `json:"chapterId"`
			Operation       string `json:"operation"`
			ShotID          string `json:"shotId"`
			WorkflowStepID  string `json:"workflowStepId"`
			ArtifactType    string `json:"artifactType"`
			Workbench       struct {
				Batch struct {
					ID    string `json:"id"`
					Index int    `json:"index"`
					Count int    `json:"count"`
				} `json:"batch"`
			} `json:"workbench"`
		} `json:"metadata"`
	}
	if json.Unmarshal([]byte(raw), &input) != nil {
		return nil
	}
	metadata := input.Metadata
	title := []rune(strings.TrimSpace(metadata.AssetTitle))
	if len(title) > 200 {
		title = title[:200]
	}
	ctx := &TaskListClientContext{NodeID: metadata.NodeID, AssetTitle: string(title)}
	if metadata.Source == "create-page" && metadata.ConversationID != "" && metadata.MessageID != "" {
		ctx.ConversationID = metadata.ConversationID
		ctx.MessageID = metadata.MessageID
		ctx.BatchIndex = metadata.BatchIndex
		ctx.BatchCount = metadata.BatchCount
		return ctx
	}
	if batch := metadata.Workbench.Batch; metadata.Source == "workbench" && validTaskListBatch(batch.ID, batch.Index, batch.Count) {
		ctx.BatchID = batch.ID
		ctx.BatchIndex = batch.Index
		ctx.BatchCount = batch.Count
		return ctx
	}
	if metadata.ShotID != "" && metadata.WorkflowStepID != "" {
		ctx.DomainProjectID = metadata.DomainProjectID
		ctx.ShotID = metadata.ShotID
		ctx.WorkflowStepID = metadata.WorkflowStepID
		ctx.ArtifactType = metadata.ArtifactType
		return ctx
	}
	chapterOperation := ""
	if metadata.Operation == "chapter_character_breakdown" {
		chapterOperation = "characters"
	} else if metadata.Source == "short-drama-chapter-storyboard" {
		chapterOperation = "storyboard"
	}
	if chapterOperation == "" || metadata.DomainProjectID == "" || metadata.ChapterID == "" {
		if ctx.NodeID == "" && ctx.AssetTitle == "" {
			return nil
		}
		return ctx
	}
	ctx.DomainProjectID = metadata.DomainProjectID
	ctx.ChapterID = metadata.ChapterID
	ctx.ChapterOperation = chapterOperation
	return ctx
}

func validTaskListBatch(id string, index, count int) bool {
	if len(id) < 8 || len(id) > 64 || count < 1 || count > 20 || index < 0 || index >= count {
		return false
	}
	for _, char := range id {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '-' || char == '_') {
			return false
		}
	}
	return true
}

func computeTaskListMediaPreview(raw string, taskType string) (string, string, string) {
	if strings.TrimSpace(raw) == "" {
		return "", "", ""
	}
	var payload any
	if json.Unmarshal([]byte(raw), &payload) != nil {
		return "", "", ""
	}
	defaultKind := "image"
	if strings.Contains(strings.ToLower(taskType), "video") {
		defaultKind = "video"
	}
	previewURL, previewKind := findTaskListMediaPreview(payload, defaultKind)
	posterURL := findTaskListMediaPoster(payload)
	if previewKind == "image" && posterURL == "" {
		posterURL = previewURL
	}
	return previewURL, previewKind, posterURL
}

func findTaskListMediaPoster(value any) string {
	switch item := value.(type) {
	case []any:
		for _, child := range item {
			if posterURL := findTaskListMediaPoster(child); posterURL != "" {
				return posterURL
			}
		}
	case map[string]any:
		for _, key := range []string{"posterUrl", "posterURL", "thumbnailUrl", "thumbnailURL", "coverUrl", "coverURL", "poster", "thumbnail", "cover"} {
			child, exists := item[key]
			if !exists {
				continue
			}
			if previewURL, previewKind := findTaskListMediaPreview(child, "image"); previewURL != "" && previewKind == "image" {
				return previewURL
			}
		}
		for _, child := range item {
			if posterURL := findTaskListMediaPoster(child); posterURL != "" {
				return posterURL
			}
		}
	}
	return ""
}

func findTaskListMediaPreview(value any, hint string) (string, string) {
	switch item := value.(type) {
	case string:
		text := strings.TrimSpace(item)
		if !isTaskListResourceFileURL(text) && !strings.HasPrefix(text, "http://") && !strings.HasPrefix(text, "https://") {
			return "", ""
		}
		kind := hint
		lower := strings.ToLower(text)
		if strings.Contains(lower, ".mp4") || strings.Contains(lower, ".webm") || strings.Contains(lower, ".mov") {
			kind = "video"
		} else if kind != "video" {
			kind = "image"
		}
		return text, kind
	case []any:
		for _, child := range item {
			if previewURL, previewKind := findTaskListMediaPreview(child, hint); previewURL != "" {
				return previewURL, previewKind
			}
		}
	case map[string]any:
		for _, key := range []string{"images", "image", "video", "dataUrl", "url", "resultUrl", "outputUrl"} {
			child, exists := item[key]
			if !exists {
				continue
			}
			childHint := hint
			if key == "video" {
				childHint = "video"
			} else if key == "images" || key == "image" {
				childHint = "image"
			}
			if previewURL, previewKind := findTaskListMediaPreview(child, childHint); previewURL != "" {
				return previewURL, previewKind
			}
		}
	}
	return "", ""
}

func isTaskListResourceFileURL(value string) bool {
	const prefix = "/api/resources/"
	index := strings.Index(value, prefix)
	if index < 0 {
		return false
	}
	remainder := value[index+len(prefix):]
	slash := strings.IndexByte(remainder, '/')
	if slash <= 0 {
		return false
	}
	rest := remainder[slash:]
	return rest == "/file" || strings.HasPrefix(rest, "/file?") || strings.HasPrefix(rest, "/file#")
}
