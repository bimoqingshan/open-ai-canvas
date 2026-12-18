package app

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"yingce/backend/internal/kernel"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

type CloudAgentConversation struct {
	ID             string    `json:"id"`
	CanvasID       string    `json:"canvasId"`
	Title          string    `json:"title"`
	LatestRunID    string    `json:"latestRunId"`
	Status         string    `json:"status"`
	Revision       int64     `json:"revision"`
	CleanupPending bool      `json:"cleanupPending"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

type CloudAgentConversationPage struct {
	Items      []CloudAgentConversation `json:"items"`
	NextCursor string                   `json:"nextCursor,omitempty"`
}

type CloudAgentConversationRunPage struct {
	Items      []*CloudAgentRun `json:"items"`
	NextCursor string           `json:"nextCursor,omitempty"`
}

func cloudAgentHistoryCursor(value string, limit int) (*repository.CloudAgentHistoryCursor, error) {
	if limit < 1 || limit > 100 {
		return nil, BadAuthRequest("会话页大小必须是 1–100 之间的整数")
	}
	if value == "" {
		return nil, nil
	}
	if len(value) > 512 {
		return nil, BadAuthRequest("会话分页游标无效")
	}
	data, err := base64.RawURLEncoding.DecodeString(value)
	var cursor repository.CloudAgentHistoryCursor
	if err != nil || json.Unmarshal(data, &cursor) != nil || cursor.CreatedAt.IsZero() || validateCloudAgentID(cursor.ID, "轮次 ID", 80) != nil {
		return nil, BadAuthRequest("会话分页游标无效")
	}
	return &cursor, nil
}

func encodeCloudAgentHistoryCursor(run model.CloudAgentExecution) string {
	data, _ := json.Marshal(repository.CloudAgentHistoryCursor{CreatedAt: run.CreatedAt, ID: run.ID})
	return base64.RawURLEncoding.EncodeToString(data)
}

// Canvas ownership is checked before directory lookup, including empty results.
// A conversation that visited this canvas retains its global latest turn.
func (s *Service) CloudAgentConversations(userID, canvasID, before string, limit int) (*CloudAgentConversationPage, error) {
	if userID == "" {
		return nil, kernel.Unauthorized("请先登录")
	}
	if strings.TrimSpace(canvasID) == "" || validateCloudAgentID(canvasID, "画布 ID", 80) != nil {
		return nil, BadAuthRequest("需要有效的画布 ID")
	}
	cursor, err := cloudAgentHistoryCursor(before, limit)
	if err != nil {
		return nil, err
	}
	if _, err := s.repo.CanvasProjectMetadataForUser(userID, canvasID); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, kernel.NotFound("画布不存在")
		}
		return nil, err
	}
	rows, err := s.repo.CloudAgentConversations(userID, canvasID, cursor, limit+1)
	if err != nil {
		return nil, err
	}
	page := &CloudAgentConversationPage{Items: []CloudAgentConversation{}}
	if len(rows) > limit {
		page.NextCursor = encodeCloudAgentHistoryCursor(rows[limit-1])
		rows = rows[:limit]
	}
	for _, run := range rows {
		page.Items = append(page.Items, cloudAgentConversationSummary(run))
	}
	return page, nil
}

func cloudAgentConversationSummary(run model.CloudAgentExecution) CloudAgentConversation {
	id := run.ConversationID
	if id == "" {
		id = run.ID
	}
	return CloudAgentConversation{
		ID: id, CanvasID: run.CanvasID, Title: run.Title, LatestRunID: run.ID,
		Status: run.Status, Revision: run.Revision, CleanupPending: run.CleanupPending,
		CreatedAt: run.CreatedAt, UpdatedAt: run.UpdatedAt,
	}
}

// CloudAgentConversationSummaryByID 返回单个对话的最新轮次摘要。
// 当前画布目录之外的已选对话靠它判断是否变化，避免每次轮询都重读全部轮次。
func (s *Service) CloudAgentConversationSummaryByID(userID, conversationID string) (*CloudAgentConversation, error) {
	if userID == "" {
		return nil, kernel.Unauthorized("请先登录")
	}
	if err := validateCloudAgentID(conversationID, "会话 ID", 80); err != nil {
		return nil, err
	}
	row, err := s.repo.CloudAgentConversationLatest(userID, conversationID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, kernel.NotFound("Agent 对话不存在")
	}
	if err != nil {
		return nil, err
	}
	summary := cloudAgentConversationSummary(row)
	return &summary, nil
}

func (s *Service) CloudAgentConversationRuns(userID, conversationID, after string, limit int) (*CloudAgentConversationRunPage, error) {
	if userID == "" {
		return nil, kernel.Unauthorized("请先登录")
	}
	if err := validateCloudAgentID(conversationID, "会话 ID", 80); err != nil {
		return nil, err
	}
	cursor, err := cloudAgentHistoryCursor(after, limit)
	if err != nil {
		return nil, err
	}
	exists, err := s.repo.CloudAgentConversationExists(userID, conversationID)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, kernel.NotFound("Agent 对话不存在")
	}
	rows, err := s.repo.CloudAgentConversationRuns(userID, conversationID, cursor, limit+1)
	if err != nil {
		return nil, err
	}
	page := &CloudAgentConversationRunPage{Items: []*CloudAgentRun{}}
	if len(rows) > limit {
		page.NextCursor = encodeCloudAgentHistoryCursor(rows[limit-1])
		rows = rows[:limit]
	}
	items, err := s.cloudAgentConversationRunViewsBatch(userID, rows)
	if err != nil {
		return nil, err
	}
	page.Items = items
	return page, nil
}

func (s *Service) cloudAgentConversationRunViewsBatch(userID string, rows []model.CloudAgentExecution) ([]*CloudAgentRun, error) {
	if len(rows) == 0 {
		return []*CloudAgentRun{}, nil
	}
	runIDs := make([]string, 0, len(rows))
	for _, row := range rows {
		runIDs = append(runIDs, row.ID)
	}
	tasksByID, err := s.repo.TasksByIDs(runIDs)
	if err != nil {
		return nil, err
	}
	executionsByID, err := s.repo.CloudAgentsForViewBatch(userID, runIDs)
	if err != nil {
		return nil, err
	}
	nonCompactedRunIDs := make([]string, 0, len(executionsByID))
	for _, exec := range executionsByID {
		if exec != nil && !exec.HistoryCompacted {
			nonCompactedRunIDs = append(nonCompactedRunIDs, exec.ID)
		}
	}
	eventCountsByRun, err := s.repo.CloudAgentEventRecordCountsByRunIDs(userID, nonCompactedRunIDs)
	if err != nil {
		return nil, err
	}

	type preparedRun struct {
		fallback bool
		rowID    string
		task     *model.Task
		exec     *model.CloudAgentExecution
		initial  cloudAgentState
		state    cloudAgentRuntime
		stateErr error
	}
	prepared := make([]preparedRun, len(rows))
	activeTaskIDs := make([]string, 0)
	billingTaskIDs := make([]string, 0, len(rows))
	for idx, row := range rows {
		task := tasksByID[row.ID]
		exec := executionsByID[row.ID]
		if task == nil || task.UserID != userID || task.Operation != cloudAgentOperation || exec == nil {
			prepared[idx] = preparedRun{fallback: true, rowID: row.ID}
			continue
		}
		var input struct {
			Agent cloudAgentState `json:"cloudAgent"`
		}
		var initial cloudAgentState
		if json.Unmarshal([]byte(task.InputJSON), &input) == nil && input.Agent.Version == 1 && task.ID == cloudAgentID(userID, input.Agent.Request.IdempotencyKey) {
			initial = input.Agent
		} else {
			stateFromExec, decErr := cloudAgentDecode(exec)
			if decErr != nil {
				if cloudAgentTaskTerminal(task.Status) || cloudAgentRunTerminal(exec.Status) {
					initial = cloudAgentState{Version: 1, Request: CloudAgentRequest{CanvasID: task.ProjectID}}
				} else {
					prepared[idx] = preparedRun{fallback: true, rowID: row.ID}
					continue
				}
			} else if task.ID != cloudAgentID(userID, stateFromExec.Request.IdempotencyKey) || task.ProjectID != stateFromExec.Request.CanvasID {
				prepared[idx] = preparedRun{fallback: true, rowID: row.ID}
				continue
			} else {
				initial = cloudAgentState{Version: 1, Request: stateFromExec.Request, ParentID: stateFromExec.ParentID, Fingerprint: stateFromExec.Fingerprint, CreativeAnchor: stateFromExec.CreativeAnchor, ConfirmationRounds: stateFromExec.ConfirmationRounds, ConfirmationFingerprints: append([]string(nil), stateFromExec.ConfirmationFingerprints...), PendingConfirmationFingerprint: stateFromExec.PendingConfirmationFingerprint, Skills: stateFromExec.Skills, SkillVersions: stateFromExec.SkillVersions, SkillHints: stateFromExec.SkillHints, Memory: stateFromExec.Memory, Profile: stateFromExec.Profile, Policy: stateFromExec.Policy, CatalogRevision: stateFromExec.CatalogRevision}
			}
		}
		state, stateErr := cloudAgentDecodeForView(exec)
		if stateErr != nil {
			state = cloudAgentRuntime{Request: initial.Request, ParentID: initial.ParentID, CreativeAnchor: initial.CreativeAnchor, Skills: initial.Skills, SkillVersions: initial.SkillVersions, SkillHints: initial.SkillHints, Memory: initial.Memory, Profile: initial.Profile, CatalogRevision: initial.CatalogRevision, TaskIDs: []string{task.ID}, Events: []CloudAgentEvent{}}
		}
		if stateErr == nil && state.ActiveTaskID != "" && (exec.Status == "running" || exec.Status == "queued") {
			activeTaskIDs = append(activeTaskIDs, state.ActiveTaskID)
		}
		billingTaskIDs = append(billingTaskIDs, state.TaskIDs...)
		prepared[idx] = preparedRun{task: task, exec: exec, initial: initial, state: state, stateErr: stateErr}
	}

	var activeTasksByID map[string]*model.Task
	if len(activeTaskIDs) > 0 {
		activeTasksByID, err = s.repo.TasksByIDs(activeTaskIDs)
		if err != nil {
			return nil, err
		}
	}
	var ordersByTaskID map[string]model.BillingOrder
	if len(billingTaskIDs) > 0 {
		ordersByTaskID, err = s.repo.BillingOrdersByTaskIDs(userID, billingTaskIDs)
		if err != nil {
			return nil, err
		}
	}

	items := make([]*CloudAgentRun, 0, len(rows))
	for _, entry := range prepared {
		if entry.fallback {
			run, runErr := s.CloudAgentRun(userID, entry.rowID)
			if runErr != nil {
				return nil, runErr
			}
			items = append(items, run)
			continue
		}
		out := agentRunOutput(entry.task, entry.initial)
		out.ConversationID = entry.exec.ConversationID
		if out.ConversationID == "" {
			out.ConversationID = entry.exec.ID
		}
		out.Status = entry.exec.Status
		out.Revision, out.CleanupPending, out.FailureMessage = entry.exec.Revision, entry.exec.CleanupPending, entry.exec.FailureMessage
		out.UpdatedAt = entry.exec.UpdatedAt

		events := append([]CloudAgentEvent(nil), entry.state.Events...)
		if entry.exec.HistoryCompacted {
			if len(events) > repository.CloudAgentJournalWindow {
				events = events[len(events)-repository.CloudAgentJournalWindow:]
			}
			out.EventCount = len(entry.state.Events)
		} else {
			if len(events) > cloudAgentRunEventDeltaLimit {
				events = events[len(events)-cloudAgentRunEventDeltaLimit:]
			}
			total := int(eventCountsByRun[entry.exec.ID])
			if pending := entry.state.EventSeqBase + len(entry.state.Events); pending > total {
				total = pending
			}
			if entry.exec.EventCount > total {
				total = entry.exec.EventCount
			}
			out.EventCount = total
		}
		out.Events = events
		out.EventSeqBase = entry.state.EventSeqBase
		if len(out.Events) > 0 {
			out.EventSeqBase = out.Events[0].Seq - 1
			out.LatestSeq = out.Events[len(out.Events)-1].Seq
		}
		if len(out.Events) < out.EventCount {
			out.EventsTruncated = true
		}
		out.Approval = entry.state.Approval
		if cloudAgentRunTerminal(entry.exec.Status) {
			out.Approval = nil
		}
		out.PendingPageObservation = cloudAgentPendingPageObservationView(&entry.state)
		out.Step = entry.state.Step
		if entry.state.SkillVersions != nil {
			count := len(entry.state.SkillVersions)
			out.ReadableSkillCount = &count
		}
		if entry.stateErr == nil && entry.state.ActiveTaskID != "" && (entry.exec.Status == "running" || entry.exec.Status == "queued") {
			active := activeTasksByID[entry.state.ActiveTaskID]
			if active == nil || active.UserID != userID {
				return nil, kernel.NotFound("任务不存在")
			}
			if active.TextDraft != "" {
				out.ActiveMessage = map[string]string{"messageId": active.ID, "text": active.TextDraft}
			}
		}
		out.Skills = make([]cloudAgentSkill, 0, len(entry.state.Skills))
		for _, skill := range entry.state.Skills {
			skill.Instruction = ""
			skill.Files = nil
			out.Skills = append(out.Skills, skill)
		}
		for _, tid := range entry.state.TaskIDs {
			if order, ok := ordersByTaskID[tid]; ok && order.Status == model.BillingStatusSettled {
				out.SpentCredits += float64(order.ActualAmountMicrocredits) / float64(CreditScale)
			}
		}
		items = append(items, out)
	}
	return items, nil
}
