package app

import (
	"strings"
	"testing"

	"yingce/backend/internal/canvas/capability"
)

func TestCloudAgentVideoFrameToolSchema(t *testing.T) {
	req := CloudAgentRequest{PermissionMode: "auto", ContextScope: []string{"canvas"}}
	found := false
	for _, tool := range cloudAgentTools(req) {
		function := tool["function"].(map[string]any)
		if function["name"] != "generate_media" {
			continue
		}
		found = true
		properties := function["parameters"].(map[string]any)["properties"].(map[string]any)
		for _, key := range []string{"videoStartFrameNodeId", "videoEndFrameNodeId"} {
			if properties[key].(map[string]any)["type"] != "string" {
				t.Fatalf("生成工具未暴露 %s", key)
			}
		}
	}
	if !found {
		t.Fatal("缺少生成工具")
	}
}

func TestCloudAgentVideoFrameGenerationValidation(t *testing.T) {
	refs := map[string]any{
		"referenceImages": []map[string]any{{"id": "first"}, {"id": "last"}, {"id": "extra"}},
		"referenceVideos": []map[string]any{{"id": "clip"}},
	}
	base := cloudAgentMediaArgs{Mode: "video", ChannelID: "channel", ChannelModelKey: "video", ReferenceNodeIDs: []string{"last", "first"}, VideoStartFrameNodeID: "first", VideoEndFrameNodeID: "last"}
	for _, test := range []struct {
		name string
		edit func(*cloudAgentMediaArgs)
		fail bool
	}{
		{"明确首尾帧", func(*cloudAgentMediaArgs) {}, false},
		{"仅首帧", func(a *cloudAgentMediaArgs) { a.VideoEndFrameNodeID = ""; a.ReferenceNodeIDs = []string{"first"} }, false},
		{"仅尾帧", func(a *cloudAgentMediaArgs) { a.VideoStartFrameNodeID = ""; a.ReferenceNodeIDs = []string{"last"} }, false},
		{"普通参考", func(a *cloudAgentMediaArgs) {
			a.VideoStartFrameNodeID, a.VideoEndFrameNodeID = "", ""
			a.ReferenceNodeIDs = []string{"last", "first", "clip"}
		}, false},
		{"混入多余视频", func(a *cloudAgentMediaArgs) { a.ReferenceNodeIDs = []string{"last", "first", "clip"} }, true},
		{"混入多余图片", func(a *cloudAgentMediaArgs) { a.ReferenceNodeIDs = []string{"last", "first", "extra"} }, true},
		{"混入临时参考图", func(a *cloudAgentMediaArgs) { a.ReferenceTransientIDs = []string{"tmp-1"} }, true},
		{"缺失节点", func(a *cloudAgentMediaArgs) { a.VideoStartFrameNodeID = "missing" }, true},
		{"非图片", func(a *cloudAgentMediaArgs) {
			a.VideoStartFrameNodeID = "clip"
			a.ReferenceNodeIDs = []string{"last", "clip"}
		}, true},
		{"未选为参考", func(a *cloudAgentMediaArgs) { a.ReferenceNodeIDs = []string{"last"} }, true},
		{"非视频模式", func(a *cloudAgentMediaArgs) { a.Mode = "image" }, true},
		{"同一节点", func(a *cloudAgentMediaArgs) { a.VideoEndFrameNodeID = "first"; a.ReferenceNodeIDs = []string{"first"} }, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			a := base
			test.edit(&a)
			_, err := cloudAgentGenerationSpec(a, refs, nil)
			if (err != nil) != test.fail {
				t.Fatalf("参数校验结果不符合预期：%v", err)
			}
		})
	}
}

func TestCloudAgentVideoFrameCanvasEditing(t *testing.T) {
	for _, test := range []struct {
		name, kind, frame string
		connected, fail   bool
	}{
		{"设置首尾帧", "video", "first", true, false},
		{"同一张首尾帧", "video", "last", true, true},
		{"取消选择", "video", "", false, false},
		{"未连接", "video", "first", false, true},
		{"不存在", "video", "missing", true, true},
		{"非图片", "video", "text", true, true},
		{"禁止图片节点设置帧", "image", "first", true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			nodes := []map[string]any{
				{"id": "first", "type": "image", "metadata": map[string]any{}},
				{"id": "last", "type": "image", "metadata": map[string]any{}},
				{"id": "text", "type": "text", "metadata": map[string]any{}},
				{"id": "target", "type": test.kind, "metadata": map[string]any{}},
			}
			edges := []map[string]any{{"id": "last-edge", "fromNodeId": "last", "toNodeId": "target"}}
			if test.connected {
				edges = append(edges, map[string]any{"id": "first-edge", "fromNodeId": test.frame, "toNodeId": "target"})
			}
			doc := map[string]any{"nodes": nodes, "connections": edges}
			patch := map[string]any{"videoStartFrameNodeId": test.frame, "videoEndFrameNodeId": "last"}
			_, err := applyCloudAgentCanvasPlan(doc, []agentCanvasOp{{Type: "update_node", ID: "target", Patch: patch}})
			if (err != nil) != test.fail {
				t.Fatalf("编辑结果不符合预期：%v", err)
			}
			if err != nil {
				return
			}
			metadata := nodes[3]["metadata"].(map[string]any)
			descriptor, _ := cloudAgentNodeCapabilityForType(test.kind)
			projected, err := cloudAgentProjectNodeFields(nodes[3], metadata, descriptor, descriptor.DetailFields, 1000, true, 0)
			if err != nil || projected["videoStartFrameNodeId"] != test.frame || projected["videoEndFrameNodeId"] != "last" {
				t.Fatalf("帧选择未保存或未返回给 Agent：%v %v", projected, err)
			}
		})
	}
	for _, kind := range []string{"text", "image", "audio"} {
		descriptor, _ := capability.BuiltinRegistry().Resolve(kind)
		if err := descriptor.ValidatePatch(map[string]any{"videoEndFrameNodeId": "last"}); err == nil {
			t.Fatalf("%s 不应接受视频帧参数", kind)
		}
	}
}

