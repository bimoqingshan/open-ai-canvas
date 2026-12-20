package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"yingce/backend/internal/auth"
	"yingce/backend/internal/database"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
	"yingce/backend/internal/service"
)

func TestCommunityActivityRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	db, err := database.Open(database.Config{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := database.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	const author, viewer = "community-author", "community-viewer"
	for _, value := range []any{
		&model.User{ID: author, Username: author, Role: "admin", Status: model.UserStatusActive},
		&model.User{ID: viewer, Username: viewer, Role: "user", Status: model.UserStatusActive},
		&model.AuthSession{ID: author, UserID: author, TokenHash: auth.HashToken(author), ExpiresAt: time.Now().Add(time.Hour)},
		&model.AuthSession{ID: viewer, UserID: viewer, TokenHash: auth.HashToken(viewer), ExpiresAt: time.Now().Add(time.Hour)},
		&model.CanvasProject{ID: "canvas", UserID: author, Title: "创作画布", PayloadJSON: `{"nodes":[],"connections":[]}`},
		&model.Resource{ID: "video", UserID: author, Kind: "video", Status: model.ResourceStatusReady, DurationMs: 30_000},
		&model.Resource{ID: "cover", UserID: author, Kind: "image", Status: model.ResourceStatusReady},
	} {
		if err := db.Create(value).Error; err != nil {
			t.Fatal(err)
		}
	}
	svc := service.New(repository.New(db), dir)
	t.Cleanup(func() { _ = svc.Close() })
	service.StubStoredResourceMediaDurationForTest(t, 30_000)
	previousRuntime := runtimeService
	ConfigureRuntime(svc)
	t.Cleanup(func() { ConfigureRuntime(previousRuntime) })
	router := gin.New()
	RegisterCommunityRoutes(router.Group("/api"), svc)
	const base = "/api/linghua/community"
	call := func(method, path, actor, body string, status int, dest any) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if actor != "" {
			req.AddCookie(&http.Cookie{Name: service.SessionCookieName, Value: actor + "." + actor})
		}
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != status {
			t.Fatalf("%s %s status=%d, want %d, body=%s", method, path, res.Code, status, res.Body.String())
		}
		if dest == nil {
			return
		}
		var envelope struct {
			Code int             `json:"code"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &envelope); err != nil || envelope.Code != 0 {
			t.Fatalf("invalid success envelope: %s (%v)", res.Body.String(), err)
		}
		if err := json.Unmarshal(envelope.Data, dest); err != nil {
			t.Fatal(err)
		}
	}

	var submission struct{ Work model.CommunityWork }
	call(http.MethodPost, base+"/works", author, `{"canvasProjectId":"canvas","videoResourceId":"video","coverResourceId":"cover","title":"已投稿作品","description":"创作说明","publicCanvas":true,"termsAccepted":true}`, http.StatusOK, &submission)
	call(http.MethodPost, base+"/works", author, `{"canvasProjectId":"canvas","videoResourceId":"video","coverResourceId":"cover","title":"重复画布投稿","description":"创作说明","publicCanvas":true,"termsAccepted":true}`, http.StatusBadRequest, nil)
	id := submission.Work.ID
	if id == "" || submission.Work.Status != model.CommunityWorkPending {
		t.Fatalf("unexpected submission: %#v", submission.Work)
	}
	likePath := base + "/works/" + id + "/like"
	reviewPath := "/api/admin/linghua/community/works/" + id + "/review"
	processPath := base + "/works/" + id + "/process-views"
	publicLike := "/api/public/linghua/community/works/" + id + "/like"
	call(http.MethodPut, likePath, viewer, "", http.StatusNotFound, nil)
	call(http.MethodPatch, reviewPath, author, `{"status":"approved"}`, http.StatusOK, nil)
	var myWorks struct{ Works []model.CommunityWork }
	call(http.MethodGet, base+"/my-works", author, "", http.StatusOK, &myWorks)
	if len(myWorks.Works) != 1 || myWorks.Works[0].ID != id || myWorks.Works[0].Status != model.CommunityWorkApproved {
		t.Fatalf("unexpected published works: %#v", myWorks.Works)
	}
	assertLikes := func(method, path, actor string, count int64, liked bool) {
		t.Helper()
		var state repository.CommunityWorkLikeState
		call(method, path, actor, "", http.StatusOK, &state)
		if state.LikeCount != count || state.Liked != liked {
			t.Fatalf("%s %s: likes=%#v, want %d / %t", method, path, state, count, liked)
		}
	}
	call(http.MethodPut, likePath, "", "", http.StatusUnauthorized, nil)
	assertLikes(http.MethodGet, publicLike, "", 0, false)
	assertLikes(http.MethodPut, likePath, viewer, 1, true)
	assertLikes(http.MethodPut, likePath, viewer, 1, true)
	assertLikes(http.MethodGet, publicLike, viewer, 1, false)
	assertLikes(http.MethodGet, likePath, author, 1, false)
	assertLikes(http.MethodPut, likePath, author, 2, true)
	assertList := func(path, actor string, total int) {
		t.Helper()
		var page struct {
			Works []struct{ ID, CanvasURL string }
		}
		call(http.MethodGet, base+path, actor, "", http.StatusOK, &page)
		if len(page.Works) != total || (total == 1 && (page.Works[0].ID != id || (page.Works[0].CanvasURL != "") != (path == "/my-process-views"))) {
			t.Fatalf("unexpected %s response: %#v", path, page)
		}
	}
	assertList("/my-likes", viewer, 1)
	assertLikes(http.MethodDelete, likePath, viewer, 1, false)
	assertLikes(http.MethodDelete, likePath, viewer, 1, false)
	assertList("/my-likes", viewer, 0)
	assertList("/my-likes", author, 1)

	share, err := svc.CanvasShareStatus(author, "canvas")
	if err != nil || !share.Enabled || share.Token == "" {
		t.Fatalf("published canvas is not shared: %v", err)
	}
	view := fmt.Sprintf(`{"token":%q}`, share.Token)
	call(http.MethodPost, processPath, "", view, http.StatusUnauthorized, nil)
	call(http.MethodPost, processPath, viewer, `{}`, http.StatusBadRequest, nil)
	call(http.MethodPost, processPath, viewer, `{"token":"wrong-token"}`, http.StatusNotFound, nil)
	assertList("/my-process-views", viewer, 0)
	call(http.MethodPost, processPath, viewer, view, http.StatusOK, nil)
	var firstView, latestView model.CommunityProcessView
	if err := db.Take(&firstView, "work_id = ? AND user_id = ?", id, viewer).Error; err != nil {
		t.Fatal(err)
	}
	call(http.MethodPost, processPath, viewer, view, http.StatusOK, nil)
	if err := db.Take(&latestView, "work_id = ? AND user_id = ?", id, viewer).Error; err != nil || !latestView.ViewedAt.After(firstView.ViewedAt) {
		t.Fatalf("repeat view did not advance timestamp: %v", err)
	}
	assertList("/my-process-views", viewer, 1)
	assertList("/my-process-views", author, 0)
	if err := svc.DeleteCanvasShare(author, "canvas"); err != nil {
		t.Fatal(err)
	}
	call(http.MethodPost, processPath, viewer, view, http.StatusNotFound, nil)
	assertList("/my-process-views", viewer, 0)
	call(http.MethodPatch, reviewPath, author, `{"status":"rejected","note":"下架测试"}`, http.StatusOK, nil)
	call(http.MethodGet, publicLike, "", "", http.StatusNotFound, nil)
	assertList("/my-likes", author, 0)
}

func TestPublicCommunityEndpointsRateLimited(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	db, err := database.Open(database.Config{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := database.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	svc := service.New(repository.New(db), dir)
	t.Cleanup(func() { _ = svc.Close() })
	router := gin.New()
	RegisterCommunityRoutes(router.Group("/api"), svc)

	cases := []struct {
		name  string
		path  string
		ip    string
		limit int
	}{
		{"categories", "/api/public/linghua/community/categories", "10.0.0.1:1000", 120},
		{"work-detail", "/api/public/linghua/community/works/missing-work", "10.0.0.2:1000", 120},
		{"challenges", "/api/public/linghua/community/challenges", "10.0.0.3:1000", 120},
		{"challenge-poster", "/api/public/linghua/community/challenges/missing/poster", "10.0.0.4:1000", 300},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for i := 0; i < tc.limit; i++ {
				req := httptest.NewRequest(http.MethodGet, tc.path, nil)
				req.RemoteAddr = tc.ip
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				if rec.Code == http.StatusTooManyRequests {
					t.Fatalf("%s rate limited early at request %d", tc.path, i+1)
				}
			}
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.RemoteAddr = tc.ip
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("%s request %d status=%d, want 429", tc.path, tc.limit+1, rec.Code)
			}
		})
	}
}
