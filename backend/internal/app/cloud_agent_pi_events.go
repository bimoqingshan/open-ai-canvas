package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

// Canvas Event Handlers - 事件处理器

// handleMessageStart 处理消息开始事件
func (s *Service) handleMessageStart(userID, runID string, data map[string]any) (any, error) {
	slog.Debug("agent message_start", "run", runID)
	if err := s.mutateCloudAgentRuntimeState(userID, runID, func(fresh *cloudAgentRuntime) {
		fresh.IsGenerating = true
	}); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

// handleMessageDelta 处理消息增量事件（前端实时增量已由 Go assistant_delta 推送，此处不再落库写空行）。
func (s *Service) handleMessageDelta(_ string, _ string, _ map[string]any) (any, error) {
	return map[string]any{"ok": true, "ignored": true}, nil
}

// handleMessageEnd 处理消息结束事件（按 messageId 幂等去重，防止 /event 重试双倍计数）。
func (s *Service) handleMessageEnd(userID, runID string, data map[string]any) (any, error) {
	slog.Debug("agent message_end", "run", runID, "role", data["role"])

	// 检查消息角色，防止将用户消息误认为助手消息
	role, _ := data["role"].(string)
	if role == "user" {
		slog.Debug("agent message_end ignored", "run", runID, "role", "user")
		return map[string]any{"ok": true, "ignored": true, "reason": "user message"}, nil
	}

	// 只处理助手消息结束
	if role != "assistant" {
		slog.Debug("agent message_end ignored", "run", runID, "role", role)
		return map[string]any{"ok": true, "ignored": true, "reason": "non-assistant role: " + role}, nil
	}

	messageID, _ := data["messageId"].(string)
	if messageID == "" {
		if msg, ok := data["message"].(map[string]any); ok {
			messageID, _ = msg["id"].(string)
		}
	}
	var count int
	var duplicate bool
	if err := s.mutateCloudAgentRuntimeState(userID, runID, func(fresh *cloudAgentRuntime) {
		fresh.IsGenerating = false
		if messageID != "" && containsBoundedID(fresh.ProcessedMessageIDs, messageID) {
			duplicate = true
			count = fresh.PiAssistantResponses
			return
		}
		if messageID != "" {
			fresh.ProcessedMessageIDs = appendBoundedID(fresh.ProcessedMessageIDs, messageID, 64)
		}
		fresh.PiAssistantResponses++
		fresh.PiLastModelReceipt = nil
		count = fresh.PiAssistantResponses
	}); err != nil {
		return nil, err
	}
	if duplicate {
		return map[string]any{"ok": true, "duplicate": true, "assistantResponses": count}, nil
	}

	slog.Debug("agent assistant response completed", "run", runID, "count", count)
	return map[string]any{"ok": true, "assistantResponses": count}, nil
}

func containsBoundedID(ids []string, target string) bool {
	for _, id := range ids {
		if id == target {
			return true
		}
	}
	return false
}

func appendBoundedID(ids []string, value string, maxLen int) []string {
	ids = append(ids, value)
	if len(ids) > maxLen {
		ids = append([]string(nil), ids[len(ids)-maxLen:]...)
	}
	return ids
}

// handleError 处理错误事件
func (s *Service) handleError(userID, runID string, data map[string]any) (any, error) {
	errorMsg, _ := data["error"].(string)
	slog.Warn("agent runtime error", "run", runID, "error", errorMsg)

	if err := s.mutateCloudAgentRuntimeState(userID, runID, func(fresh *cloudAgentRuntime) {
		fresh.IsGenerating = false
		fresh.LastError = errorMsg
	}); err != nil {
		return nil, err
	}

	return map[string]any{"ok": true}, nil
}

// mutateCloudAgentRuntimeState 在最新检查点事务内原子修改指定控制字段，
// 跳过已终态运行并带退避重试，避免流式并发改写 revision 时覆盖 LastError 或丢失响应计数。
func (s *Service) mutateCloudAgentRuntimeState(userID, runID string, mutate func(*cloudAgentRuntime)) error {
	for attempt := 0; attempt < 8; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 20 * time.Millisecond)
		}
		run, err := s.repo.CloudAgent(userID, runID)
		if err != nil {
			return err
		}
		if cloudAgentRunTerminal(run.Status) {
			return nil
		}
		err = s.repo.MutateCloudAgent(userID, runID, run.Revision, func(current *model.CloudAgentExecution, _ *repository.Repository) error {
			if cloudAgentRunTerminal(current.Status) {
				return nil
			}
			fresh, err := cloudAgentDecode(current)
			if err != nil {
				return err
			}
			mutate(&fresh)
			return cloudAgentSave(current, &fresh)
		})
		if !errors.Is(err, repository.ErrCreationConflict) {
			return err
		}
	}
	return repository.ErrCreationConflict
}

func (s *Service) broadcastAgentEvent(userID, runID, kind string, payload map[string]any) error {
	for attempt := 0; attempt < 8; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 20 * time.Millisecond)
		}
		handled, err := s.repo.AppendCloudAgentStreamEventByRunID(userID, runID, func(resolvedRunID string, seq int) (string, error) {
			raw, marshalErr := json.Marshal(CloudAgentEvent{
				EventID:   fmt.Sprintf("%s:%d", resolvedRunID, seq),
				RunID:     resolvedRunID,
				Seq:       seq,
				Type:      kind,
				Payload:   payload,
				CreatedAt: time.Now(),
			})
			if marshalErr != nil {
				return "", marshalErr
			}
			return string(raw), nil
		})
		if err == nil && handled {
			return nil
		}
		if errors.Is(err, repository.ErrCreationConflict) {
			continue
		}
		if err != nil {
			return err
		}
		run, err := s.repo.CloudAgent(userID, runID)
		if err != nil {
			return err
		}
		if cloudAgentRunTerminal(run.Status) {
			return nil
		}
		err = s.repo.MutateCloudAgent(userID, runID, run.Revision, func(current *model.CloudAgentExecution, _ *repository.Repository) error {
			if cloudAgentRunTerminal(current.Status) {
				return nil
			}
			state, err := cloudAgentDecode(current)
			if err != nil {
				return err
			}
			state.event(runID, kind, payload)
			return cloudAgentSave(current, &state)
		})
		if !errors.Is(err, repository.ErrCreationConflict) {
			return err
		}
	}
	return repository.ErrCreationConflict
}
