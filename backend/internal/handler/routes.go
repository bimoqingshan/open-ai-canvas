package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
)

const maxTaskTextSSEPerUser = 16

var (
	taskTextSSEHeartbeatInterval = 15 * time.Second
	taskTextSSEConns             = struct {
		mu     sync.Mutex
		counts map[string]int
	}{counts: make(map[string]int)}
)

func acquireTaskTextSSESlot(userID string) (func(), bool) {
	taskTextSSEConns.mu.Lock()
	defer taskTextSSEConns.mu.Unlock()
	if taskTextSSEConns.counts[userID] >= maxTaskTextSSEPerUser {
		return nil, false
	}
	taskTextSSEConns.counts[userID]++
	return func() {
		taskTextSSEConns.mu.Lock()
		defer taskTextSSEConns.mu.Unlock()
		if taskTextSSEConns.counts[userID] <= 1 {
			delete(taskTextSSEConns.counts, userID)
		} else {
			taskTextSSEConns.counts[userID]--
		}
	}, true
}

func RegisterTaskRoutes(r *gin.RouterGroup, svc *service.Service) {
	r.GET("/admin/text-replay-stats", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		stats, err := svc.AdminTextReplayStats(user)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, stats)
	})
	registerTaskSubmissionRoutes(r, svc)
	registerTaskReadRoutes(r, svc)
	registerTaskTextReadRoutes(r, svc)
	registerPersonalTaskActions(r, svc)
}

func registerTaskSubmissionRoutes(r *gin.RouterGroup, svc *service.Service) {
	submit := func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		policy, available := loadRuntimePolicy(c, svc)
		if !available || !enforceRateLimit(c, "tasks:"+user.ID, policy.Request.TaskCreatePerMinute, time.Minute) {
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<20)
		var req service.CreateTaskRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		req.TraceID = TraceID(c)
		req.RequestID = RequestID(c)
		if teamID := c.Param("teamId"); teamID != "" {
			result, err := svc.TeamWorkspaceTask(user.ID, teamID, req, strings.HasSuffix(c.FullPath(), "/quote"))
			if err != nil {
				failService(c, err)
				return
			}
			ok(c, result)
			return
		}
		task, err := svc.CreateTask(user.ID, req)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, task)
	}
	r.POST("/tasks", submit)
	if strings.Contains(r.BasePath(), ":teamId") {
		r.POST("/tasks/quote", submit)
	}
}

