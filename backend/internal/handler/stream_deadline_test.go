package handler

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	_ "modernc.org/sqlite"
	"yingce/backend/internal/auth"
	"yingce/backend/internal/database"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
	"yingce/backend/internal/service"
)

type deadlineRecordingWriter struct {
	*httptest.ResponseRecorder
	mu        sync.Mutex
	deadlines []time.Time
}

func newDeadlineRecordingWriter() *deadlineRecordingWriter {
	return &deadlineRecordingWriter{ResponseRecorder: httptest.NewRecorder()}
}

func (w *deadlineRecordingWriter) SetWriteDeadline(deadline time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.deadlines = append(w.deadlines, deadline)
	return nil
}

func (w *deadlineRecordingWriter) assertDeadlineSetThenCleared(t *testing.T) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.deadlines) < 2 {
		t.Fatalf("expected SetWriteDeadline to be set and cleared, got %d calls: %v", len(w.deadlines), w.deadlines)
	}
	sawNonZero := false
	for _, d := range w.deadlines[:len(w.deadlines)-1] {
		if !d.IsZero() {
			sawNonZero = true
			break
		}
	}
	if !sawNonZero {
		t.Fatalf("expected at least one non-zero write deadline before clear, got %v", w.deadlines)
	}
	last := w.deadlines[len(w.deadlines)-1]
	if !last.IsZero() {
		t.Fatalf("final write deadline = %v, want zero time.Time{} so keep-alive connections do not retain a sticky deadline", last)
	}
}

