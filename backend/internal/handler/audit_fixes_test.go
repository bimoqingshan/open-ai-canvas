package handler

import (
	"testing"
)

func TestInspectProxyJSONParamsSinglePassMetadata(t *testing.T) {
	body := []byte(`{"model":"veo-3","seconds":12,"messages":[{"role":"user","content":"data:image/png;base64,AAAA"}]}`)
	meta, err := inspectProxyJSONParams("application/json", body)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !meta.parsed {
		t.Fatal("expected parsed=true")
	}
	if meta.model != "veo-3" {
		t.Fatalf("expected model=veo-3, got %q", meta.model)
	}
	if meta.videoSeconds != 12 {
		t.Fatalf("expected videoSeconds=12, got %d", meta.videoSeconds)
	}

	// Conflicting aliases must still be rejected.
	if _, err := inspectProxyJSONParams("application/json", []byte(`{"model":"veo-3","seconds":5,"duration":10}`)); err == nil {
		t.Fatal("expected conflict error for mismatched seconds and duration")
	}
}
