package handler

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
)

func TestTaskAndCanvasShareReadErrors(t *testing.T) {
	router, svc, db, _ := newDiscoverHandlerTestRouter(t)
	api := router.Group("/api")
	RegisterTaskRoutes(api, svc)
	RegisterCanvasShareRoutes(api, svc)
	for _, row := range []any{
		&model.User{ID: "reader", Username: "reader", Role: model.UserRoleUser, Status: model.UserStatusActive},
		&model.Task{ID: "foreign", UserID: "other", Status: model.TaskStatusRunning},
		&model.CanvasProject{ID: "foreign", UserID: "other"},
		&model.CanvasProject{ID: "own", UserID: "reader"},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	cookie := testSessionCookie(t, db, "reader")
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/"+path, nil)
		req.AddCookie(cookie)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		return res
	}
	if res := get("canvas-projects/own/share"); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"enabled":false`) {
		t.Fatalf("unshared canvas: %d %s", res.Code, res.Body.String())
	}
	for _, path := range []string{"tasks/missing", "tasks/foreign", "canvas-projects/missing/share", "canvas-projects/foreign/share"} {
		res := get(path)
		body := decodeFailureEnvelope(t, res)
		if res.Code != http.StatusNotFound || body.Code != http.StatusNotFound || body.Reason != "not_found" {
			t.Errorf("%s: expected 404, got %d %+v", path, res.Code, body)
		}
	}
	if err := db.Callback().Query().Before("gorm:query").Register("test:read_failure", func(tx *gorm.DB) {
		switch tx.Statement.Table {
		case "tasks", "canvas_projects":
			tx.AddError(errors.New("database temporarily unavailable"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"tasks/missing", "canvas-projects/own/share"} {
		res := get(path)
		body := decodeFailureEnvelope(t, res)
		if res.Code != http.StatusInternalServerError || body.Code != http.StatusInternalServerError || body.Msg != internalErrorMessage {
			t.Errorf("%s: expected generic 500, got %d %+v", path, res.Code, body)
		}
	}
}