func registerTaskReadRoutes(r *gin.RouterGroup, svc *service.Service) {
	r.GET("/tasks", func(c *gin.Context) {
		ownerKey, err := currentContentKey(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		pageSize, err := parsePositiveQueryInt(c.Query("pageSize"), 50)
		if err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		cursor := strings.TrimSpace(c.Query("cursor"))
		_, hasCursor := c.GetQuery("cursor")
		paginated := c.Query("paginated") == "true" || c.Query("paginated") == "1" || hasCursor
		page, err := svc.TasksPageWithOptions(ownerKey, service.TaskListOptions{
			Limit:      pageSize,
			ProjectID:  c.Query("projectId"),
			ActiveOnly: c.Query("activeOnly") == "true",
			Cursor:     cursor,
		})
		if err != nil {
			failService(c, err)
			return
		}
		if page.NextCursor != "" {
			c.Header("X-Next-Cursor", page.NextCursor)
		}
		if paginated {
			ok(c, page)
			return
		}
		ok(c, page.Tasks)
	})
	r.GET("/tasks/:id", func(c *gin.Context) {
		ownerKey, err := currentContentKey(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		task, err := svc.Task(ownerKey, c.Param("id"))
		if err != nil {
			fail(c, http.StatusNotFound, err)
			return
		}
		ok(c, task)
	})
}

func registerPersonalTaskActions(r *gin.RouterGroup, svc *service.Service) {
	r.POST("/tasks/:id/text-deltas", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		if !enforceServiceRateLimit(c, svc, "task-text-deltas:"+user.ID, 600, time.Minute) {
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 512<<10)
		var req struct {
			Content string `json:"content"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		item, err := svc.AppendTaskTextDelta(user.ID, c.Param("id"), req.Content)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, item)
	})
	registerPersonalTaskLifecycleRoutes(r, svc)
}

func registerTaskTextReadRoutes(r *gin.RouterGroup, svc *service.Service) {
	r.GET("/tasks/:id/text-deltas", func(c *gin.Context) {
		ownerKey, err := currentContentKey(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		after, err := taskTextEventCursor(c)
		if err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		result, err := svc.TaskTextReplay(ownerKey, c.Param("id"), after)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})
	r.GET("/tasks/:id/text-events", func(c *gin.Context) {
		actor, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		ownerKey, err := svc.WorkspaceContentKey(actor.ID, c.Param("teamId"))
		if err != nil {
			failService(c, err)
			return
		}
		after, err := taskTextEventCursor(c)
		if err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		initial, err := svc.CachedTaskTextReplay(c.Request.Context(), ownerKey, c.Param("id"), after)
		if err != nil {
			failService(c, err)
			return
		}
		releaseSlot, acquired := acquireTaskTextSSESlot(actor.ID)
		if !acquired {
			failService(c, service.RateLimited("当前账号打开的任务文本流连接过多，请关闭部分页面后重试"))
			return
		}
		defer releaseSlot()
		streamTaskTextEvents(c, svc, ownerKey, c.Param("id"), after, initial)
	})
}

func registerPersonalTaskLifecycleRoutes(r *gin.RouterGroup, svc *service.Service) {
	r.POST("/tasks/:id/retry", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		task, err := svc.RetryTask(user.ID, c.Param("id"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, task)
	})
	r.POST("/tasks/:id/recover-media", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		policy, available := loadRuntimePolicy(c, svc)
		if !available || !enforceRateLimit(c, "task-media-recovery:"+user.ID, policy.Request.TaskCreatePerMinute, time.Minute) {
			return
		}
		task, err := svc.RecoverTaskMedia(user.ID, c.Param("id"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, task)
	})
	r.POST("/tasks/:id/query-provider", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		result, err := svc.QueryFailedVideoTask(c.Request.Context(), user.ID, c.Param("id"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, result)
	})
	r.POST("/tasks/:id/cancel", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		task, err := svc.CancelTask(c.Request.Context(), user.ID, c.Param("id"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, task)
	})
	r.POST("/tasks/:id/text-replay-complete", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		if !enforceServiceRateLimit(c, svc, "task-text-replay-complete:"+user.ID, 60, time.Minute) {
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20)
		var req struct {
			Text string `json:"text"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		task, err := svc.CompleteTextReplayTask(user.ID, c.Param("id"), req.Text)
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, task)
	})
	r.GET("/tasks/:id/logs", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		logs, err := svc.TaskLogs(user.ID, c.Param("id"))
		if err != nil {
			failService(c, err)
			return
		}
		ok(c, logs)
	})
}

func taskTextEventCursor(c *gin.Context) (int64, error) {
	queryRaw, headerRaw := c.Query("after"), c.GetHeader("Last-Event-ID")
	var cursor int64
	for _, item := range []struct {
		name string
		raw  string
	}{
		{name: "after", raw: queryRaw},
		{name: "Last-Event-ID", raw: headerRaw},
	} {
		if item.raw == "" {
			continue
		}
		value, err := strconv.ParseInt(item.raw, 10, 64)
		if err != nil || value < 0 {
			return 0, errors.New("after 或 Last-Event-ID 必须是非负整数")
		}
		if value > cursor {
			cursor = value
		}
	}
	return cursor, nil
}

