package repository

import (
	"strings"

	"yingce/backend/internal/model"
)

// AgentMemoryRecallRuns reads only owned, completed work. Journal bodies remain
// paged separately so opening a new conversation never hydrates full transcripts.
func (r *Repository) AgentMemoryRecallRuns(userID, excludeRunID, keyword string, limit int) ([]model.CloudAgentExecution, error) {
	rows := []model.CloudAgentExecution{}
	if strings.TrimSpace(userID) == "" || limit < 1 {
		return rows, nil
	}
	boundedLimit := min(limit, 15)
	if keyword = strings.TrimSpace(keyword); keyword != "" {
		query := r.db.Table("cloud_agent_executions e").
			Select("e.id, e.user_id, e.conversation_id, e.title, e.canvas_id, e.status, e.event_count, e.created_at, e.updated_at").
			Where("e.user_id = ? AND e.status = ? AND e.cleanup_pending = ?", userID, "completed", false)
		if excludeRunID != "" {
			query = query.Where(`NOT EXISTS (SELECT 1 FROM cloud_agent_executions x
				WHERE x.user_id = e.user_id AND x.id = ?
				AND COALESCE(NULLIF(x.conversation_id, ''), x.id) = COALESCE(NULLIF(e.conversation_id, ''), e.id))`, excludeRunID)
		}
		terms := strings.Fields(keyword)
		if len(terms) > 8 {
			terms = terms[:8]
		}
		for _, term := range terms {
			like := likeContainsPattern(strings.ToLower(term))
			query = query.Where(`(LOWER(e.title) LIKE ? ESCAPE '\' OR EXISTS
				(SELECT 1 FROM cloud_agent_event_records m WHERE m.user_id = e.user_id AND m.run_id = e.id
				AND LOWER(m.event_json) LIKE ? ESCAPE '\'))`, like, like)
		}
		err := query.Order("e.updated_at DESC, e.id DESC").Limit(boundedLimit).Find(&rows).Error
		return rows, err
	}

	sql := `WITH ranked AS (
		SELECT e.id, e.user_id, e.conversation_id, e.title, e.canvas_id, e.status, e.event_count, e.created_at, e.updated_at,
			ROW_NUMBER() OVER (PARTITION BY COALESCE(NULLIF(e.conversation_id, ''), e.id) ORDER BY e.created_at DESC, e.id DESC) AS rn
		FROM cloud_agent_executions e
		WHERE e.user_id = ? AND e.status = ? AND e.cleanup_pending = ?`
	args := []any{userID, "completed", false}
	if excludeRunID != "" {
		sql += ` AND NOT EXISTS (SELECT 1 FROM cloud_agent_executions x
			WHERE x.user_id = e.user_id AND x.id = ?
			AND COALESCE(NULLIF(x.conversation_id, ''), x.id) = COALESCE(NULLIF(e.conversation_id, ''), e.id))`
		args = append(args, excludeRunID)
	}
	sql += `
	)
	SELECT id, user_id, conversation_id, title, canvas_id, status, event_count, created_at, updated_at
	FROM ranked
	WHERE rn = 1
	ORDER BY updated_at DESC, id DESC
	LIMIT ?`
	args = append(args, boundedLimit)
	err := r.db.Raw(sql, args...).Scan(&rows).Error
	return rows, err
}

// CloudAgentRecentEventsForRuns 批量读取多个历史会话末尾的事件记录（按 sequence 升序返回），
// 避免记忆召回按会话逐条查询；若热点表已归档则自动回退历史归档。
func (r *Repository) CloudAgentRecentEventsForRuns(userID string, runs []model.CloudAgentExecution, perRunLimit int) (map[string][]model.CloudAgentEventRecord, error) {
	result := make(map[string][]model.CloudAgentEventRecord, len(runs))
	if strings.TrimSpace(userID) == "" || len(runs) == 0 {
		return result, nil
	}
	if perRunLimit <= 0 {
		perRunLimit = CloudAgentJournalWindow
	}
	runIDs := make([]string, 0, len(runs))
	seen := make(map[string]struct{}, len(runs))
	for _, run := range runs {
		if run.ID == "" {
			continue
		}
		if _, ok := seen[run.ID]; ok {
			continue
		}
		seen[run.ID] = struct{}{}
		runIDs = append(runIDs, run.ID)
	}
	if len(runIDs) == 0 {
		return result, nil
	}
	var records []model.CloudAgentEventRecord
	err := r.db.Raw(`WITH ranked AS (
		SELECT run_id, user_id, sequence, event_json, created_at,
			ROW_NUMBER() OVER (PARTITION BY run_id ORDER BY sequence DESC) AS rn
		FROM cloud_agent_event_records
		WHERE user_id = ? AND run_id IN ?
	)
	SELECT run_id, user_id, sequence, event_json, created_at
	FROM ranked
	WHERE rn <= ?
	ORDER BY run_id ASC, sequence ASC`, userID, runIDs, perRunLimit).Scan(&records).Error
	if err != nil {
		return nil, err
	}
	for _, record := range records {
		result[record.RunID] = append(result[record.RunID], record)
	}
	missingRuns := make(map[string]model.CloudAgentExecution)
	missingRunIDs := make([]string, 0)
	for _, run := range runs {
		if len(result[run.ID]) > 0 || run.ID == "" {
			continue
		}
		if _, exists := missingRuns[run.ID]; exists {
			continue
		}
		missingRuns[run.ID] = run
		missingRunIDs = append(missingRunIDs, run.ID)
	}
	if len(missingRunIDs) > 0 {
		archives, archErr := r.cloudAgentHistoryArchives(userID, missingRunIDs)
		if !cloudAgentHistoryArchiveUnavailable(archErr) {
			if archErr != nil {
				return nil, archErr
			}
			for _, runID := range missingRunIDs {
				payload, ok := archives[runID]
				if !ok || len(payload.Events) == 0 {
					continue
				}
				events := payload.Events
				if len(events) > perRunLimit {
					events = events[len(events)-perRunLimit:]
				}
				result[runID] = events
			}
		}
	}
	return result, nil
}
