package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"yingce/backend/internal/app"
	"yingce/backend/internal/ecommerceagent"
	"yingce/backend/internal/service"
)

func ecommerceAgentFailure(c *gin.Context, err error) {
	var ae *app.EcommerceAgentError
	if errors.As(err, &ae) {
		status := http.StatusBadRequest
		if ae.Code == "INSUFFICIENT_CREDITS" {
			status = http.StatusPaymentRequired
		}
		if ae.Code == "UPSTREAM_ERROR" {
			status = http.StatusBadGateway
		}
		if ae.Code == "UNAVAILABLE" {
			status = http.StatusServiceUnavailable
		}
		c.JSON(status, gin.H{"code": status, "data": nil, "msg": ae.Message, "reason": ae.Code})
		return
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		fail(c, http.StatusNotFound, errors.New("项目或任务不存在"))
		return
	}
	failService(c, err)
}

const maxEcommerceAgentSSEPerUser = 4

var ecommerceAgentSSEConns = struct {
	mu     sync.Mutex
	counts map[string]int
}{counts: make(map[string]int)}

func acquireEcommerceAgentSSESlot(userID string) (func(), bool) {
	ecommerceAgentSSEConns.mu.Lock()
	defer ecommerceAgentSSEConns.mu.Unlock()
	if ecommerceAgentSSEConns.counts[userID] >= maxEcommerceAgentSSEPerUser {
		return nil, false
	}
	ecommerceAgentSSEConns.counts[userID]++
	return func() {
		ecommerceAgentSSEConns.mu.Lock()
		defer ecommerceAgentSSEConns.mu.Unlock()
		if ecommerceAgentSSEConns.counts[userID] <= 1 {
			delete(ecommerceAgentSSEConns.counts, userID)
		} else {
			ecommerceAgentSSEConns.counts[userID]--
		}
	}, true
}

func isDoneEcommerceEvent(event ecommerceagent.Event) bool {
	switch data := event.Data.(type) {
	case map[string]any:
		done, _ := data["done"].(bool)
		return done
	case gin.H:
		done, _ := data["done"].(bool)
		return done
	default:
		return false
	}
}

type ecommerceSSEWriter struct {
	mu      sync.Mutex
	writer  gin.ResponseWriter
	started atomic.Bool
	done    atomic.Bool
	closed  atomic.Bool
}

