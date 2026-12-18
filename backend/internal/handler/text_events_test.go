package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestTaskTextEventCursorPrefersQueryAndSupportsLastEventID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	request := httptest.NewRequest("GET", "/api/tasks/task-1/text-events?after=7", nil)
	request.Header.Set("Last-Event-ID", "3")
	context, _ := gin.CreateTestContext(httptest.NewRecorder())
	context.Request = request
	after, err := taskTextEventCursor(context)
	if err != nil || after != 7 {
		t.Fatalf("cursor = %d, err = %v", after, err)
	}

	request = httptest.NewRequest("GET", "/api/tasks/task-1/text-events", nil)
	request.Header.Set("Last-Event-ID", "3")
	context, _ = gin.CreateTestContext(httptest.NewRecorder())
	context.Request = request
	after, err = taskTextEventCursor(context)
	if err != nil || after != 3 {
		t.Fatalf("Last-Event-ID cursor = %d, err = %v", after, err)
	}
}

func TestTaskTextEventCursorRejectsInvalidValues(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, query := range []string{"after=abc", "after=-1"} {
		t.Run(query, func(t *testing.T) {
			request := httptest.NewRequest("GET", "/api/tasks/task-1/text-events?"+query, nil)
			context, _ := gin.CreateTestContext(httptest.NewRecorder())
			context.Request = request
			if after, err := taskTextEventCursor(context); err == nil || after != 0 {
				t.Fatalf("cursor = %d, err = %v; want a rejected cursor", after, err)
			}
		})
	}
}

