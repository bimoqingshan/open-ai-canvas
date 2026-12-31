package migrationguard

import (
	"strings"
	"testing"
)

func TestDecodeLegacyModelIDs(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    []string
		wantErr string
	}{
		{name: "blank", raw: "  \n\t", want: nil},
		{name: "valid", raw: `["old-image", "old-image-v2"]`, want: []string{"old-image", "old-image-v2"}},
		{name: "malformed", raw: `{"legacy":"old-image"}`, wantErr: "解析旧模型 ID 列表失败"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := DecodeLegacyModelIDs(test.raw)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("error = %v, want substring %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("DecodeLegacyModelIDs returned error: %v", err)
			}
			if len(got) != len(test.want) {
				t.Fatalf("IDs = %#v, want %#v", got, test.want)
			}
			for index := range test.want {
				if got[index] != test.want[index] {
					t.Fatalf("IDs = %#v, want %#v", got, test.want)
				}
			}
		})
	}
}