func TestStreamHandlersClearWriteDeadlineOnExit(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("routes streamTaskTextEvents", func(t *testing.T) {
		rw := newDeadlineRecordingWriter()
		c, _ := gin.CreateTestContext(rw)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/tasks/task-1/text-events", nil)
		replay := &service.TextReplayResult{
			Deltas:   []model.TaskTextDelta{{Sequence: 1, Content: "hello"}},
			Complete: true,
			Status:   model.TaskStatusSucceeded,
			Progress: 100,
		}
		streamTaskTextEvents(c, nil, "user-1", "task-1", 0, replay)
		rw.assertDeadlineSetThenCleared(t)
	})

	t.Run("system_proxy_stream SSE", func(t *testing.T) {
		rw := newDeadlineRecordingWriter()
		c, _ := gin.CreateTestContext(rw)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/ai/system/channel/responses", nil)
		upstream := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader("data: ok\n\n")),
		}
		if _, err := streamSystemProxyResponse(c, upstream, 1<<20); err != nil {
			t.Fatalf("streamSystemProxyResponse() error = %v", err)
		}
		rw.assertDeadlineSetThenCleared(t)
	})

	t.Run("system_proxy_stream binary", func(t *testing.T) {
		rw := newDeadlineRecordingWriter()
		c, _ := gin.CreateTestContext(rw)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/ai/system/channel/videos", nil)
		upstream := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"video/mp4"}},
			Body:       io.NopCloser(strings.NewReader("mp4-bytes")),
		}
		if err := streamSystemProxyBinaryWithService(c, nil, upstream, 1<<20); err != nil {
			t.Fatalf("streamSystemProxyBinaryWithService() error = %v", err)
		}
		rw.assertDeadlineSetThenCleared(t)
	})

	t.Run("custom_proxy SSE", func(t *testing.T) {
		rw := newDeadlineRecordingWriter()
		c, _ := gin.CreateTestContext(rw)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/ai/custom", nil)
		upstream := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader("data: hi\n\n")),
		}
		writeCustomRelayResponse(c, nil, upstream, "secret-token-1234", 1<<20, false)
		rw.assertDeadlineSetThenCleared(t)
	})

	t.Run("custom_proxy binary", func(t *testing.T) {
		rw := newDeadlineRecordingWriter()
		c, _ := gin.CreateTestContext(rw)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/ai/custom", nil)
		upstream := &http.Response{
			StatusCode:    http.StatusOK,
			ContentLength: 5,
			Header:        http.Header{"Content-Type": []string{"audio/mpeg"}},
			Body:          io.NopCloser(strings.NewReader("audio")),
		}
		writeCustomRelayResponse(c, nil, upstream, "secret-token-1234", 1<<20, true)
		rw.assertDeadlineSetThenCleared(t)
	})

	t.Run("agent SSE events route", func(t *testing.T) {
		router, db, _ := skillAuthorizationFixture(t)
		if err := database.MigrateSchema(db); err != nil {
			t.Fatal(err)
		}
		user := "skill-member"
		key := "deadline-clear"
		id := fmt.Sprintf("ag%x", sha256.Sum256([]byte(user+"\x00"+key)))[:34]
		hash := fmt.Sprintf("%x", sha256.Sum256(nil))
		input := fmt.Sprintf(`{"cloudAgent":{"version":1,"request":{"idempotencyKey":%q}}}`, key)
		task := model.Task{ID: id, UserID: user, Operation: "cloud_agent", Status: model.TaskStatusSucceeded, InputJSON: input}
		run := model.CloudAgentExecution{
			ID: id, UserID: user, Status: "completed", Revision: 1, CheckpointVersion: 2, EventCount: 1,
			StateJSON: fmt.Sprintf(`{"request":{"prompt":"test","idempotencyKey":%q,"permissionMode":"read_only","logicalModelId":"model","budget":{"maxCredits":1}},"policy":{"compilerVersion":"frozen","systemPolicyId":"system","systemPolicyVersion":1,"mediaPolicyId":"media","mediaPolicyVersion":1,"capabilitySetVersion":"frozen","reasoningMode":"auto","profileRevision":"%[2]s","profileHash":"%[2]s","systemPolicyHash":"%[2]s","mediaPolicyHash":"%[2]s","capabilitySetHash":"%[2]s"},"profile":{"revision":"%[2]s","hash":"%[2]s"},"taskIds":[%[3]q],"decisions":{},"events":[]}`, key, hash, id),
		}
		ev := model.CloudAgentEventRecord{
			RunID: id, UserID: user, Sequence: 1,
			EventJSON: fmt.Sprintf(`{"runId":%q,"eventId":"%s:1","seq":1,"type":"text","payload":{},"createdAt":"2026-01-01T00:00:00Z"}`, id, id),
		}
		if err := db.Create(&task).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&run).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&ev).Error; err != nil {
			t.Fatal(err)
		}

		req := httptest.NewRequest(http.MethodGet, "/api/agent/runs/"+id+"/events", nil)
		req.AddCookie(&http.Cookie{Name: service.SessionCookieName, Value: user + ".skill-access-token"})
		rw := newDeadlineRecordingWriter()
		router.ServeHTTP(rw, req)
		if rw.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rw.Code, rw.Body.String())
		}
		rw.assertDeadlineSetThenCleared(t)
	})

	t.Run("ecommerce_agent generate stream route", func(t *testing.T) {
		t.Setenv("AI_MODE", "mock")
		t.Setenv("TEXT_API_KEY", "")
		t.Setenv("IMAGE_API_KEY", "")
		db, err := gorm.Open(sqlite.Dialector{DriverName: "sqlite", DSN: "file:ecommerce-deadline-test?mode=memory&cache=shared"}, &gorm.Config{})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.AutoMigrate(&model.SystemSetting{}, &model.User{}, &model.AuthSession{}, &model.CreditAccount{}, &model.CreditLedgerEntry{}, &model.BillingOrder{}, &model.EcommerceProject{}, &model.EcommerceAgentAnalysis{}, &model.EcommerceAgentRun{}, &model.EcommerceAgentPage{}, &model.EcommerceAgentCanvasVersion{}); err != nil {
			t.Fatal(err)
		}
		user := model.User{ID: "ec-deadline-user", Username: "ec-deadline-user", Role: model.UserRoleUser, Status: model.UserStatusActive}
		if err := db.Create(&user).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.AuthSession{ID: "ec-deadline-sess", UserID: user.ID, TokenHash: auth.HashToken("ec-token"), ExpiresAt: time.Now().Add(time.Hour)}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.CreditAccount{UserID: user.ID, AvailableMicrocredits: 1_000_000}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.SystemSetting{Key: "feature_availability", ValueJSON: `{"ecommerceEnabled":true,"imageWorkbenchEnabled":true}`}).Error; err != nil {
			t.Fatal(err)
		}
		svc := service.New(repository.New(db), t.TempDir())
		t.Cleanup(func() { _ = svc.Close(); sqlDB, _ := db.DB(); _ = sqlDB.Close() })
		router := gin.New()
		RegisterEcommerceAgentRoutes(router.Group("/api"), svc)

		body := `{"fileInfoList":[{"url":"https://example.invalid/product.png"}],"query":"蓝牙耳机","platform":"Amazon","language":"英语","generateType":200,"imageCount":2,"needText":false,"idempotencyKey":"ec-deadline"}`
		req := httptest.NewRequest(http.MethodPost, "/api/agent/generate/stream", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: service.SessionCookieName, Value: "ec-deadline-sess.ec-token"})
		rw := newDeadlineRecordingWriter()
		router.ServeHTTP(rw, req)
		if rw.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rw.Code, rw.Body.String())
		}
		rw.assertDeadlineSetThenCleared(t)
	})
}
