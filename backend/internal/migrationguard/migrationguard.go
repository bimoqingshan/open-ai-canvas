package migrationguard

import (
	"encoding/json"
	"fmt"
	"strings"
)

// DecodeLegacyModelIDs parses the compatibility mapping kept on a logical model.
// A malformed mapping must stop a directory refresh instead of being rewritten as
// an empty list and silently losing the existing compatibility IDs.
func DecodeLegacyModelIDs(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var ids []string
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return nil, fmt.Errorf("解析旧模型 ID 列表失败：%w", err)
	}
	return ids, nil
}
