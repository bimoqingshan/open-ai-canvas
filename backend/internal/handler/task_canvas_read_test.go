package handler

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
	"yingce/backend/internal/service"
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

func TestWorkspaceReadErrorsAndRecovery(t *testing.T) {
	router, db := newCanvasOperationsHTTPTest(t)
	for _, row := range []any{
		&model.Resource{ID: "own", UserID: "user", PublicURL: "private-url"},
		&model.Resource{ID: "foreign", UserID: "other"},
		&model.Resource{ID: "dangling", UserID: "user", ObjectID: "missing-object"},
		&model.Asset{ID: "own", UserID: "user", PayloadJSON: `{}`},
		&model.Asset{ID: "foreign", UserID: "other", PayloadJSON: `{}`},
		&model.CanvasProject{ID: "own", UserID: "user", Revision: 7, PayloadJSON: `{"nodes":[]}`},
		&model.CanvasProject{ID: "foreign", UserID: "other", PayloadJSON: `{}`},
		&model.CanvasProject{ID: "corrupt", UserID: "user", PayloadJSON: `[]`},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	get := func(path, validator string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/"+path, nil)
		req.AddCookie(&http.Cookie{Name: service.SessionCookieName, Value: "session.test-token"})
		if validator != "" {
			req.Header.Set("If-None-Match", validator)
		}
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		return res
	}
	assertFailure := func(path string, status int, message string) {
		t.Helper()
		res := get(path, "")
		body := decodeFailureEnvelope(t, res)
		if res.Code != status || body.Code != status || body.Reason != string(service.ReasonForStatus(status)) || body.Msg != message {
			t.Fatalf("%s: got %d %+v, want %d %q", path, res.Code, body, status, message)
		}
	}
	for route, message := range map[string]string{"resources": "资源不存在", "assets": "素材不存在", "canvas-projects": "画布不存在"} {
		assertFailure(route+"/missing", http.StatusNotFound, message)
		assertFailure(route+"/foreign", http.StatusNotFound, message)
	}
	assertFailure("resources/dangling", http.StatusInternalServerError, internalErrorMessage)
	assertFailure("canvas-projects/corrupt", http.StatusInternalServerError, "读取画布数据失败，请稍后重试")

	// 画布先读指定列的元数据，ETag 未命中才读完整正文。分别让两个阶段失败。
	var failTable string
	var bodyOnly bool
	if err := db.Callback().Query().Before("gorm:query").Register("test:workspace_read_failure", func(tx *gorm.DB) {
		if tx.Statement.Table == failTable && (!bodyOnly || len(tx.Statement.Selects) == 0) {
			tx.AddError(errors.New("private database failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path, table string
		bodyOnly    bool
	}{
		{"resources/own", "resources", false},
		{"assets/own", "assets", false},
		{"canvas-projects/own", "canvas_projects", false},
		{"canvas-projects/own", "canvas_projects", true},
	} {
		failTable, bodyOnly = tc.table, tc.bodyOnly
		assertFailure(tc.path, http.StatusInternalServerError, internalErrorMessage)
		if bodyOnly {
			if res := get(tc.path, `"canvas-7"`); res.Code != http.StatusNotModified || res.Body.Len() != 0 {
				t.Fatalf("matching ETag should skip body read: %d %s", res.Code, res.Body.String())
			}
		}
		failTable = ""
		res := get(tc.path, "")
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"id":"own"`) || strings.Contains(res.Body.String(), "private-url") {
			t.Fatalf("%s after recovery: %d %s", tc.path, res.Code, res.Body.String())
		}
		if tc.table == "canvas_projects" && res.Header().Get("ETag") != `W/"canvas-7"` {
			t.Fatalf("unexpected canvas ETag: %s", res.Header().Get("ETag"))
		}
	}
}
