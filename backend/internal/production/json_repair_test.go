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

func TestParsePlanSelectsOnlyUnambiguousModelOutput(t *testing.T) {
	batch := []Chapter{{Index: 1, Title: "渡口", Text: "渡船离岸。"}}
	fence := func(body string) string { return "```json\n" + body + "\n```" }
	plan := fence(`{"episodes":[{"title":"启程","chapters":[1]}]}`)
	sample := "示例：\n" + fence(`{"example":true}`)
	other := fence(`{"episodes":[{"title":"草稿","chapters":[1]}]}`)
	for _, raw := range []string{
		sample + "\n正式输出：\n" + plan,
		"<think>先整理</think>\n" + plan + "\n格式示例：\n" + other,
		"Example:\n" + other + "\n正式输出：\n" + fence(`{episodes:[{"title":"启程","chapters":[1],}],}`),
	} {
		got, err := ParsePlan(raw, batch)
		if err != nil || len(got) != 1 || got[0].Title != "启程" || len(got[0].Chapters) != 1 || got[0].Chapters[0] != 1 {
			t.Fatalf("wrong episode selection: %+v, %v", got, err)
		}
	}
	for name, raw := range map[string]string{
		"two plans":             other + "\n正式输出：\n" + plan,
		"no formal output":      sample + "\n示例：\n" + other,
		"unmarked object":       fence(`{"notes":true}`) + "\n" + plan,
		"truncated plan":        sample + "\n" + fence(`{"episodes":[{"title":"启程","chapters":[1]}`),
		"duplicate key":         sample + "\n" + fence(`{"episodes":[{"title":"旧","title":"新","chapters":[1]}]}`),
		"unclosed final fence":  "示例：\n" + other + "\n```json\n" + `{"episodes":[`,
		"unfenced extra object": sample + "\n" + plan + "\n" + `{"episodes":[]}`,
		"wrong chapter":         sample + "\n" + fence(`{"episodes":[{"title":"未知","chapters":[9]}]}`),
	} {
		if got, err := ParsePlan(raw, batch); err == nil {
			t.Errorf("%s: accepted %+v", name, got)
		}
	}
	if _, err := ExtractJSONObject(sample + "\n" + plan); err == nil {
		t.Fatal("multi-block selection must be specific to episode planning")
	}
	if _, err := ParseScript(sample + "\n" + fence(`{"shots":[{"action":"启程"}]}`)); err == nil {
		t.Fatal("multi-block script should still be rejected")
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
