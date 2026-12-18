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

// handleMessageDelta 处理消息增量事件
func (s *Service) handleMessageDelta(userID, runID string, data map[string]any) (any, error) {
	delta, _ := data["delta"].(string)
	messageID, _ := data["messageId"].(string)
	slog.Debug("agent message_delta", "run", runID, "message_id", messageID, "len", len(delta))

	// 推送实时增量到前端
	if err := s.broadcastAgentEvent(userID, runID, "message_delta", map[string]any{
		"delta":     delta,
		"messageId": messageID,
	}); err != nil {
		slog.Warn("agent message_delta broadcast failed", "run", runID, "error", err)
	}

	return map[string]any{"ok": true}, nil
}

// handleMessageEnd 处理消息结束事件（关键修复点）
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

	var count int
	if err := s.mutateCloudAgentRuntimeState(userID, runID, func(fresh *cloudAgentRuntime) {
		fresh.IsGenerating = false
		fresh.PiAssistantResponses++
		count = fresh.PiAssistantResponses
	}); err != nil {
		return nil, err
	}

	slog.Debug("agent assistant response completed", "run", runID, "count", count)
	return map[string]any{"ok": true, "assistantResponses": count}, nil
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
