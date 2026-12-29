package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"yingce/backend/internal/database"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
)

func TestWalletCreditSourcesFollowCurrentSession(t *testing.T) {
	router, db, _ := skillAuthorizationFixture(t)
	if err := database.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	repo := repository.New(db)
	svc := service.New(repo, t.TempDir())
	t.Cleanup(func() { _ = svc.Close() })
	RegisterFinanceRoutes(router.Group("/api"), svc)

	const userID = "skill-member"
	if _, _, err := repo.GrantCreditsOnce(userID, model.CreditLedgerSignupBonus, 50, "bonus", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.GrantCreditsOnce(userID, model.CreditLedgerPaymentTopup, 100, "payment", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.AdjustCredits(userID, "skill-admin", 10, "adjustment"); err != nil {
		t.Fatal(err)
	}
	if err := repo.ReserveBillingOrder(&model.BillingOrder{
		ID: "order", IdempotencyKey: "order", UserID: userID, Capability: "text",
		BillingMode: "fixed_request", AmountMicrocredits: 60, Status: model.BillingStatusReserved,
	}); err != nil {
		t.Fatal(err)
	}
	res := skillAuthorizationRequest(router, http.MethodGet, "/api/wallet?userId=skill-admin", userID, nil)
	var envelope struct {
		Code int
		Data struct{ Account map[string]any }
	}
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &envelope) != nil || envelope.Code != 0 || envelope.Data.Account["userId"] != userID {
		t.Fatalf("wallet response %d: %s", res.Code, res.Body.String())
	}
	for name, amount := range map[string]float64{
		"availableMicrocredits": 100, "reservedMicrocredits": 60,
		"giftAvailableMicrocredits": 0, "giftReservedMicrocredits": 50,
		"topupAvailableMicrocredits": 90, "topupReservedMicrocredits": 10,
		"legacyAvailableMicrocredits": 10, "legacyReservedMicrocredits": 0,
	} {
		if got := envelope.Data.Account[name]; got != amount {
			t.Fatalf("wallet %s = %v, want %v", name, got, amount)
		}
	}
}

func TestFinanceRoutesExposeChannelModelBatchDelete(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	RegisterFinanceRoutes(router.Group("/api"), &service.Service{})

	const wanted = "POST /api/admin/channels/:id/models/batch-delete"
	for _, route := range router.Routes() {
		if route.Method+" "+route.Path == wanted {
			return
		}
	}
	t.Fatalf("route %s is not registered", wanted)
}

func TestFinanceRoutesExposeChannelModelBatchReprice(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	RegisterFinanceRoutes(router.Group("/api"), &service.Service{})
	const wanted = "POST /api/admin/channels/:id/models/batch-reprice"
	found := false
	for _, route := range router.Routes() {
		if route.Method+" "+route.Path == wanted {
			found = true
		}
	}
	if !found {
		t.Fatalf("route %s is not registered", wanted)
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/admin/channels/channel/models/batch-reprice", nil))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, body = %s", response.Code, response.Body.String())
	}
}
