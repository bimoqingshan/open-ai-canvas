package model

import "testing"

func TestDecodeSKUSelectorRejectsInvalidAndPartialMaps(t *testing.T) {
	for _, raw := range []string{`{"quality":"2k"`, `{"quality":"2k","seconds":3}`, `["image"]`} {
		if selector, err := DecodeSKUSelector(raw); err == nil || selector != nil {
			t.Fatalf("DecodeSKUSelector(%q) = %v, %v", raw, selector, err)
		}
	}
	for _, raw := range []string{"", "  ", "null", "{}"} {
		selector, err := DecodeSKUSelector(raw)
		if err != nil || selector == nil || len(selector) != 0 {
			t.Fatalf("legacy selector %q = %v, %v", raw, selector, err)
		}
	}
}
