package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"yingce/backend/internal/model"
)

func requireExternalCanvasError(t *testing.T, err error, status int) {
	t.Helper()
	var appErr *AppError
	if !errors.As(err, &appErr) || appErr.Status != status {
		t.Fatalf("got %v, want status %d", err, status)
	}
	if status == http.StatusConflict && (appErr.Reason != "canvas_field_conflict" || appErr.Retryable) {
		t.Fatalf("unexpected conflict: %+v", appErr)
	}
}

func TestExternalCLIReadCanvasProjections(t *testing.T) {
	svc, _, _, _ := creationTestService(t)
	user := &model.User{ID: "user"}
	body := strings.Repeat("正文", 160) + "只在完整内容中出现"
	req := ExternalCLICreateCanvasRequest{Title: "摘要测试"}
	for i := range 121 {
		req.Nodes = append(req.Nodes, ExternalCLICanvasNodeInput{ID: fmt.Sprintf("n%d", i), Type: "text", Content: body})
	}
	for i := range 201 {
		req.Connections = append(req.Connections, ExternalCLICanvasConnectionInput{
			ID: fmt.Sprintf("e%d", i), FromNodeID: fmt.Sprintf("n%d", i/100), ToNodeID: fmt.Sprintf("n%d", 3+i%100),
		})
	}
	created, err := svc.ExternalCLICreateCanvas(user, req)
	if err != nil {
		t.Fatal(err)
	}
	id := created.CanvasID
	brief, err := svc.ExternalCLIReadCanvas(user, id, "summary", "")
	if err != nil {
		t.Fatal(err)
	}
	if brief.Mode != "summary" || brief.Revision != created.Revision || brief.NodeCount != 121 || brief.EdgeCount != 201 ||
		len(brief.Nodes) != 120 || len(brief.Connections) != 200 || !brief.TruncatedNodes || !brief.TruncatedConnections {
		t.Fatalf("unexpected summary counts: %d / %d", brief.NodeCount, brief.EdgeCount)
	}
	raw, err := json.Marshal(brief)
	if err != nil || bytes.Contains(raw, []byte(`"payload"`)) || bytes.Contains(raw, []byte("只在完整内容中出现")) || brief.Nodes[0]["content"] != strings.Repeat("正文", 120)+"..." {
		t.Fatalf("summary exposed full content or did not truncate: %v", err)
	}
	single, err := svc.ExternalCLIReadCanvas(user, id, "", "n120")
	if err != nil || single.Mode != "node" || single.Payload != nil || single.ExternalCLICanvasOverview != nil || !bytes.Contains(single.Node, []byte(body)) {
		t.Fatalf("single node outside summary: %v", err)
	}
	full, err := svc.ExternalCLIReadCanvas(user, id, "full", "")
	if err != nil || full.Revision != created.Revision || !bytes.Equal(full.Payload, created.CanvasDetail.Payload) {
		t.Fatalf("full payload changed: %v", err)
	}
	_, err = svc.ExternalCLIReadCanvas(user, id, "summary", "n1")
	requireExternalCanvasError(t, err, http.StatusBadRequest)
	_, err = svc.ExternalCLIReadCanvas(user, id, "other", "")
	requireExternalCanvasError(t, err, http.StatusBadRequest)
	_, err = svc.ExternalCLIReadCanvas(user, id, "", "missing")
	requireExternalCanvasError(t, err, http.StatusNotFound)
	_, err = svc.ExternalCLIReadCanvas(&model.User{ID: "other"}, id, "", "n0")
	requireExternalCanvasError(t, err, http.StatusNotFound)
}

