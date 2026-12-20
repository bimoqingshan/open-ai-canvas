package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestParsePaginationQueryCapsLargePageSizeAndRejectsExcessivePage(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("caps huge pageSize", func(t *testing.T) {
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx.Request = httptest.NewRequest(http.MethodGet, "/api/test?page=2&pageSize=1000000", nil)
		page, pageSize, err := parsePaginationQuery(ctx, 20)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if page != 2 || pageSize != maxQueryPageSize {
			t.Fatalf("pagination = (%d, %d), want (2, %d)", page, pageSize, maxQueryPageSize)
		}
	})

	t.Run("rejects page above max", func(t *testing.T) {
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx.Request = httptest.NewRequest(http.MethodGet, "/api/test?page=100001&pageSize=20", nil)
		if _, _, err := parsePaginationQuery(ctx, 20); err == nil {
			t.Fatal("expected error for page exceeding maxQueryPage")
		}
	})
}