func TestStreamTaskTextEventsCachedReplayReachesTerminalWithoutDuplicateDelta(t *testing.T) {
	t.Setenv("REDIS_URL", "")
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Task{}, &model.TaskTextDelta{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Task{ID: "task", UserID: "user", Status: model.TaskStatusRunning}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.TaskTextDelta{ID: "delta", UserID: "user", TaskID: "task", Sequence: 8, Content: "text", ExpiresAt: time.Now().Add(time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	svc := service.New(repository.New(db), t.TempDir())
	t.Cleanup(func() { _ = svc.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	initial, err := svc.CachedTaskTextReplay(ctx, "user", "task", 7)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Task{}).Where("id = ?", "task").Updates(map[string]any{"status": model.TaskStatusSucceeded, "progress": 100}).Error; err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(response)
	c.Request = httptest.NewRequest("GET", "/api/tasks/task/text-events", nil).WithContext(ctx)
	streamTaskTextEvents(c, svc, "user", "task", 7, initial)
	body := response.Body.String()
	if strings.Count(body, "id: 8\nevent: delta") != 1 || !strings.Contains(body, "event: terminal") || !strings.Contains(body, `"progress":100`) {
		t.Fatalf("unexpected cached SSE stream: %q", body)
	}
}

func TestStreamTaskTextEventsWritesSequenceAndTerminalEvent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	response := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(response)
	context.Request = httptest.NewRequest("GET", "/api/tasks/task-1/text-events", nil)
	replay := &service.TextReplayResult{
		Deltas:    []model.TaskTextDelta{{Sequence: 8, Content: "增量"}},
		Complete:  true,
		FinalText: "增量",
		Status:    model.TaskStatusSucceeded,
		Stage:     "已完成",
		Progress:  100,
	}
	streamTaskTextEvents(context, nil, "user-1", "task-1", 7, replay)
	if response.Header().Get("Content-Type") != "text/event-stream; charset=utf-8" {
		t.Fatalf("content type = %q", response.Header().Get("Content-Type"))
	}
	body := response.Body.String()
	if !strings.Contains(body, "event: progress") || !strings.Contains(body, `"progress":100`) || !strings.Contains(body, "id: 8\nevent: delta") || !strings.Contains(body, "event: terminal") {
		t.Fatalf("unexpected SSE body: %q", body)
	}
}

type failingSSEWriter struct {
	*httptest.ResponseRecorder
	failAfter int
	writes    int
}

func (w *failingSSEWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.writes > w.failAfter {
		return 0, errors.New("client disconnected")
	}
	return w.ResponseRecorder.Write(p)
}

func TestStreamTaskTextEventsExitsOnWriteError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	writer := &failingSSEWriter{ResponseRecorder: httptest.NewRecorder(), failAfter: 1}
	c, _ := gin.CreateTestContext(writer)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/tasks/task-1/text-events", nil)
	replay := &service.TextReplayResult{
		Deltas:   []model.TaskTextDelta{{Sequence: 1, Content: "chunk"}},
		Complete: false,
		Status:   model.TaskStatusRunning,
		Progress: 10,
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		streamTaskTextEvents(c, nil, "user-1", "task-1", 0, replay)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("streamTaskTextEvents did not exit after write failure")
	}
}

func TestAcquireTaskTextSSESlotEnforcesPerUserCap(t *testing.T) {
	userID := "sse-cap-user-" + t.Name()
	releases := make([]func(), 0, maxTaskTextSSEPerUser)
	for i := 0; i < maxTaskTextSSEPerUser; i++ {
		release, ok := acquireTaskTextSSESlot(userID)
		if !ok {
			t.Fatalf("slot %d rejected unexpectedly", i)
		}
		releases = append(releases, release)
	}
	if _, ok := acquireTaskTextSSESlot(userID); ok {
		t.Fatal("exceeded per-user task text SSE cap")
	}
	releases[0]()
	release, ok := acquireTaskTextSSESlot(userID)
	if !ok {
		t.Fatal("released slot was not reusable")
	}
	release()
	for _, fn := range releases[1:] {
		fn()
	}
}

func TestStreamTaskTextEventsRevalidatesPersonalAuthOnHeartbeat(t *testing.T) {
	t.Setenv("REDIS_URL", "")
	previousInterval := taskTextSSEHeartbeatInterval
	taskTextSSEHeartbeatInterval = 25 * time.Millisecond
	t.Cleanup(func() { taskTextSSEHeartbeatInterval = previousInterval })

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.AuthSession{}, &model.Task{}, &model.TaskTextDelta{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Task{ID: "task-auth", UserID: "user-auth", Status: model.TaskStatusRunning}).Error; err != nil {
		t.Fatal(err)
	}
	svc := service.New(repository.New(db), t.TempDir())
	t.Cleanup(func() { _ = svc.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	response := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(response)
	// No valid session cookie -> personal stream heartbeat re-validation must terminate the stream.
	c.Request = httptest.NewRequest(http.MethodGet, "/api/tasks/task-auth/text-events", nil).WithContext(ctx)
	initial := &service.TextReplayResult{Status: model.TaskStatusRunning, Progress: 10}

	done := make(chan struct{})
	go func() {
		defer close(done)
		streamTaskTextEvents(c, svc, "user-auth", "task-auth", 0, initial)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("personal task text SSE did not terminate after session became invalid")
	}
	if strings.Contains(response.Body.String(), ": heartbeat") {
		t.Fatalf("wrote heartbeat despite invalid personal session: %q", response.Body.String())
	}
}

func TestStreamTaskTextEventsPaginatesOver1000DeltasBeforeTerminal(t *testing.T) {
	t.Setenv("REDIS_URL", "")
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.Task{}, &model.TaskTextDelta{}); err != nil {
		t.Fatal(err)
	}
	user := model.User{ID: "user-pag", Username: "pag", Role: model.UserRoleUser, Status: model.UserStatusActive}
	task := model.Task{
		ID: "task-pag", UserID: user.ID, Type: "canvas_text", Status: model.TaskStatusSucceeded,
		Progress: 100, Stage: "已完成", ResultJSON: `{"mode":"text","text":"full"}`,
	}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	deltas := make([]model.TaskTextDelta, 0, 1005)
	now := time.Now()
	expires := now.Add(time.Hour)
	for i := 1; i <= 1005; i++ {
		deltas = append(deltas, model.TaskTextDelta{
			ID: fmt.Sprintf("delta-%d", i), UserID: user.ID, TaskID: task.ID, Sequence: int64(i),
			Content: "c", ByteCount: 1, CreatedAt: now, ExpiresAt: expires,
		})
	}
	if err := db.CreateInBatches(&deltas, 200).Error; err != nil {
		t.Fatal(err)
	}
	svc := service.New(repository.New(db), t.TempDir())
	t.Cleanup(func() { _ = svc.Close() })

	initial, err := svc.CachedTaskTextReplay(context.Background(), user.ID, task.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !initial.HasMore || len(initial.Deltas) != 1000 {
		t.Fatalf("expected HasMore=true and 1000 deltas, got HasMore=%v len=%d", initial.HasMore, len(initial.Deltas))
	}

	gin.SetMode(gin.TestMode)
	response := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(response)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/tasks/task-pag/text-events", nil)
	streamTaskTextEvents(c, svc, user.ID, task.ID, 0, initial)
	body := response.Body.String()
	if strings.Count(body, "event: delta\n") != 1005 {
		t.Fatalf("streamed %d deltas, want 1005", strings.Count(body, "event: delta\n"))
	}
	if !strings.Contains(body, "id: 1005\nevent: delta\n") || strings.Count(body, "event: terminal\n") != 1 {
		t.Fatalf("missing final paginated delta or terminal event: %q", body)
	}
}
