package handler

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"

	"yingce/backend/internal/model"
)

func TestResourceImageGridUsesWorkspaceOwner(t *testing.T) {
	router, svc, db, _ := newDiscoverHandlerTestRouter(t)
	registerWorkspaceResourceFiles(router.Group("/api"), svc)
	for _, id := range []string{"owner", "other"} {
		if err := db.Create(&model.User{ID: id, Username: id, Role: model.UserRoleUser, Status: model.UserStatusActive}).Error; err != nil {
			t.Fatal(err)
		}
	}
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewGray(image.Rect(0, 0, 128, 128))); err != nil {
		t.Fatal(err)
	}
	resource, err := svc.UploadResourceFile("owner", "single.png", int64(img.Len()), "image", 128, 128, 0, bytes.NewReader(img.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		user   string
		status int
	}{{"", http.StatusUnauthorized}, {"other", http.StatusNotFound}, {"owner", http.StatusOK}} {
		req := httptest.NewRequest(http.MethodGet, "/api/resources/"+resource.ID+"/image-grid", nil)
		if tc.user != "" {
			req.AddCookie(testSessionCookie(t, db, tc.user))
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, req)
		if recorder.Code != tc.status {
			t.Fatalf("user=%q status=%d, expected %d: %s", tc.user, recorder.Code, tc.status, recorder.Body)
		}
		if tc.status == http.StatusOK {
			var response struct{ Data map[string]json.RawMessage }
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil || string(response.Data["grid"]) != "null" {
				t.Fatalf("expected no detected grid, got %s", recorder.Body)
			}
		}
	}
}