func (w *ecommerceSSEWriter) Write(event ecommerceagent.Event) error {
	if w.closed.Load() || w.done.Load() {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writeLocked(event)
}

func (w *ecommerceSSEWriter) writeLocked(event ecommerceagent.Event) error {
	if w.closed.Load() || w.done.Load() {
		return nil
	}
	data, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if event.Event == "workflow_started" {
		w.started.Store(true)
	}
	if isDoneEcommerceEvent(event) {
		w.done.Store(true)
	}
	setStreamWriteDeadline(w.writer, defaultStreamWriteTimeout)
	if _, err = fmt.Fprintf(w.writer, "data: %s\n\n", data); err != nil {
		w.closed.Store(true)
		return err
	}
	w.writer.Flush()
	return nil
}

func (w *ecommerceSSEWriter) WriteHeartbeat() bool {
	if w.closed.Load() || w.done.Load() {
		return false
	}
	if !w.mu.TryLock() {
		return !w.closed.Load() && !w.done.Load()
	}
	defer w.mu.Unlock()
	if w.closed.Load() || w.done.Load() {
		return false
	}
	setStreamWriteDeadline(w.writer, defaultStreamWriteTimeout)
	if !w.started.Load() {
		if _, err := fmt.Fprint(w.writer, ": preparing\n\n"); err != nil {
			w.closed.Store(true)
			return false
		}
		w.writer.Flush()
		return true
	}
	return w.writeLocked(ecommerceagent.Event{Event: "PING"}) == nil
}

func (w *ecommerceSSEWriter) Close() {
	// Never block Close on w.mu so teardown cannot deadlock if a slow client stalls Flush().
	w.closed.Store(true)
}

func RegisterEcommerceAgentRoutes(r *gin.RouterGroup, svc *service.Service) {
	r.POST("/agent/quote", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		if !enforceServiceRateLimit(c, svc, "ecommerce-agent:quote:"+user.ID, 60, time.Minute) {
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
		var req ecommerceagent.Request
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		quote, err := svc.QuoteEcommerceAgent(user.ID, req)
		if err != nil {
			ecommerceAgentFailure(c, err)
			return
		}
		ok(c, quote)
	})
	r.POST("/agent/analyze", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		if !enforceServiceRateLimit(c, svc, "ecommerce-agent:analyze:"+user.ID, 12, time.Minute) {
			return
		}
		if !enforceServiceRateLimit(c, svc, "ecommerce-agent:analyze:daily:"+user.ID, 60, 24*time.Hour) {
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
		var req ecommerceagent.Request
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		result, err := svc.AnalyzeEcommerceAgent(c.Request.Context(), user.ID, req)
		if err != nil {
			ecommerceAgentFailure(c, err)
			return
		}
		ok(c, result)
	})
	r.POST("/agent/recommend", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		if !enforceServiceRateLimit(c, svc, "ecommerce-agent:analyze:"+user.ID, 12, time.Minute) {
			return
		}
		if !enforceServiceRateLimit(c, svc, "ecommerce-agent:analyze:daily:"+user.ID, 60, 24*time.Hour) {
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
		var req ecommerceagent.Request
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		result, err := svc.AnalyzeEcommerceAgent(c.Request.Context(), user.ID, req)
		if err != nil {
			ecommerceAgentFailure(c, err)
			return
		}
		ok(c, gin.H{"brief": result.Brief, "recommendations": result.Recommendations, "styleLibrary": result.StyleLibrary})
	})
	r.POST("/agent/help-write", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		if !enforceServiceRateLimit(c, svc, "ecommerce-agent:help-write:"+user.ID, 15, time.Minute) {
			return
		}
		if !enforceServiceRateLimit(c, svc, "ecommerce-agent:help-write:daily:"+user.ID, 100, 24*time.Hour) {
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8<<10)
		var req struct {
			Text     string `json:"text"`
			Platform string `json:"platform"`
			Language string `json:"language"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		result, err := svc.HelpWriteEcommerceAgent(c.Request.Context(), user.ID, req.Text, req.Platform, req.Language)
		if err != nil {
			ecommerceAgentFailure(c, err)
			return
		}
		ok(c, result)
	})
	r.POST("/agent/generate", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		if !enforceServiceRateLimit(c, svc, "ecommerce-agent:generate:"+user.ID, 8, time.Minute) {
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
		var req ecommerceagent.Request
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		view, err := svc.GenerateEcommerceAgent(c.Request.Context(), user.ID, req, func(ecommerceagent.Event) error { return nil })
		if err != nil {
			ecommerceAgentFailure(c, err)
			return
		}
		ok(c, view)
	})
	r.POST("/agent/generate/stream", func(c *gin.Context) {
		if svc != nil && svc.IsDraining() {
			fail(c, http.StatusServiceUnavailable, errors.New("服务正在重启，请稍后重试"))
			return
		}
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		if !enforceServiceRateLimit(c, svc, "ecommerce-agent:generate:"+user.ID, 8, time.Minute) {
			return
		}
		releaseSSE, okSlot := acquireEcommerceAgentSSESlot(user.ID)
		if !okSlot {
			failService(c, service.RateLimited("同时打开的电商生成流过多，请等待当前任务完成"))
			return
		}
		defer releaseSSE()
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
		var req ecommerceagent.Request
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		c.Header("Content-Type", "text/event-stream; charset=utf-8")
		c.Header("Cache-Control", "no-cache, no-store, must-revalidate")
		c.Header("Connection", "keep-alive")
		c.Header("X-Accel-Buffering", "no")
		c.Status(http.StatusOK)
		stream := &ecommerceSSEWriter{writer: c.Writer}
		streamCtx, cancelStream := context.WithCancel(c.Request.Context())
		var drainCh <-chan struct{}
		if svc != nil {
			drainCh = svc.DrainSignal()
		}
		stop := make(chan struct{})
		var heartbeatWG sync.WaitGroup
		heartbeatWG.Add(1)
		defer func() {
			cancelStream()
			stream.Close()
			close(stop)
			heartbeatWG.Wait()
			clearStreamWriteDeadline(c.Writer)
		}()
		go func() {
			defer heartbeatWG.Done()
			ticker := time.NewTicker(15 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-stop:
					return
				case <-streamCtx.Done():
					return
				case <-drainCh:
					cancelStream()
					return
				case <-ticker.C:
					if !stream.WriteHeartbeat() {
						cancelStream()
						return
					}
				}
			}
		}()
		_, err = svc.GenerateEcommerceAgent(streamCtx, user.ID, req, stream.Write)
		if err != nil {
			code := "UPSTREAM_ERROR"
			message := "生成失败"
			var ae *app.EcommerceAgentError
			var appErr *service.AppError
			if errors.As(err, &ae) {
				code, message = ae.Code, ae.Message
			} else if errors.As(err, &appErr) && appErr.Code == service.CodeQuotaExceeded {
				code, message = strings.ToUpper(string(appErr.Reason)), appErr.Message
			}
			if errors.Is(err, streamCtx.Err()) || c.Request.Context().Err() != nil {
				code, message = "CANCELLED", "任务已取消"
			}
			_ = stream.Write(ecommerceagent.Event{Event: "message", Answer: "ERROR: " + message, Data: gin.H{"done": true, "error": true, "code": code}})
		}
	})
	r.POST("/canvas/placeholder", func(c *gin.Context) {
		if _, err := currentUser(c, svc); err != nil {
			failService(c, err)
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
		var req struct {
			Count       int    `json:"count"`
			ImageCount  int    `json:"imageCount"`
			AspectRatio string `json:"aspectRatio"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		count := req.Count
		if count == 0 {
			count = req.ImageCount
		}
		if count < 1 || count > 15 {
			fail(c, http.StatusBadRequest, errors.New("占位页数须为 1 至 15"))
			return
		}
		if req.AspectRatio == "" {
			req.AspectRatio = "1:1"
		}
		ok(c, ecommerceagent.Placeholder(count, req.AspectRatio))
	})
	r.POST("/canvas/save", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20)
		var req struct {
			ProjectID       string                      `json:"projectId"`
			PosterCanvas    ecommerceagent.PosterCanvas `json:"posterCanvas"`
			ExpectedVersion *int                        `json:"expectedVersion"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		var expected []int
		if req.ExpectedVersion != nil {
			expected = []int{*req.ExpectedVersion}
		}
		version, err := svc.SaveEcommerceAgentCanvas(user.ID, req.ProjectID, req.PosterCanvas, expected...)
		if err != nil {
			ecommerceAgentFailure(c, err)
			return
		}
		ok(c, version)
	})
	r.GET("/canvas/:projectId", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		view, err := svc.EcommerceAgentCanvas(user.ID, c.Param("projectId"))
		if err != nil {
			ecommerceAgentFailure(c, err)
			return
		}
		ok(c, view)
	})
	r.GET("/task/:taskId", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		view, err := svc.EcommerceAgentTask(user.ID, c.Param("taskId"))
		if err != nil {
			ecommerceAgentFailure(c, err)
			return
		}
		ok(c, view)
	})
	r.GET("/agent/projects/:projectId/task", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		view, err := svc.LatestEcommerceAgentProjectTask(user.ID, c.Param("projectId"))
		if err != nil {
			ecommerceAgentFailure(c, err)
			return
		}
		ok(c, view)
	})
	r.POST("/task/:taskId/cancel", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		view, err := svc.CancelEcommerceAgent(user.ID, c.Param("taskId"))
		if err != nil {
			ecommerceAgentFailure(c, err)
			return
		}
		ok(c, view)
	})
}
