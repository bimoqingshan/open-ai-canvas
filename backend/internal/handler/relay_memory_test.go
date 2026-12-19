package handler

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"yingce/backend/internal/database"
	"yingce/backend/internal/repository"
	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestRelayMemoryBudgetExhaustionAndRelease(t *testing.T) {
	budget := newRelayMemoryBudget(10 << 20)

	// 1. Buffering 6 MiB succeeds and releases back to 0 when done.
	payload := bytes.Repeat([]byte("a"), 6<<20)
	got, release, err := readRelayPayloadWithBudget(bytes.NewReader(payload), int64(len(payload)), 20<<20, budget)
	if err != nil {
		t.Fatalf("first readRelayPayloadWithBudget failed: %v", err)
	}
	if len(got) != len(payload) || budget.currentUsed() != int64(len(payload)) {
		t.Fatalf("unexpected len=%d used=%d", len(got), budget.currentUsed())
	}

	// 2. While 6 MiB is held, another 6 MiB payload exhausts the 10 MiB budget cleanly.
	if _, _, err := readRelayPayloadWithBudget(bytes.NewReader(payload), int64(len(payload)), 20<<20, budget); err != errRelayMemoryBudgetExhausted {
		t.Fatalf("expected errRelayMemoryBudgetExhausted, got %v", err)
	}
	if budget.currentUsed() != int64(len(payload)) {
		t.Fatalf("failed reservation leaked budget: used=%d", budget.currentUsed())
	}

	// 3. Releasing restores budget so chunked (-1 declared length) 6 MiB read succeeds.
	release()
	if budget.currentUsed() != 0 {
		t.Fatalf("expected used=0 after release, got %d", budget.currentUsed())
	}
	chunked, releaseChunked, err := readRelayPayloadWithBudget(bytes.NewReader(payload), -1, 20<<20, budget)
	if err != nil {
		t.Fatalf("chunked readRelayPayloadWithBudget failed: %v", err)
	}
	if len(chunked) != len(payload) {
		t.Fatalf("unexpected chunked len=%d", len(chunked))
	}
	releaseChunked()
	if budget.currentUsed() != 0 {
		t.Fatalf("expected used=0 after chunked release, got %d", budget.currentUsed())
	}
}

func TestCustomRelayReturns503WhenMemoryBudgetExhausted(t *testing.T) {
	gin.SetMode(gin.TestMode)
	originalBudget := globalRelayMemoryBudget
	smallBudget := newRelayMemoryBudget(8 << 20)
	globalRelayMemoryBudget = smallBudget
	defer func() {
		globalRelayMemoryBudget = originalBudget
	}()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	useCustomRelayTestClient(t, upstream.Client())
	t.Setenv("CANVAS_ALLOW_PRIVATE_UPSTREAMS", "true")
	t.Setenv("CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS", "127.0.0.1")

	payload := bytes.Repeat([]byte("a"), 5<<20)
	// Hold 5 MiB of the 8 MiB budget.
	_, holdRelease, err := readRelayPayloadWithBudget(bytes.NewReader(payload), int64(len(payload)), 20<<20, smallBudget)
	if err != nil {
		t.Fatalf("seed budget failed: %v", err)
	}
	defer holdRelease()

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/api/ai/custom", bytes.NewReader(payload))
	ctx.Request.Header.Set("Authorization", "Bearer test-custom-key")
	ctx.Request.Header.Set("Content-Type", "application/json")
	ctx.Request.Header.Set("X-Canvas-Upstream-URL", upstream.URL+"/v1/chat/completions")
	ctx.Request.Header.Set("X-Canvas-Upstream-Format", "openai")
	prepareRelayTestRequest(t, ctx.Request)

	proxyCustomRelayRequest(ctx, defaultCustomRelayTestPolicy())
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestLibTVOAuthCallbackRequiresMatchingStateCookie(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := database.MigrateSchema(db); err != nil {
		t.Fatalf("migrate schema: %v", err)
	}
	svc := service.New(repository.New(db), t.TempDir())
	router := gin.New()
	RegisterLibTVRoutes(router.Group("/api"), svc)

	// Missing cookie -> 400
	req := httptest.NewRequest(http.MethodGet, "/api/admin/settings/libtv/oauth/callback?code=c1&state=state-1", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing cookie status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}

	// Mismatched cookie -> 400
	req2 := httptest.NewRequest(http.MethodGet, "/api/admin/settings/libtv/oauth/callback?code=c1&state=state-1", nil)
	req2.AddCookie(&http.Cookie{Name: libTVStateCookie, Value: "other-state"})
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusBadRequest || !strings.Contains(rec2.Body.String(), "不匹配") {
		t.Fatalf("mismatched cookie status=%d body=%s", rec2.Code, rec2.Body.String())
	}

	// Matching cookie passes cookie check (clears cookie and proceeds to backend state lookup -> 400 invalid state)
	req3 := httptest.NewRequest(http.MethodGet, "/api/admin/settings/libtv/oauth/callback?code=c1&state=state-1", nil)
	req3.AddCookie(&http.Cookie{Name: libTVStateCookie, Value: "state-1"})
	rec3 := httptest.NewRecorder()
	router.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusBadRequest || strings.Contains(rec3.Body.String(), "不匹配") {
		t.Fatalf("matched cookie should clear cookie and validate server state, status=%d body=%s", rec3.Code, rec3.Body.String())
	}
	var cleared bool
	for _, cookie := range rec3.Result().Cookies() {
		if cookie.Name == libTVStateCookie && cookie.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatalf("expected %s cookie to be cleared after match", libTVStateCookie)
	}
}

func TestResendIfStreamUsageRejectedPreservesLargeBodyWithoutFullBuffering(t *testing.T) {
	largeErr := bytes.Repeat([]byte("e"), 256<<10)
	resp := &http.Response{
		StatusCode: http.StatusBadRequest,
		Body:       io.NopCloser(bytes.NewReader(largeErr)),
	}
	resends := 0
	out, err := resendIfStreamUsageRejected(resp, 1<<20, func() (*http.Response, error) {
		resends++
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if resends != 0 {
		t.Fatalf("resends = %d, want 0", resends)
	}
	full, err := io.ReadAll(out.Body)
	if err != nil {
		t.Fatal(err)
	}
	_ = out.Body.Close()
	if !bytes.Equal(full, largeErr) {
		t.Fatalf("body len = %d, want %d", len(full), len(largeErr))
	}
}