func TestExternalCLIBatchCanvasOneCommit(t *testing.T) {
	svc, db, _, _ := creationTestService(t)
	user := &model.User{ID: "user"}
	created, err := svc.ExternalCLICreateCanvas(user, ExternalCLICreateCanvasRequest{
		Title: "分镜", Nodes: []ExternalCLICanvasNodeInput{{ID: "a", Type: "text"}, {ID: "b", Type: "text"}, {ID: "c", Type: "text"}},
		Connections: []ExternalCLICanvasConnectionInput{
			{ID: "ab", FromNodeID: "a", ToNodeID: "b"}, {ID: "bc", FromNodeID: "b", ToNodeID: "c"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	id, edited := created.CanvasID, "修改后"
	req := ExternalCLICanvasBatchRequest{
		ExpectedRevision: &created.Revision,
		Operations: []ExternalCLICanvasBatchOperation{
			{Type: "delete_connection", ConnectionID: "ab"},
			{Type: "delete_node", NodeID: "c"},
			{Type: "create_node", Node: &ExternalCLICanvasNodeInput{ID: "d", Type: "text", ConnectFromNodeID: "a"}},
			{Type: "update_node", NodeID: "d", Patch: &ExternalCLIUpdateCanvasNodeRequest{Content: &edited}},
			{Type: "create_connection", Connection: &ExternalCLICanvasConnectionInput{ID: "db", FromNodeID: "d", ToNodeID: "b"}},
		},
	}
	result, err := svc.ExternalCLIBatchCanvas(user, id, req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Revision != created.Revision+1 || result.NodeCount != 3 || result.EdgeCount != 2 || len(result.Results) != 5 ||
		result.Results[2].NodeID != "d" || result.Results[2].ConnectionID == "" || result.Results[4].ConnectionID != "db" {
		t.Fatalf("batch result = %+v", result)
	}
	brief, err := svc.ExternalCLIReadCanvas(user, id, "summary", "")
	if err != nil || brief.Revision != result.Revision || brief.NodeCount != 3 || brief.EdgeCount != 2 || brief.Nodes[2]["content"] != edited {
		t.Fatalf("stored batch = %+v, %v", brief, err)
	}
	_, err = svc.ExternalCLIBatchCanvas(user, id, req)
	requireExternalCanvasError(t, err, http.StatusConflict)
	// 另一个写入者在批次读取之后改了无关字段，持锁后也必须拒绝旧版本。
	_, err = svc.ApplyUserCanvasOperations(user.ID, id, CanvasOperationsRequest{
		MutationID: "strict-stale", BaseRevision: &created.Revision, RequireBaseRevision: true,
		Operations: []CanvasOperation{{Type: "create_node", Node: json.RawMessage(`{"id":"late","type":"text"}`)}},
	})
	requireExternalCanvasError(t, err, http.StatusConflict)
	var receipts int64
	if err := db.Model(&model.CanvasMutationReceipt{}).Where("canvas_id = ?", id).Count(&receipts).Error; err != nil || receipts != 2 {
		t.Fatalf("want one create and one batch receipt, got %d: %v", receipts, err)
	}
}

func TestExternalCLIBatchCanvasReusesCascadedConnectionID(t *testing.T) {
	svc, _, _, _ := creationTestService(t)
	user := &model.User{ID: "user"}
	created, err := svc.ExternalCLICreateCanvas(user, ExternalCLICreateCanvasRequest{
		Nodes:       []ExternalCLICanvasNodeInput{{ID: "a"}, {ID: "b"}, {ID: "c"}},
		Connections: []ExternalCLICanvasConnectionInput{{ID: "edge", FromNodeID: "a", ToNodeID: "b"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := svc.ExternalCLIBatchCanvas(user, created.CanvasID, ExternalCLICanvasBatchRequest{
		ExpectedRevision: &created.Revision,
		Operations: []ExternalCLICanvasBatchOperation{
			{Type: "delete_node", NodeID: "a"},
			{Type: "create_connection", Connection: &ExternalCLICanvasConnectionInput{ID: "edge", FromNodeID: "b", ToNodeID: "c"}},
			{Type: "create_connection", Connection: &ExternalCLICanvasConnectionInput{FromNodeID: "b", ToNodeID: "c"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.EdgeCount != 1 || result.Results[2].ConnectionID != "edge" {
		t.Fatalf("repeating the connection must return the same ID: %+v", result)
	}
	got, err := svc.ExternalCLIReadCanvas(user, created.CanvasID, "summary", "")
	if err != nil || len(got.Connections) != 1 || !bytes.Contains(got.Connections[0], []byte(`"toNodeId":"c"`)) {
		t.Fatalf("expected only b → c, got %+v, %v", got, err)
	}
}

func TestExternalCLIBatchCanvasValidationAndRollback(t *testing.T) {
	svc, _, _, _ := creationTestService(t)
	user := &model.User{ID: "user"}
	created, err := svc.ExternalCLICreateCanvas(user, ExternalCLICreateCanvasRequest{Title: "空白画布"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.CanvasID
	add := ExternalCLICanvasBatchOperation{Type: "create_node", Node: &ExternalCLICanvasNodeInput{ID: "a", Type: "text"}}
	batch := ExternalCLICanvasBatchRequest{Operations: []ExternalCLICanvasBatchOperation{add}}
	_, err = svc.ExternalCLIBatchCanvas(user, id, batch)
	requireExternalCanvasError(t, err, http.StatusPreconditionRequired)
	batch.ExpectedRevision = &created.Revision
	_, err = svc.ExternalCLIBatchCanvas(&model.User{ID: "other"}, id, batch)
	requireExternalCanvasError(t, err, http.StatusNotFound)
	for _, tc := range []struct {
		ops    []ExternalCLICanvasBatchOperation
		status int
	}{
		{nil, 400},
		{make([]ExternalCLICanvasBatchOperation, 26), 400},
		{[]ExternalCLICanvasBatchOperation{add, add}, 409},
		{[]ExternalCLICanvasBatchOperation{add, {Type: "update_node", NodeID: "a", Patch: &ExternalCLIUpdateCanvasNodeRequest{}}}, 400},
		{[]ExternalCLICanvasBatchOperation{add, {Type: "delete_node", NodeID: "a", ConnectionID: "extra"}}, 400},
		{[]ExternalCLICanvasBatchOperation{add, {Type: "create_connection", Connection: &ExternalCLICanvasConnectionInput{FromNodeID: "a", ToNodeID: "missing"}}}, 404},
	} {
		batch.Operations = tc.ops
		_, err := svc.ExternalCLIBatchCanvas(user, id, batch)
		requireExternalCanvasError(t, err, tc.status)
	}
	got, err := svc.ExternalCLIReadCanvas(user, id, "summary", "")
	if err != nil || got.Revision != created.Revision || got.NodeCount != 0 || got.EdgeCount != 0 {
		t.Fatalf("failed batch had side effects: %+v, %v", got, err)
	}
}

func TestExternalCLIBatchCanvasMediaSurvivesLaterPatch(t *testing.T) {
	svc, db, _, _ := creationTestService(t)
	user := &model.User{ID: "user"}
	if err := db.Create(&model.Resource{
		ID: "res1", UserID: user.ID, Kind: "image", MimeType: "image/png", Status: model.ResourceStatusReady,
		Provider: "local", ObjectKey: "u/a.png", Width: 640, Height: 400, Size: 512,
	}).Error; err != nil {
		t.Fatal(err)
	}
	created, err := svc.ExternalCLICreateCanvas(user, ExternalCLICreateCanvasRequest{Title: "媒体绑定"})
	if err != nil {
		t.Fatal(err)
	}
	title := "已改名"
	_, err = svc.ExternalCLIBatchCanvas(user, created.CanvasID, ExternalCLICanvasBatchRequest{
		ExpectedRevision: &created.Revision,
		Operations: []ExternalCLICanvasBatchOperation{
			{Type: "create_node", Node: &ExternalCLICanvasNodeInput{ID: "image", Type: "image", ResourceID: "res1", Prompt: "山涧"}},
			{Type: "update_node", NodeID: "image", Patch: &ExternalCLIUpdateCanvasNodeRequest{Title: &title}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	detail, err := svc.ExternalCLIReadCanvas(user, created.CanvasID, "", "image")
	if err != nil {
		t.Fatal(err)
	}
	var node struct {
		Title    string         `json:"title"`
		Metadata map[string]any `json:"metadata"`
	}
	if err := json.Unmarshal(detail.Node, &node); err != nil || node.Title != title || node.Metadata["storageKey"] != "resource:res1" || stringValue(node.Metadata["assetId"]) == "" {
		t.Fatalf("media binding lost after update: %+v, %v", node, err)
	}
	brief, err := svc.ExternalCLIReadCanvas(user, created.CanvasID, "summary", "")
	if err != nil || len(brief.Nodes) != 1 || brief.Nodes[0]["resourceId"] != "res1" || brief.Nodes[0]["content"] != "山涧" {
		t.Fatalf("expected resource ID and input prompt: %+v, %v", brief, err)
	}
}
