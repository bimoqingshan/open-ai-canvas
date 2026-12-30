package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"yingce/backend/internal/model"
	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func newJSONHandlerFixture(t *testing.T) (*gin.Engine, *gorm.DB, *http.Cookie, *http.Cookie) {
	t.Helper()
	router, svc, db, _ := newDiscoverHandlerTestRouter(t)
	api := router.Group("/api")
	RegisterAgentRoutes(api, svc)
	RegisterAgentMemoryRoutes(api, svc)
	RegisterAgentLessonAdminRoutes(api, svc)
	RegisterAnnouncementRoutes(api, svc)
	RegisterFeedbackRoutes(api, svc)
	RegisterPaymentRoutes(api, svc)
	registerChannelModelBatchRoutes(api, svc)
	for _, user := range []model.User{
		{ID: "member", Username: "member", Role: model.UserRoleUser, Status: model.UserStatusActive},
		{ID: "admin", Username: "admin", Role: model.UserRoleAdmin, Status: model.UserStatusActive},
	} {
		if err := db.Create(&user).Error; err != nil {
			t.Fatal(err)
		}
	}
	return router, db, testSessionCookie(t, db, "member"), testSessionCookie(t, db, "admin")
}

func TestJSONBindingHidesDecoderDetailsAndPreservesBusinessErrors(t *testing.T) {
	router, _, member, admin := newJSONHandlerFixture(t)
	const invalid = "请求参数格式无效"
	for _, tc := range []struct {
		cookie                  *http.Cookie
		method, path, body, msg string
	}{
		{member, "PATCH", "/api/agent/profile", `{"privateField":1}`, invalid},
		{member, "PATCH", "/api/agent/profile", `{} {}`, invalid},
		{member, "POST", "/api/agent/memories", `{"privateField":1}`, invalid},
		{member, "POST", "/api/announcements/read", `{"announcementIds":"bad"}`, invalid},
		{member, "POST", "/api/payments/orders", `{"productId":123}`, invalid},
		{member, "POST", "/api/payments/orders", `{"productId":"` + strings.Repeat("x", 32<<10) + `"}`, invalid},
		{admin, "POST", "/api/admin/channel-models/batch-update", `{"privateField":1}`, invalid},
		{member, "POST", "/api/feedbacks", `{"title":`, invalid},
		{member, "POST", "/api/feedbacks", `{"title":123}`, invalid},
		{member, "POST", "/api/feedbacks", `{"extra":123}`, "请填写反馈标题"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(tc.cookie)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		got := decodeFailureEnvelope(t, res)
		if res.Code != http.StatusBadRequest || got.Code != http.StatusBadRequest || got.Reason != string(service.ReasonForStatus(http.StatusBadRequest)) || got.Msg != tc.msg {
			t.Errorf("%s %s: status=%d response=%+v, want 400 %q", tc.method, tc.path, res.Code, got, tc.msg)
		}
	}
}