func streamTaskTextEvents(c *gin.Context, svc *service.Service, userID string, taskID string, after int64, replay *service.TextReplayResult) {
	defer clearStreamWriteDeadline(c.Writer)
	c.Header("Content-Type", "text/event-stream; charset=utf-8")
	c.Header("Cache-Control", "no-cache, no-transform")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)
	setStreamWriteDeadline(c.Writer, defaultStreamWriteTimeout)
	if _, err := fmt.Fprint(c.Writer, ": connected\n\n"); err != nil {
		return
	}
	c.Writer.Flush()
	lastStatus := replay.Status
	lastStage := replay.Stage
	lastProgress := replay.Progress
	if err := writeTaskTextSSE(c, "progress", 0, map[string]any{"status": replay.Status, "stage": replay.Stage, "progress": replay.Progress}); err != nil {
		return
	}

	pollTicker := time.NewTicker(750 * time.Millisecond)
	heartbeatTicker := time.NewTicker(taskTextSSEHeartbeatInterval)
	defer pollTicker.Stop()
	defer heartbeatTicker.Stop()
	var drainCh <-chan struct{}
	if svc != nil {
		drainCh = svc.DrainSignal()
	}
	isRetryableReplayErr := func(err error) bool {
		if err == nil || c.Request.Context().Err() != nil {
			return false
		}
		var appErr *service.AppError
		if errors.As(err, &appErr) && appErr.Retryable {
			return true
		}
		return errors.Is(err, context.DeadlineExceeded)
	}
	const maxConsecutiveRetryableReplayErrors = 8
	retryableErrors := 0
	backoffReplay := func() bool {
		delay := time.Duration(250+retryableErrors*150) * time.Millisecond
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-c.Request.Context().Done():
			return false
		case <-drainCh:
			return false
		case <-timer.C:
			return true
		}
	}
	for {
		if c.Request.Context().Err() != nil || (svc != nil && svc.IsDraining()) {
			return
		}
		for _, delta := range replay.Deltas {
			if err := writeTaskTextSSE(c, "delta", delta.Sequence, map[string]any{"sequence": delta.Sequence, "content": delta.Content}); err != nil {
				return
			}
			after = delta.Sequence
		}
		if replay.HasMore && svc != nil && len(replay.Deltas) > 0 {
			next, err := svc.CachedTaskTextReplay(c.Request.Context(), userID, taskID, after)
			if err != nil {
				if isRetryableReplayErr(err) && retryableErrors < maxConsecutiveRetryableReplayErrors {
					retryableErrors++
					if !backoffReplay() {
						return
					}
					continue
				}
				_ = writeTaskTextSSE(c, "error", 0, map[string]string{"message": "任务文本流不可用"})
				return
			}
			retryableErrors = 0
			if next.Status != lastStatus || next.Stage != lastStage || next.Progress != lastProgress {
				if err := writeTaskTextSSE(c, "progress", 0, map[string]any{"status": next.Status, "stage": next.Stage, "progress": next.Progress}); err != nil {
					return
				}
				lastStatus, lastStage, lastProgress = next.Status, next.Stage, next.Progress
			}
			replay = next
			continue
		}
		if replay.Complete {
			_ = writeTaskTextSSE(c, "terminal", 0, replay)
			return
		}
		select {
		case <-c.Request.Context().Done():
			return
		case <-drainCh:
			return
		case <-heartbeatTicker.C:
			if svc != nil {
				if lastCheck, ok := c.Get("__sse_last_auth_check"); !ok || time.Since(lastCheck.(time.Time)) >= time.Minute {
					if _, err := refreshContentKey(c, svc); err != nil {
						return
					}
					c.Set("__sse_last_auth_check", time.Now())
				}
			}
			setStreamWriteDeadline(c.Writer, defaultStreamWriteTimeout)
			if _, err := fmt.Fprint(c.Writer, ": heartbeat\n\n"); err != nil {
				return
			}
			c.Writer.Flush()
			if c.Request.Context().Err() != nil {
				return
			}
			continue
		case <-pollTicker.C:
		}
		next, err := svc.CachedTaskTextReplay(c.Request.Context(), userID, taskID, after)
		if err != nil {
			if isRetryableReplayErr(err) && retryableErrors < maxConsecutiveRetryableReplayErrors {
				retryableErrors++
				if !backoffReplay() {
					return
				}
				continue
			}
			_ = writeTaskTextSSE(c, "error", 0, map[string]string{"message": "任务文本流不可用"})
			return
		}
		retryableErrors = 0
		if next.Status != lastStatus || next.Stage != lastStage || next.Progress != lastProgress {
			if err := writeTaskTextSSE(c, "progress", 0, map[string]any{"status": next.Status, "stage": next.Stage, "progress": next.Progress}); err != nil {
				return
			}
			lastStatus, lastStage, lastProgress = next.Status, next.Stage, next.Progress
		}
		replay = next
	}
}

func writeTaskTextSSE(c *gin.Context, event string, id int64, value any) error {
	if c.Request.Context().Err() != nil {
		return c.Request.Context().Err()
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	setStreamWriteDeadline(c.Writer, defaultStreamWriteTimeout)
	if id > 0 {
		if _, err := fmt.Fprintf(c.Writer, "id: %d\n", id); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, data); err != nil {
		return err
	}
	c.Writer.Flush()
	return c.Request.Context().Err()
}
