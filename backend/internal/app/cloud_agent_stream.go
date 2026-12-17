package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

// Publish upstream deltas to the same durable, revisioned transcript used by
// Agent SSE/replay. Each flush appends via CAS without mutating Transcript; falls
// back to MutateCloudAgent only for legacy/archived checkpoints.
func newCloudAgentStreamPublisher(s *Service, userID, taskID, kind string) *taskTextStreamPublisher {
	p := newTaskTextStreamPublisher(s, userID, taskID)
	written := 0
	p.sink = func(delta string) error {
		remaining := 32000 - written
		if remaining <= 0 {
			return nil
		}
		if len(delta) > remaining {
			delta = delta[:remaining]
			for !utf8.ValidString(delta) {
				delta = delta[:len(delta)-1]
			}
		}
		if delta == "" {
			return nil
		}
		messageID := taskID
		if kind == "reasoning_delta" {
			messageID += ":reasoning"
		}
		for attempt := 0; attempt < 6; attempt++ {
			if attempt > 0 {
				time.Sleep(time.Duration(attempt) * 15 * time.Millisecond)
			}
			handled, err := s.repo.AppendCloudAgentStreamEvent(userID, taskID, func(runID string, seq int) (string, error) {
				raw, marshalErr := json.Marshal(CloudAgentEvent{
					EventID:   fmt.Sprintf("%s:%d", runID, seq),
					RunID:     runID,
					Seq:       seq,
					Type:      kind,
					Payload:   map[string]any{"messageId": messageID, "text": delta},
					CreatedAt: time.Now(),
				})
				if marshalErr != nil {
					return "", marshalErr
				}
				return string(raw), nil
			})
			if err == nil && handled {
				written += len(delta)
				return nil
			}
			if err == nil && !handled {
				run, lookupErr := s.repo.CloudAgentForActiveTask(userID, taskID)
				if errors.Is(lookupErr, gorm.ErrRecordNotFound) {
					return nil
				}
				if lookupErr != nil {
					return lookupErr
				}
				err = s.repo.MutateCloudAgent(userID, run.ID, run.Revision, func(current *model.CloudAgentExecution, _ *repository.Repository) error {
					state, decodeErr := cloudAgentDecode(current)
					if decodeErr != nil {
						return decodeErr
					}
					if state.ActiveTaskID != taskID || (current.Status != "running" && current.Status != "queued") {
						return nil
					}
					state.event(run.ID, kind, map[string]any{"messageId": messageID, "text": delta})
					return cloudAgentSave(current, &state)
				})
				if err == nil {
					written += len(delta)
					return nil
				}
			}
			if errors.Is(err, repository.ErrCreationConflict) {
				continue
			}
			return err
		}
		return repository.ErrCreationConflict
	}
	return p
}
