package app

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"yingce/backend/internal/canvas"
	"yingce/backend/internal/model"
)

var errExternalCanvasUnchanged = errors.New("画布未变化")

type ExternalCLICanvasBatchRequest struct {
	ExpectedRevision *int64                            `json:"expectedRevision"`
	Operations       []ExternalCLICanvasBatchOperation `json:"operations"`
}

type ExternalCLICanvasBatchOperation struct {
	Type         string                              `json:"type"`
	NodeID       string                              `json:"nodeId,omitempty"`
	Node         *ExternalCLICanvasNodeInput         `json:"node,omitempty"`
	Patch        *ExternalCLIUpdateCanvasNodeRequest `json:"patch,omitempty"`
	ConnectionID string                              `json:"connectionId,omitempty"`
	Connection   *ExternalCLICanvasConnectionInput   `json:"connection,omitempty"`
}

type ExternalCLICanvasBatchResult struct {
	CanvasID  string                             `json:"canvasId"`
	Revision  int64                              `json:"revision"`
	NodeCount int                                `json:"nodeCount"`
	EdgeCount int                                `json:"edgeCount"`
	Results   []ExternalCLICanvasOperationResult `json:"results"`
}

type ExternalCLICanvasOperationResult struct {
	Type         string `json:"type"`
	NodeID       string `json:"nodeId,omitempty"`
	ConnectionID string `json:"connectionId,omitempty"`
}

type externalCanvasBatch struct {
	Nodes       []map[string]any `json:"nodes"`
	Connections []map[string]any `json:"connections"`
	media       map[string]map[string]any
	removed     map[string]bool
	now         string
}

func (s *Service) ExternalCLIBatchCanvas(user *model.User, canvasID string, req ExternalCLICanvasBatchRequest) (*ExternalCLICanvasBatchResult, error) {
	if req.ExpectedRevision == nil {
		return nil, NewAppError(http.StatusPreconditionRequired, "缺少 expectedRevision，请先读取画布版本")
	}
	if *req.ExpectedRevision < 0 || *req.ExpectedRevision >= 9007199254740991 {
		return nil, BadAuthRequest("画布版本无效")
	}
	if len(req.Operations) < 1 || len(req.Operations) > 25 {
		return nil, BadAuthRequest("每批须包含 1 至 25 项画布操作")
	}
	var batch externalCanvasBatch
	_, project, err := s.externalCanvasSnapshot(user, canvasID, &batch)
	if err != nil {
		return nil, err
	}
	if *req.ExpectedRevision != project.Revision {
		return nil, externalCanvasConflict("画布版本已变化，请重新读取画布后再提交")
	}

	// 增删会移动切片元素，修改节点时 updateExternalCanvasNode 单独复制对象。
	beforeNodes, beforeEdges := slices.Clone(batch.Nodes), slices.Clone(batch.Connections)
	batch.media = make(map[string]map[string]any)
	batch.removed = make(map[string]bool)
	batch.now = time.Now().UTC().Format(time.RFC3339)
	results := make([]ExternalCLICanvasOperationResult, len(req.Operations))
	for i, op := range req.Operations {
		results[i], err = batch.apply(op)
		if err != nil {
			var appErr *AppError
			if errors.As(err, &appErr) {
				appErr.Message = fmt.Sprintf("第 %d 项操作失败：%s", i+1, appErr.Message)
			}
			return nil, err
		}
	}

	// remove_node 已级联删除这些连线。若批内复用连线 ID，后续应执行创建而非更新。
	if len(batch.removed) > 0 {
		beforeEdges = slices.DeleteFunc(beforeEdges, func(edge map[string]any) bool {
			return batch.removed[stringValue(edge["fromNodeId"])] || batch.removed[stringValue(edge["toNodeId"])]
		})
	}
	summary, err := s.applyExternalCanvasOperations(user.ID, project.ID, batch.media, func() (CanvasOperationsRequest, error) {
		before := map[string]any{"nodes": beforeNodes, "connections": beforeEdges}
		after := map[string]any{"nodes": batch.Nodes, "connections": batch.Connections}
		ops := canvas.DiffCanvasDocuments(before, after)
		if len(ops) == 0 {
			return CanvasOperationsRequest{}, errExternalCanvasUnchanged
		}
		return CanvasOperationsRequest{
			MutationID:          "external-cli-batch:" + newID(),
			BaseRevision:        req.ExpectedRevision,
			RequireBaseRevision: true,
			Operations:          ops,
		}, nil
	})
	if errors.Is(err, errExternalCanvasUnchanged) {
		summary.Revision = project.Revision
	} else if err != nil {
		return nil, err
	}
	return &ExternalCLICanvasBatchResult{
		CanvasID: project.ID, Revision: summary.Revision, NodeCount: len(batch.Nodes),
		EdgeCount: len(batch.Connections), Results: results,
	}, nil
}

func externalCanvasConflict(message string) error {
	err := NewAppError(http.StatusConflict, message)
	err.Reason = "canvas_field_conflict"
	return err
}

