package app

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"yingce/backend/internal/model"
)

func TestIsTextReplayTaskRequest(t *testing.T) {
	cases := []struct {
		name  string
		input map[string]any
		want  bool
	}{
		{"replay 布尔 true", map[string]any{"replay": true}, true},
		{"replay 字符串 true", map[string]any{"replay": "true"}, true},
		{"replay 字符串 True 大小写", map[string]any{"replay": "TRUE"}, true},
		{"replay 布尔 false", map[string]any{"replay": false}, false},
		{"无 replay 字段", map[string]any{"mode": "text"}, false},
		{"replay 空字符串", map[string]any{"replay": ""}, false},
		{"replay 数字", map[string]any{"replay": 1}, false},
		{"replay nil", map[string]any{"replay": nil}, false},
	}
	for _, tc := range cases {
		if got := isTextReplayTaskRequest(tc.input); got != tc.want {
			t.Errorf("%s: isTextReplayTaskRequest(%v) = %v, want %v", tc.name, tc.input, got, tc.want)
		}
	}
}

func TestTextTaskRequiresReplayBeforeQueueOrBilling(t *testing.T) {
	s, db, _, _ := creationTestService(t)
	req := creationTextRequest()
	req.Type = "text"
	_, err := s.CreateTask("user", req)
	var appErr *AppError
	if !errors.As(err, &appErr) || appErr.Status != http.StatusBadRequest || !strings.Contains(appErr.Message, "canvas_text") {
		t.Fatalf("non-replay text error = %v", err)
	}
	assertModelCount(t, db, &model.Task{}, "user_id = ?", 0, "user")
	for _, taskType := range []string{"text", "canvas_text"} {
		req.Type = taskType
		req.Input["replay"] = true
		if taskType == "canvas_text" {
			req.Input["metadata"] = map[string]any{"promptTemplateOperation": promptOperationSkillDraft, "promptTemplateVariables": "unused"}
		}
		task, err := s.CreateTask("user", req)
		if err != nil || task.Type != taskType || task.Status != model.TaskStatusTextReplay || task.BillingOrderID != "" {
			t.Fatalf("unexpected replay task for %s: %+v, %v", taskType, task, err)
		}
		if _, err := s.CompleteTextReplayTask("user", task.ID, "已生成正文"); err != nil {
			t.Fatalf("complete replay for %s: %v", taskType, err)
		}
	}
	legacy := model.Task{ID: "legacy", UserID: "user", Type: "text", Status: model.TaskStatusFailed, InputJSON: "{}"}
	if err := db.Create(&legacy).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.RetryTask("user", legacy.ID); !errors.As(err, &appErr) || appErr.Status != http.StatusBadRequest || !strings.Contains(appErr.Message, "canvas_text") {
		t.Fatalf("invalid legacy task retry error = %v", err)
	}
	failed := model.Task{
		ID: "failed-replay", UserID: "user", Type: "canvas_text", Status: model.TaskStatusFailed,
		InputJSON: `{"mode":"text","replay":true,"metadata":{"promptTemplateOperation":"skill_draft","promptTemplateVariables":"unused"}}`,
	}
	if err := db.Create(&failed).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.RetryTask("user", failed.ID); !errors.As(err, &appErr) || appErr.Status != http.StatusBadRequest || !strings.Contains(appErr.Message, "promptTemplateVariables") {
		t.Fatalf("retry into generation queue must validate template variables: %v", err)
	}
	assertModelCount(t, db, &model.Task{}, "user_id = ? AND status = ?", 0, "user", model.TaskStatusQueued)
	assertModelCount(t, db, &model.BillingOrder{}, "user_id = ?", 0, "user")
}
