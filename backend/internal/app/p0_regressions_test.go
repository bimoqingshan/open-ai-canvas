package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMeasureReferenceVideoMillisCapsAndCancels(t *testing.T) {
	svc := &Service{}
	tooMany := make([]any, maxBillingReferenceVideos+1)
	for i := range tooMany {
		tooMany[i] = map[string]any{"storageKey": "resource:vid-1"}
	}
	if _, err := svc.measureReferenceVideoMillis(context.Background(), "user-1", tooMany); err == nil || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("expected cap error, got %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	one := []any{map[string]any{"storageKey": "resource:vid-1"}}
	if _, err := svc.measureReferenceVideoMillis(ctx, "user-1", one); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestWithoutProviderAnalyticsDoesNotForceStrictUserRelay(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	ctx := withoutProviderAnalytics(context.Background())
	meta, ok := ctx.Value(providerAnalyticsKey{}).(providerAnalyticsContext)
	if !ok {
		t.Fatal("expected providerAnalyticsContext in context")
	}
	if meta.Service != nil {
		t.Fatalf("expected nil Service in withoutProviderAnalytics, got %v", meta.Service)
	}
}
