package production

import (
	"strings"
	"testing"
)

func TestScriptDiagnosticsAcceptOneCompleteAnnotatedArray(t *testing.T) {
	const shots = `[{"action":"推门","characters":["甲","乙"]},{"dialogue":"[停] 别走。"}]`
	const fenced = "```json\n" + shots + "\n```"
	for _, raw := range []string{
		"以下是结果：" + shots + "。完毕",
		shots + " 完毕",
		"<think>取材 [1]</think>分镜如下：\n" + fenced,
		"[1] 剧本 " + `{"shots":` + shots + `}`,
	} {
		got, err := ParseScriptWithDiagnostics(raw)
		if err != nil || len(got.Shots) != 2 || got.Shots[0].Action != "推门" || got.Shots[1].Dialogue != "[停] 别走。" {
			t.Fatalf("annotated script %q: %+v, %v", raw, got, err)
		}
	}
	for _, raw := range []string{
		"分镜如下：" + strings.TrimSuffix(shots, "]"),
		"```json\n" + shots,
		"以下是结果：" + `[{"action":"开门","action":"关门"}]`,
		shots + " " + shots,
		shots + " [",
		`{"shots":` + shots + `} []`,
		fenced + "\n" + fenced,
		fenced + "\n" + shots,
		shots + "\n" + fenced,
		`{"cast":[{"action":"推门"}]}`,
	} {
		if got, err := ParseScriptWithDiagnostics(raw); err == nil {
			t.Fatalf("accepted incomplete or ambiguous script %q: %+v", raw, got)
		}
	}
	if got, err := ParseStoryboardSource("以下是结果：" + shots); err == nil && got != nil {
		t.Fatalf("model-only recovery changed direct import: %+v", got)
	}
}

func TestScriptDiagnosticsKeepGoodShotsAndFields(t *testing.T) {
	result, err := ParseScriptWithDiagnostics(`{shots:[{"action":"推门","characters":["甲",3],"durationSeconds":"3秒"},{"scene":"空镜"},{"dialogue":"你好","camera":{},"durationSeconds":"坏值"}],episode:{"synopsis":"回家","hook":true},cast:[{"kind":"character","name":"甲"},{}]}`)
	if err != nil || len(result.Shots) != 2 || result.Shots[0].DurationSeconds != 3 || len(result.Shots[0].Characters) != 1 || result.Shots[1].Dialogue != "你好" || len(result.Cast) != 1 || result.Episode.Synopsis != "回家" {
		t.Fatalf("镜头或可用字段丢失: %#v %v", result, err)
	}
	messages := strings.Join(result.Warnings, "；")
	for _, want := range []string{"第 1 镜", "characters", "第 2 镜", "已跳过", "第 3 镜", "camera", "durationSeconds", "hook", "新增设定"} {
		if !strings.Contains(messages, want) {
			t.Fatalf("缺少诊断 %q: %s", want, messages)
		}
	}
	good, err := ParseScriptWithDiagnostics(`[{"action":"入场"}]`)
	if err != nil || len(good.Shots) != 1 || len(good.Warnings) != 0 {
		t.Fatalf("裸数组: %+v %v", good, err)
	}
	for _, raw := range []string{`[{"action":"入场"}`, `[{"action":"入场","action":"退场"}]`, `{"shots":[{"scene":"仅场景"}]}`, `{"shots":[{"action":"入场"},`} {
		if _, err := ParseScriptWithDiagnostics(raw); err == nil {
			t.Fatalf("不应采用: %s", raw)
		}
	}
}
