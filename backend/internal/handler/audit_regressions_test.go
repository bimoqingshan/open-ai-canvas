package handler

import (
	"bytes"
	"mime/multipart"
	"testing"
)

func buildMultipartBody(t *testing.T, fields [][2]string) (string, []byte) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, kv := range fields {
		if err := w.WriteField(kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return w.FormDataContentType(), buf.Bytes()
}

func TestMultipartProxyVideoSecondsUsesMaxValue(t *testing.T) {
	ct, body := buildMultipartBody(t, [][2]string{
		{"seconds", "5"},
		{"seconds", "12"},
		{"seconds", "4"},
	})
	if got := proxyRequestVideoSeconds(ct, body); got != 12 {
		t.Fatalf("proxyRequestVideoSeconds = %d, want 12", got)
	}
}

func TestPaymentRateKeyTokenPatternRejectsUnsafeKeys(t *testing.T) {
	valid := []string{"order_123-abc.ok", "a"}
	for _, item := range valid {
		if !paymentRateKeyTokenPattern.MatchString(item) {
			t.Fatalf("expected valid token %q", item)
		}
	}
	invalid := []string{"", "a:b", "../etc", "has space", string(bytes.Repeat([]byte("x"), 81))}
	for _, item := range invalid {
		if paymentRateKeyTokenPattern.MatchString(item) {
			t.Fatalf("expected invalid token %q to be rejected", item)
		}
	}
}
