package app

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"

	"gorm.io/gorm"
)

func TestCloudAgentContextBatchesRecentTaskDiagnostics(t *testing.T) {
	db := newSQLiteTestDB(t)
	if err := db.AutoMigrate(&model.Task{}); err != nil {
		t.Fatal(err)
	}
	s := &Service{repo: repository.New(db)}
	run := &model.CloudAgentExecution{ID: "run", UserID: "owner"}
	state := &cloudAgentRuntime{Request: CloudAgentRequest{CanvasID: "canvas"}}
	budget := cloudAgentContextBudget{InputBudgetTokens: 20_000}
	tasks := []model.Task{
		{ID: "outside", UserID: "owner", ProjectID: "other-canvas", Status: model.TaskStatusRunning},
		{ID: "foreign", UserID: "someone-else", ProjectID: "canvas", Status: model.TaskStatusRunning},
		{ID: "step", UserID: "owner", ProjectID: "canvas", Operation: "cloud_agent_step", Status: model.TaskStatusRunning},
		{ID: "active", UserID: "owner", ProjectID: "canvas", Status: model.TaskStatusRunning, InputJSON: `{"metadata":{"nodeId":"source"}}`},
		{ID: "failed", UserID: "owner", ProjectID: "canvas", Status: model.TaskStatusFailed, ExecutionDiagnosticJSON: `{"phase":"admission","taskSubmitted":false,"safeMessage":"参考图无效"}`},
	}
	// The first ID is outside the 32-task window, so it must not cause a canvas mismatch.
	state.TaskIDs = []string{"outside"}
	for i := range 26 {
		id := fmt.Sprintf("done-%d", i)
		tasks = append(tasks, model.Task{ID: id, UserID: "owner", ProjectID: "canvas", Status: model.TaskStatusSucceeded})
		state.TaskIDs = append(state.TaskIDs, id)
	}
	state.TaskIDs = append(state.TaskIDs, "failed", "missing", "active", "foreign", "step", "active")
	if err := db.Create(&tasks).Error; err != nil {
		t.Fatal(err)
	}
	reads := 0
	if err := db.Callback().Query().After("gorm:query").Register("test:context_task_queries", func(tx *gorm.DB) {
		if tx.Statement.Table == "tasks" {
			reads++
		}
	}); err != nil {
		t.Fatal(err)
	}
	request, err := s.cloudAgentModelContext(run, state, budget)
	if err != nil {
		t.Fatal(err)
	}
	if reads != 1 {
		t.Fatalf("task reads = %d, want 1", reads)
	}
	raw := cloudAgentContextSourceContent(request.Messages, "runtime")
	var frame cloudAgentContextFrame
	if err := json.Unmarshal([]byte(strings.TrimPrefix(raw, cloudAgentRuntimeContextMarker)), &frame); err != nil {
		t.Fatal(err)
	}
	want := []cloudAgentContextTask{
		{TaskID: "failed", TaskStatus: string(model.TaskStatusFailed), Phase: "admission", Error: "参考图无效"},
		{TaskID: "missing", TaskStatus: "unavailable"},
		{TaskID: "active", TaskStatus: string(model.TaskStatusRunning), NodeID: "source", TaskSubmitted: true},
		{TaskID: "foreign", TaskStatus: "unavailable"},
		{TaskID: "active", TaskStatus: string(model.TaskStatusRunning), NodeID: "source", TaskSubmitted: true},
	}
	if frame.OlderTaskCount != 28 || !slices.Equal(frame.Tasks, want) {
		t.Fatalf("unexpected frame: %+v", frame)
	}
	state.TaskIDs = nil
	if _, err := s.cloudAgentModelContext(run, state, budget); err != nil || reads != 1 {
		t.Fatalf("empty task list: reads=%d err=%v", reads, err)
	}
	state.TaskIDs = []string{"outside"}
	if _, err := s.cloudAgentModelContext(run, state, budget); err == nil || !strings.Contains(err.Error(), "不属于当前画布") {
		t.Fatalf("wrong canvas should be rejected: %v", err)
	}
}
