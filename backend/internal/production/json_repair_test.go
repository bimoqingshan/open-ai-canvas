package production

import (
	"encoding/json"
	"testing"
)

func TestExtractAndRepairJSONHandlesCommonLLMFaults(t *testing.T) {
	cases := []struct {
		name  string
		input string
		check func(t *testing.T, obj map[string]any)
	}{
		{
			name:  "think block and prose with stray brace",
			input: "<think>先分析一下角色 {主角}</think>\n好的，这是分镜：\n```json\n{\"shots\":[{\"scene\":\"客厅\",\"dialogue\":\"你好\",}],}\n```\n说明：{完}",
			check: func(t *testing.T, obj map[string]any) {
				shots, ok := obj["shots"].([]any)
				if !ok || len(shots) != 1 {
					t.Fatalf("unexpected shots: %#v", obj)
				}
			},
		},
		{
			name:  "unescaped newline and comments and single quotes",
			input: "{\n  // 主角\n  'logline': '一段\n跨行卖点',\n  characters: [{'name': '林晚', 'appearance': '黑衣'}]\n}",
			check: func(t *testing.T, obj map[string]any) {
				if obj["logline"] != "一段\n跨行卖点" {
					t.Fatalf("logline = %#v", obj["logline"])
				}
				chars, _ := obj["characters"].([]any)
				if len(chars) != 1 {
					t.Fatalf("characters = %#v", obj["characters"])
				}
			},
		},
		{
			name:  "missing comma between objects",
			input: `{"shots":[{"scene":"A","action":"走"}{"scene":"B","action":"跑"}]}`,
			check: func(t *testing.T, obj map[string]any) {
				shots, _ := obj["shots"].([]any)
				if len(shots) != 2 {
					t.Fatalf("shots = %#v", shots)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ExtractJSONObject(tc.input)
			if err != nil {
				t.Fatalf("expected repair success for %s", tc.name)
			}
			var decoded map[string]any
			if err := json.Unmarshal([]byte(got), &decoded); err != nil {
				t.Fatalf("repaired json invalid: %v\n%s", err, got)
			}
			tc.check(t, decoded)
		})
	}
}

func TestParseScriptRepairPreservesContentAndValidation(t *testing.T) {
	shots, err := ParseScript("{shots：[{'scene':'甲','action':'起身'}{'scene':'乙'，'action':'推门',}],}")
	if err != nil || len(shots) != 2 || shots[0].Action != "起身" || shots[1].Action != "推门" {
		t.Fatalf("%+v %v", shots, err)
	}
	for _, bad := range []string{
		`{"shots":[{"action":"走"},{"action":"未写完`,
		`{"shots":[{"action":"走"}`,
		`{"shots":[{"action":"走", "action":"跑",}]}`,
		`{"shots":[{"action":"走"}]} {"shots":[{"action":"跑"}]}`,
		`{shots:[],}`,
	} {
		if shots, err := ParseScript(bad); err == nil {
			t.Fatalf("accepted incomplete or ambiguous script: %s => %+v", bad, shots)
		}
	}
	const dialogue = "<think>保留</think>"
	if got, err := ExtractJSONObject(`{"dialogue":"<think>保留</think>"}`); err != nil || got != `{"dialogue":"`+dialogue+`"}` {
		t.Fatalf("changed dialogue: %q %v", got, err)
	}
	if imported, err := ParseStoryboardSource(`{shots:[{"action":"走"}],}`); imported != nil || err != nil {
		t.Fatalf("unexpected direct import: %+v %v", imported, err)
	}
}
