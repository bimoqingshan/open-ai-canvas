package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"yingce/backend/internal/model"
)

func TestAgentLessonListLimitsHTTP(t *testing.T) {
	router, db, user, admin := newJSONHandlerFixture(t)
	lessons := make([]model.AgentLesson, 501)
	for i := range lessons {
		lessons[i] = model.AgentLesson{ID: strconv.Itoa(i), AuthorUserID: "member", Status: model.AgentLessonStatusApproved}
	}
	if err := db.CreateInBatches(&lessons, 50).Error; err != nil {
		t.Fatal(err)
	}

	for _, list := range []struct {
		path, key string
		cookie    *http.Cookie
		max       int
	}{
		{"/api/agent/memories", "memories", user, 500},
		{"/api/admin/agent-lessons", "lessons", admin, 200},
	} {
		for _, tc := range []struct {
			query string
			count int
		}{
			{"", 100},
			{"?limit=1", 1},
			{"?limit=" + strconv.Itoa(list.max), list.max},
			{"?limit=", 0},
			{"?limit=abc", 0},
			{"?limit=0", 0},
			{"?limit=-1", 0},
			{"?limit=" + strconv.Itoa(list.max+1), 0},
		} {
			path := list.path + tc.query
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.AddCookie(list.cookie)
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)
			var body struct {
				Code int
				Msg  string
				Data map[string][]json.RawMessage
			}
			if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
				t.Fatalf("GET %s: %v", path, err)
			}
			if tc.count == 0 {
				want := fmt.Sprintf("limit 必须是 1–%d 之间的整数", list.max)
				if res.Code != http.StatusBadRequest || body.Code != http.StatusBadRequest || body.Msg != want {
					t.Fatalf("GET %s: status=%d code=%d msg=%q, want 400 %q", path, res.Code, body.Code, body.Msg, want)
				}
			} else if n := len(body.Data[list.key]); res.Code != http.StatusOK || n != tc.count {
				t.Fatalf("GET %s: status=%d count=%d, want 200 and %d rows", path, res.Code, n, tc.count)
			}
		}
	}
}
