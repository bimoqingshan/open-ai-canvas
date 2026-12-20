package app

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDoBinaryWithConsumerOversizedNon2xxReturnsProviderHTTPError(t *testing.T) {
	payload := strings.Repeat("E", 320<<10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(payload))
	}))
	defer srv.Close()

	t.Setenv("CANVAS_ALLOW_PRIVATE_UPSTREAMS", "true")
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL, bytes.NewReader(nil))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	_, _, err = doBinaryWithConsumer(req, nil)
	var httpErr providerHTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("expected providerHTTPError, got %T: %v", err, err)
	}
	if httpErr.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", httpErr.StatusCode)
	}
	if httpErr.RetryAfter < 5*time.Second {
		t.Fatalf("RetryAfter = %v, want ~7s", httpErr.RetryAfter)
	}
	if len(httpErr.Body) > 256<<10 {
		t.Fatalf("body len = %d, want <= 256KiB", len(httpErr.Body))
	}
}
