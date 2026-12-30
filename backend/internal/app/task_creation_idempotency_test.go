package app

import (
	"encoding/json"
	"net/http"
	"testing"

	"yingce/backend/internal/database"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"

	"gorm.io/gorm"
)

func newTextTaskSubmission(t *testing.T) (*Service, *gorm.DB, CreateTaskRequest) {
	t.Helper()
	db := newSQLiteTestDB(t)
	if err := database.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	svc := New(repository.New(db), t.TempDir())
	t.Cleanup(func() { _ = svc.Close() })

	for _, id := range []string{"user-a", "user-b"} {
		if err := db.Create(&model.User{
			ID: id, Username: id, Email: id + "@example.com",
			Status: model.UserStatusActive, Role: model.UserRoleUser,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.CreditAccount{UserID: id, AvailableMicrocredits: 100000000}).Error; err != nil {
			t.Fatal(err)
		}
	}
	channel := model.ModelChannel{
		ID: "ch-idem", Name: "Idem Channel", Scope: model.ChannelScopeSystem,
		BaseURL: "https://api.example.com/v1", APIFormat: "openai", Enabled: true,
	}
	capabilityJSON, err := json.Marshal(DefaultModelCapabilityConfigForModel(string(model.ChannelInterfaceOpenAIResponse), "gpt-4o-mini"))
	if err != nil {
		t.Fatal(err)
	}
	channelModel := model.ChannelModel{
		ID: "cm-idem", ChannelID: channel.ID, ModelKey: "gpt-4o-mini", DisplayName: "GPT-4o Mini",
		Capability: "text", Protocol: model.ChannelInterfaceOpenAIResponse, Enabled: true, BillingMode: "fixed_request",
		PriceConfigured: true, UnitPriceMicrocredits: 1000, CapabilityConfigJSON: string(capabilityJSON),
	}
	priceTier := model.ChannelModelPriceTier{
		ID: "tier-idem", ChannelModelID: channelModel.ID, SelectorKey: `{}`, SelectorJSON: `{}`,
		BillingMode: "fixed_request", UnitPriceMicrocredits: 1000, PriceConfigured: true, Enabled: true,
	}
	for _, record := range []any{&channel, &channelModel, &priceTier} {
		if err := db.Create(record).Error; err != nil {
			t.Fatal(err)
		}
	}

	baseReq := CreateTaskRequest{
		Type:           "canvas_text",
		Operation:      "text",
		Prompt:         "hello idempotency",
		IdempotencyKey: "same-key-123",
		Input: map[string]any{
			"mode": "text",
			"config": map[string]any{
				"channelId":     channel.ID,
				"model":         channelModel.ModelKey,
				"interfaceType": string(channelModel.Protocol),
			},
		},
	}

	return svc, db, baseReq
}

func TestCreateTaskEnforcesIdempotencyKeyAndIsolation(t *testing.T) {
	svc, db, baseReq := newTextTaskSubmission(t)
	first, err := svc.CreateTask("user-a", baseReq)
	if err != nil {
		t.Fatalf("first CreateTask failed: %v", err)
	}
	second, err := svc.CreateTask("user-a", baseReq)
	if err != nil {
		t.Fatalf("duplicate CreateTask failed: %v", err)
	}
	if first.ID != second.ID {
		t.Fatalf("expected deduplicated task ID %q, got %q", first.ID, second.ID)
	}

	var count int64
	if err := db.Model(&model.BillingOrder{}).Where("user_id = ?", "user-a").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("expected 1 billing order for deduplicated task, got %d", count)
	}

	changedReq := baseReq
	changedReq.Prompt = "different prompt"
	if _, err := svc.CreateTask("user-a", changedReq); err == nil {
		t.Fatal("expected 409 conflict when reusing IdempotencyKey with different prompt")
	} else if appErr, ok := err.(*AppError); !ok || appErr.Status != http.StatusConflict {
		t.Fatalf("expected HTTP 409 conflict, got %v", err)
	}

	otherUser, err := svc.CreateTask("user-b", baseReq)
	if err != nil {
		t.Fatalf("other user CreateTask failed: %v", err)
	}
	if otherUser.ID == first.ID {
		t.Fatal("expected different task IDs across different users using the same IdempotencyKey")
	}
}

func TestTaskProjectCreateAndRetryRejectMissingCanvasBeforeReservation(t *testing.T) {
	svc, db, req := newTextTaskSubmission(t)
	req.ProjectID = "deleted"
	if _, err := svc.CreateTask("user-a", req); err == nil {
		t.Fatal("task created for a missing canvas")
	} else if appErr, ok := err.(*AppError); !ok || appErr.Status != http.StatusNotFound {
		t.Fatalf("create: %v", err)
	}
	var count int64
	if err := db.Model(&model.Task{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("created tasks = %d, %v", count, err)
	}
	failed := model.Task{ID: "retry", UserID: "user-a", ProjectID: req.ProjectID, Type: req.Type, Operation: req.Operation, Status: model.TaskStatusFailed, InputJSON: "{}"}
	if err := db.Create(&failed).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RetryTask(failed.UserID, failed.ID); err == nil {
		t.Fatal("task retried for a missing canvas")
	} else if appErr, ok := err.(*AppError); !ok || appErr.Status != http.StatusNotFound {
		t.Fatalf("retry: %v", err)
	}
	if err := db.Model(&model.BillingOrder{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("reserved orders = %d, %v", count, err)
	}
	stored, err := svc.repo.TaskForUser(failed.UserID, failed.ID)
	if err != nil || stored.Status != model.TaskStatusFailed {
		t.Fatalf("failed task changed: %+v, %v", stored, err)
	}
}

func TestTaskProjectWorkspaceAndEcommerce(t *testing.T) {
	svc, db := newTimelineTaskTestService(t)
	team := model.TeamContentKey("team")
	for _, item := range []any{
		&model.Project{ID: "p", UserID: "u", Name: "项目", Status: model.ProjectStatusActive},
		&model.Project{ID: "archived", UserID: "u", Name: "已归档", Status: model.ProjectStatusArchived},
		&model.CanvasProject{ID: "canvas", UserID: "u", ProjectID: "p"},
		&model.CanvasProject{ID: "orphan", UserID: "u", ProjectID: "gone"},
		&model.CanvasProject{ID: "team-canvas", UserID: team},
		&model.EcommerceProject{ID: "shop", UserID: "u", Name: "商品", Status: "active", DraftJSON: "{}", PlanJSON: "{}"},
	} {
		if err := db.Create(item).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ user, id string }{{"u", ""}, {"u", "p"}, {"u", "canvas"}, {"u", "shop"}, {team, "team-canvas"}} {
		if err := svc.ensureTaskProjectActive(tc.user, tc.id); err != nil {
			t.Fatalf("valid task project %s: %v", tc.id, err)
		}
	}
	for _, tc := range []struct{ user, id string }{{"u", "team-canvas"}, {team, "canvas"}, {"u", "orphan"}, {"other", "shop"}, {"other", "p"}} {
		if err := svc.ensureTaskProjectActive(tc.user, tc.id); err == nil {
			t.Fatalf("unexpected task project %s for %s", tc.id, tc.user)
		} else if appErr, ok := err.(*AppError); !ok || appErr.Status != http.StatusNotFound {
			t.Fatalf("expected not found for %s: %v", tc.id, err)
		}
	}
	if err := svc.ensureTaskProjectActive("u", "archived"); err == nil {
		t.Fatal("accepted archived project")
	}
}