func (op ExternalCLICanvasBatchOperation) validate() error {
	var width, height *float64
	switch op.Type {
	case "create_node":
		if op.Node == nil || op.NodeID != "" || op.Patch != nil || op.Connection != nil || op.ConnectionID != "" {
			return BadAuthRequest("create_node 需要且只接受 node")
		}
		if strings.TrimSpace(op.Node.Type) == "" {
			return BadAuthRequest("创建节点必须指定 node.type")
		}
		width, height = op.Node.Width, op.Node.Height
	case "update_node":
		p := op.Patch
		if op.NodeID == "" || p == nil || op.Node != nil || op.Connection != nil || op.ConnectionID != "" {
			return BadAuthRequest("update_node 需要且只接受 nodeId 和 patch")
		}
		if p.Title == nil && p.X == nil && p.Y == nil && p.Width == nil && p.Height == nil && p.ParentID == nil && p.Content == nil && p.Prompt == nil && p.ResourceID == nil && len(p.Metadata) == 0 {
			return BadAuthRequest("patch 至少需要一个修改字段")
		}
		width, height = p.Width, p.Height
	case "delete_node":
		if op.NodeID == "" || op.Node != nil || op.Patch != nil || op.Connection != nil || op.ConnectionID != "" {
			return BadAuthRequest("delete_node 需要且只接受 nodeId")
		}
	case "create_connection":
		if op.Connection == nil || op.Node != nil || op.NodeID != "" || op.Patch != nil || op.ConnectionID != "" {
			return BadAuthRequest("create_connection 需要且只接受 connection")
		}
	case "delete_connection":
		if op.ConnectionID == "" || op.Connection != nil || op.Node != nil || op.NodeID != "" || op.Patch != nil {
			return BadAuthRequest("delete_connection 需要且只接受 connectionId")
		}
	default:
		return BadAuthRequest("不支持的画布操作：" + op.Type)
	}
	if (width != nil && *width <= 0) || (height != nil && *height <= 0) {
		return BadAuthRequest("画布节点宽高必须为正数")
	}
	return nil
}

func (b *externalCanvasBatch) apply(op ExternalCLICanvasBatchOperation) (ExternalCLICanvasOperationResult, error) {
	op.NodeID = strings.TrimSpace(op.NodeID)
	op.ConnectionID = strings.TrimSpace(op.ConnectionID)
	result := ExternalCLICanvasOperationResult{Type: op.Type, NodeID: op.NodeID, ConnectionID: op.ConnectionID}
	if err := op.validate(); err != nil {
		return result, err
	}
	switch op.Type {
	case "create_node":
		node, err := buildExternalCanvasNode(*op.Node, b.Nodes, len(b.Nodes), b.now)
		if err != nil {
			return result, err
		}
		result.NodeID = stringValue(node["id"])
		if canvasHasNodeID(b.Nodes, result.NodeID) {
			return result, externalCanvasConflict("画布节点 ID 已存在：" + result.NodeID)
		}
		b.Nodes = append(b.Nodes, node)
		delete(b.removed, result.NodeID)
		if strings.TrimSpace(op.Node.ResourceID) != "" {
			b.media[result.NodeID] = node
		}
		if from := strings.TrimSpace(op.Node.ConnectFromNodeID); from != "" {
			result.ConnectionID, err = b.connect(ExternalCLICanvasConnectionInput{FromNodeID: from, ToNodeID: result.NodeID})
			return result, err
		}
	case "update_node", "delete_node":
		index := slices.IndexFunc(b.Nodes, func(n map[string]any) bool { return stringValue(n["id"]) == op.NodeID })
		if index < 0 {
			return result, NotFound("画布节点不存在：" + op.NodeID)
		}
		if op.Type == "delete_node" {
			b.removed[op.NodeID] = true
			b.Nodes = slices.Delete(b.Nodes, index, index+1)
			b.Connections = slices.DeleteFunc(b.Connections, func(edge map[string]any) bool {
				return stringValue(edge["fromNodeId"]) == op.NodeID || stringValue(edge["toNodeId"]) == op.NodeID
			})
			delete(b.media, op.NodeID)
			break
		}
		updated, err := updateExternalCanvasNode(b.Nodes[index], *op.Patch, b.now)
		if err != nil {
			return result, err
		}
		b.Nodes[index] = updated
		if op.Patch.ResourceID != nil && strings.TrimSpace(*op.Patch.ResourceID) == "" {
			delete(b.media, op.NodeID)
		} else if op.Patch.ResourceID != nil || b.media[op.NodeID] != nil {
			b.media[op.NodeID] = updated
		}
	case "create_connection":
		id, err := b.connect(*op.Connection)
		result.ConnectionID = id
		return result, err
	case "delete_connection":
		index := slices.IndexFunc(b.Connections, func(edge map[string]any) bool { return stringValue(edge["id"]) == op.ConnectionID })
		if index < 0 {
			return result, NotFound("画布连线不存在：" + op.ConnectionID)
		}
		b.Connections = slices.Delete(b.Connections, index, index+1)
	}
	return result, nil
}

func (b *externalCanvasBatch) connect(input ExternalCLICanvasConnectionInput) (string, error) {
	edge, err := buildExternalCanvasConnection(input)
	if err != nil {
		return "", err
	}
	id := stringValue(edge["id"])
	for _, existing := range b.Connections {
		existingID := stringValue(existing["id"])
		same := existing["fromNodeId"] == edge["fromNodeId"] && existing["toNodeId"] == edge["toNodeId"] && existing["relation"] == edge["relation"]
		if same && (strings.TrimSpace(input.ID) == "" || existingID == id) {
			return existingID, nil
		}
		if existingID == id {
			return "", externalCanvasConflict("画布连线 ID 已存在：" + id)
		}
	}
	for _, key := range []string{"fromNodeId", "toNodeId"} {
		nodeID := stringValue(edge[key])
		if !canvasHasNodeID(b.Nodes, nodeID) {
			return "", NotFound("连线端点节点不存在：" + nodeID)
		}
	}
	b.Connections = append(b.Connections, edge)
	return id, nil
}
