package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"yingce/backend/internal/database"
	"yingce/backend/internal/kernel"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestExternalMCPErrorsReturnStructuredAppError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := database.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}

	user := &model.User{ID: "mcp-user-1", Username: "mcpuser", Role: model.UserRoleUser, Status: model.UserStatusActive}
	if err := db.Create(user).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.SystemSetting{Key: "feature_short_drama", ValueJSON: "true"}).Error; err != nil {
		t.Fatal(err)
	}
	svc := service.New(repository.New(db), t.TempDir())
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/linghua/mcp", nil)
	token := &service.ExternalAccessTokenView{ID: "tok-1", Scopes: []string{service.ExternalScopeDrama}}

	assertAppError := func(name string, got error, wantStatus int) {
		t.Helper()
		var appErr *kernel.AppError
		if !errors.As(got, &appErr) || appErr.Status != wantStatus {
			t.Fatalf("%s error = %#v, want *kernel.AppError status %d", name, got, wantStatus)
		}
		if msg := safeExternalMCPMessage(c, got); msg == "" || msg == internalErrorMessage {
			t.Fatalf("%s safeExternalMCPMessage = %q, want structured message", name, msg)
		}
	}

	_, err = readExternalMCPResource(c, svc, user, token, "linghua://whoami")
	assertAppError("missing resource scope", err, http.StatusForbidden)

	_, err = readExternalMCPResource(c, svc, user, nil, "linghua://does-not-exist")
	assertAppError("unknown resource uri", err, http.StatusNotFound)

	_, err = dispatchExternalMCPTool(c, svc, user, token, "linghua_list_models", json.RawMessage(`{}`))
	assertAppError("missing tool scope", err, http.StatusForbidden)

	_, err = dispatchExternalMCPTool(c, svc, user, token, "linghua_get_model", json.RawMessage(`{"modelId":"not-visible"}`))
	assertAppError("model detail requires read", err, http.StatusForbidden)
	_, err = dispatchExternalMCPTool(c, svc, user, nil, "linghua_get_model", json.RawMessage(`{}`))
	assertAppError("model detail requires an ID", err, http.StatusBadRequest)

	for _, tool := range []string{"linghua_list_resources", "linghua_get_resource"} {
		if isExternalMCPWriteTool(tool, nil) {
			t.Errorf("%s should remain available in read-only mode", tool)
		}
		_, err = dispatchExternalMCPTool(c, svc, user, token, tool, json.RawMessage(`{}`))
		assertAppError(tool+" requires read", err, http.StatusForbidden)
	}
	_, err = dispatchExternalMCPTool(c, svc, user, nil, "linghua_get_resource", json.RawMessage(`{}`))
	assertAppError("resource detail requires an ID", err, http.StatusBadRequest)
	_, err = dispatchExternalMCPTool(c, svc, user, nil, "linghua_list_resources", json.RawMessage(`{"pageSize":0}`))
	assertAppError("invalid resource page size", err, http.StatusBadRequest)

	_, err = dispatchExternalMCPTool(c, svc, user, nil, "linghua_list_dramas", json.RawMessage(`{bad`))
	assertAppError("invalid json args", err, http.StatusBadRequest)

	_, err = dispatchExternalMCPTool(c, svc, user, nil, "linghua_control_drama", json.RawMessage(`{"dramaId":"d1","action":"bogus"}`))
	assertAppError("invalid control action", err, http.StatusBadRequest)

	_, err = dispatchExternalMCPTool(c, svc, user, nil, "linghua_nonexistent_tool", json.RawMessage(`{}`))
	assertAppError("unknown tool", err, http.StatusNotFound)
}