func TestCloudAgentMediaBatchVideoFrameFiltering(t *testing.T) {
	makeDoc := func(meta map[string]any) map[string]any {
		targetMeta := map[string]any{"status": "idle"}
		for key, value := range meta {
			targetMeta[key] = value
		}
		return map[string]any{
			"nodes": []any{
				map[string]any{"id": "extra-img", "type": "image", "metadata": map[string]any{}},
				map[string]any{"id": "first", "type": "image", "metadata": map[string]any{}},
				map[string]any{"id": "last", "type": "image", "metadata": map[string]any{}},
				map[string]any{"id": "clip", "type": "video", "metadata": map[string]any{}},
				map[string]any{"id": "voice", "type": "audio", "metadata": map[string]any{}},
				map[string]any{"id": "target", "type": "video", "metadata": targetMeta},
			},
			"connections": []any{
				map[string]any{"id": "e1", "fromNodeId": "extra-img", "toNodeId": "target"},
				map[string]any{"id": "e2", "fromNodeId": "first", "toNodeId": "target"},
				map[string]any{"id": "e3", "fromNodeId": "last", "toNodeId": "target"},
				map[string]any{"id": "e4", "fromNodeId": "clip", "toNodeId": "target"},
				map[string]any{"id": "e5", "fromNodeId": "voice", "toNodeId": "target"},
			},
		}
	}
	batchArgs := cloudAgentMediaBatchArgs{
		Mode: "video",
		Items: []struct {
			NodeID      string                      `json:"nodeId"`
			Prompt      string                      `json:"prompt"`
			Duration    int                         `json:"durationSeconds"`
			VideoTarget *cloudAgentDramaVideoTarget `json:"videoTarget,omitempty"`
		}{{NodeID: "target", Prompt: "镜头过渡"}},
	}

	t.Run("explicit frames filter extra media", func(t *testing.T) {
		got, err := cloudAgentMediaBatchItemArgs(makeDoc(map[string]any{
			"videoReferenceMode":    "frames",
			"videoStartFrameNodeId": "first",
			"videoEndFrameNodeId":   "last",
		}), batchArgs, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got.VideoStartFrameNodeID != "first" || got.VideoEndFrameNodeID != "last" || len(got.ReferenceNodeIDs) != 2 || got.ReferenceNodeIDs[0] != "first" || got.ReferenceNodeIDs[1] != "last" {
			t.Fatalf("unexpected filtered args: %+v", got)
		}
	})

	t.Run("implicit frames filter extra media", func(t *testing.T) {
		got, err := cloudAgentMediaBatchItemArgs(makeDoc(map[string]any{
			"videoStartFrameNodeId": "first",
		}), batchArgs, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got.VideoStartFrameNodeID != "first" || got.VideoEndFrameNodeID != "" || len(got.ReferenceNodeIDs) != 1 || got.ReferenceNodeIDs[0] != "first" {
			t.Fatalf("unexpected filtered args: %+v", got)
		}
	})

	t.Run("all mode drops frame ids and keeps all refs", func(t *testing.T) {
		got, err := cloudAgentMediaBatchItemArgs(makeDoc(map[string]any{
			"videoReferenceMode":    "all",
			"videoStartFrameNodeId": "first",
			"videoEndFrameNodeId":   "last",
		}), batchArgs, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got.VideoStartFrameNodeID != "" || got.VideoEndFrameNodeID != "" || len(got.ReferenceNodeIDs) != 5 {
			t.Fatalf("unexpected all mode args: %+v", got)
		}
	})

	t.Run("text mode clears all refs and frame ids", func(t *testing.T) {
		got, err := cloudAgentMediaBatchItemArgs(makeDoc(map[string]any{
			"videoReferenceMode":    "text",
			"videoStartFrameNodeId": "first",
		}), batchArgs, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got.VideoStartFrameNodeID != "" || got.VideoEndFrameNodeID != "" || len(got.ReferenceNodeIDs) != 0 {
			t.Fatalf("unexpected text mode args: %+v", got)
		}
	})

	t.Run("missing start frame in explicit frames mode fails", func(t *testing.T) {
		if _, err := cloudAgentMediaBatchItemArgs(makeDoc(map[string]any{"videoReferenceMode": "frames", "videoEndFrameNodeId": "last"}), batchArgs, 0); err == nil || !strings.Contains(err.Error(), "缺少首帧") {
			t.Fatalf("expected missing start frame error, got: %v", err)
		}
	})

	t.Run("disconnected or duplicate frame fails", func(t *testing.T) {
		if _, err := cloudAgentMediaBatchItemArgs(makeDoc(map[string]any{"videoReferenceMode": "frames", "videoStartFrameNodeId": "missing"}), batchArgs, 0); err == nil || !strings.Contains(err.Error(), "已断开") {
			t.Fatalf("expected disconnected frame error, got: %v", err)
		}
		if _, err := cloudAgentMediaBatchItemArgs(makeDoc(map[string]any{"videoReferenceMode": "frames", "videoStartFrameNodeId": "first", "videoEndFrameNodeId": "first"}), batchArgs, 0); err == nil || !strings.Contains(err.Error(), "同一张") {
			t.Fatalf("expected duplicate frame error, got: %v", err)
		}
	})
}
