package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"yingce/backend/internal/canvas"
	"yingce/backend/internal/model"
)

type ExternalCLICanvasNodeInput struct {
	ID                string         `json:"id,omitempty"`
	Type              string         `json:"type"`
	Title             string         `json:"title,omitempty"`
	X                 *float64       `json:"x,omitempty"`
	Y                 *float64       `json:"y,omitempty"`
	Width             *float64       `json:"width,omitempty"`
	Height            *float64       `json:"height,omitempty"`
	ParentID          string         `json:"parentId,omitempty"`
	Content           string         `json:"content,omitempty"`
	Prompt            string         `json:"prompt,omitempty"`
	ResourceID        string         `json:"resourceId,omitempty"`
	Metadata          map[string]any `json:"metadata,omitempty"`
	ConnectFromNodeID string         `json:"connectFromNodeId,omitempty"`
}

type ExternalCLICanvasConnectionInput struct {
	ID         string `json:"id,omitempty"`
	FromNodeID string `json:"fromNodeId"`
	ToNodeID   string `json:"toNodeId"`
	Relation   string `json:"relation,omitempty"`
}

type ExternalCLICreateCanvasRequest struct {
	ID          string                             `json:"id,omitempty"`
	Title       string                             `json:"title"`
	Nodes       []ExternalCLICanvasNodeInput       `json:"nodes,omitempty"`
	Connections []ExternalCLICanvasConnectionInput `json:"connections,omitempty"`
}

type ExternalCLIUpdateCanvasNodeRequest struct {
	Title      *string        `json:"title,omitempty"`
	X          *float64       `json:"x,omitempty"`
	Y          *float64       `json:"y,omitempty"`
	Width      *float64       `json:"width,omitempty"`
	Height     *float64       `json:"height,omitempty"`
	ParentID   *string        `json:"parentId,omitempty"`
	Content    *string        `json:"content,omitempty"`
	Prompt     *string        `json:"prompt,omitempty"`
	ResourceID *string        `json:"resourceId,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty"`
}

type ExternalCLICanvasMutationResult struct {
	CanvasID     string                   `json:"canvasId"`
	Revision     int64                    `json:"revision"`
	Node         map[string]any           `json:"node,omitempty"`
	Connection   map[string]any           `json:"connection,omitempty"`
	NodeCount    int                      `json:"nodeCount,omitempty"`
	EdgeCount    int                      `json:"edgeCount,omitempty"`
	DeletedID    string                   `json:"deletedId,omitempty"`
	CanvasTitle  string                   `json:"title,omitempty"`
	CanvasDetail *ExternalCLICanvasDetail `json:"canvas,omitempty"`
}

type ExternalCLICreateDramaRequest struct {
	Name               string              `json:"name"`
	SourceText         string              `json:"sourceText,omitempty"`
	Chapters           []DramaChapterInput `json:"chapters,omitempty"`
	SourceFormat       string              `json:"sourceFormat,omitempty"`
	EpisodeMode        string              `json:"episodeMode,omitempty"`
	BudgetMicrocredits *int64              `json:"budgetMicrocredits,omitempty"`
	Start              *bool               `json:"start,omitempty"`
	Settings           *DramaSettings      `json:"settings,omitempty"`
}

// 集号随剧集增删而变化，只有只读查询可在精确 ID 未命中时按集号查找。
func (s *Service) ExternalCLIDramaEpisodeDetail(userID, projectID, ref string) (DramaEpisodeDetail, error) {
	ref = strings.TrimSpace(ref)
	number, err := strconv.Atoi(ref)
	if ref == "" || (err == nil && number < 1) {
		return DramaEpisodeDetail{}, BadAuthRequest("请提供剧集 ID 或从 1 开始的集号")
	}
	if err != nil {
		number = 0
	}
	detail, err := s.dramaEpisodeDetail(userID, projectID, ref, number)
	return detail, dramaLookupError(err)
}

func (s *Service) ExternalCLIDramaCasts(userID, projectID, kind string) ([]model.DramaCast, error) {
	kind = strings.TrimSpace(kind)
	if kind != "" && !validDramaCastKind(kind) {
		return nil, BadAuthRequest("设定类型必须为 character、scene 或 prop")
	}
	casts, err := s.DramaCasts(userID, projectID)
	if err != nil || kind == "" {
		return casts, err
	}
	return slices.DeleteFunc(casts, func(cast model.DramaCast) bool { return cast.Kind != kind }), nil
}

func (s *Service) ExternalCLICreateCanvas(user *model.User, req ExternalCLICreateCanvasRequest) (*ExternalCLICanvasMutationResult, error) {
	if user == nil {
		return nil, Unauthorized("请先登录")
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "未命名画布"
	}
	canvasID := strings.TrimSpace(req.ID)
	if canvasID == "" {
		canvasID = "canvas-" + newID()
	}
	nowISO := time.Now().UTC().Format(time.RFC3339)
	titleRaw, _ := json.Marshal(title)
	create := CanvasOperation{
		Type:  "create_canvas",
		ID:    canvasID,
		Patch: map[string]json.RawMessage{"title": titleRaw},
	}

	if len(req.Nodes)+len(req.Connections) > 499 {
		return nil, BadAuthRequest("单次创建画布的节点与连线总数不能超过 499 个")
	}
	media := make(map[string]map[string]any)
	builtNodes := make([]map[string]any, 0, len(req.Nodes))
	for index, nodeInput := range req.Nodes {
		nodeObj, err := buildExternalCanvasNode(nodeInput, builtNodes, index, nowISO)
		if err != nil {
			return nil, err
		}
		builtNodes = append(builtNodes, nodeObj)
		if strings.TrimSpace(nodeInput.ResourceID) != "" {
			media[stringValue(nodeObj["id"])] = nodeObj
		}
	}

	connections := make([]map[string]any, 0, len(req.Connections))
	for _, input := range req.Connections {
		conn, err := buildExternalCanvasConnection(input)
		if err != nil {
			return nil, err
		}
		connections = append(connections, conn)
	}
	summary, err := s.applyExternalCanvasOperations(user.ID, canvasID, media, func() (CanvasOperationsRequest, error) {
		ops := canvas.DiffCanvasDocuments(nil, map[string]any{"nodes": builtNodes, "connections": connections})
		return CanvasOperationsRequest{MutationID: "external-cli-create-canvas:" + newID(), Operations: append([]CanvasOperation{create}, ops...)}, nil
	})
	if err != nil {
		return nil, err
	}
	detail, err := s.ExternalCLICanvasDetail(user, canvasID)
	if err != nil {
		return nil, err
	}
	return &ExternalCLICanvasMutationResult{
		CanvasID:     canvasID,
		CanvasTitle:  title,
		Revision:     summary.Revision,
		NodeCount:    detail.NodeCount,
		EdgeCount:    detail.EdgeCount,
		CanvasDetail: detail,
	}, nil
}

func (s *Service) ExternalCLIAddCanvasNode(user *model.User, canvasID string, input ExternalCLICanvasNodeInput) (*ExternalCLICanvasMutationResult, error) {
	if user == nil {
		return nil, Unauthorized("请先登录")
	}
	canvasID = strings.TrimSpace(canvasID)
	doc, rev, err := s.readExternalCanvasDoc(user.ID, canvasID)
	if err != nil {
		return nil, err
	}
	existingNodes := extractCanvasObjects(doc["nodes"])
	nowISO := time.Now().UTC().Format(time.RFC3339)
	nodeObj, err := buildExternalCanvasNode(input, existingNodes, len(existingNodes), nowISO)
	if err != nil {
		return nil, err
	}
	media := make(map[string]map[string]any)
	if strings.TrimSpace(input.ResourceID) != "" {
		media[stringValue(nodeObj["id"])] = nodeObj
	}
	var createdConn map[string]any
	if fromID := strings.TrimSpace(input.ConnectFromNodeID); fromID != "" {
		if !canvasHasNodeID(existingNodes, fromID) {
			return nil, NotFound("上游连接节点不存在：" + fromID)
		}
		connObj, connErr := buildExternalCanvasConnection(ExternalCLICanvasConnectionInput{
			FromNodeID: fromID,
			ToNodeID:   stringValue(nodeObj["id"]),
		})
		if connErr != nil {
			return nil, connErr
		}
		createdConn = connObj
	}
	summary, err := s.applyExternalCanvasOperations(user.ID, canvasID, media, func() (CanvasOperationsRequest, error) {
		after := map[string]any{"nodes": []map[string]any{nodeObj}}
		if createdConn != nil {
			after["connections"] = []map[string]any{createdConn}
		}
		return CanvasOperationsRequest{MutationID: "external-cli-add-node:" + newID(), BaseRevision: &rev, Operations: canvas.DiffCanvasDocuments(nil, after)}, nil
	})
	if err != nil {
		return nil, err
	}
	return &ExternalCLICanvasMutationResult{
		CanvasID:   canvasID,
		Revision:   summary.Revision,
		Node:       nodeObj,
		Connection: createdConn,
	}, nil
}

func setExternalCanvasPrompt(nodeType string, meta map[string]any, prompt string) {
	meta["prompt"] = prompt
	descriptor, ok := canvasCapabilityRegistry.Resolve(nodeType)
	if !ok || descriptor.GenerationMode == "" {
		return
	}
	meta["composerContent"] = prompt
	// 网页优先读已有的生成合同。旧节点只用扁平参数，新建空合同会遮住这些参数。
	if spec, ok := meta["generationSpec"].(map[string]any); ok {
		spec = maps.Clone(spec)
		spec["prompt"] = prompt
		meta["generationSpec"] = spec
	}
}

func (s *Service) ExternalCLIUpdateCanvasNode(user *model.User, canvasID string, nodeID string, req ExternalCLIUpdateCanvasNodeRequest) (*ExternalCLICanvasMutationResult, error) {
	if user == nil {
		return nil, Unauthorized("请先登录")
	}
	canvasID = strings.TrimSpace(canvasID)
	nodeID = strings.TrimSpace(nodeID)
	doc, rev, err := s.readExternalCanvasDoc(user.ID, canvasID)
	if err != nil {
		return nil, err
	}
	existingNodes := extractCanvasObjects(doc["nodes"])
	var current map[string]any
	for _, item := range existingNodes {
		if stringValue(item["id"]) == nodeID {
			current = item
			break
		}
	}
	if current == nil {
		return nil, NotFound("画布节点不存在：" + nodeID)
	}
	updated, err := updateExternalCanvasNode(current, req, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	media := make(map[string]map[string]any)
	if req.ResourceID != nil && strings.TrimSpace(*req.ResourceID) != "" {
		media[nodeID] = updated
	}
	summary, err := s.applyExternalCanvasOperations(user.ID, canvasID, media, func() (CanvasOperationsRequest, error) {
		beforeDoc := map[string]any{"nodes": []map[string]any{current}}
		afterDoc := map[string]any{"nodes": []map[string]any{updated}}
		ops := canvas.DiffCanvasDocuments(beforeDoc, afterDoc)
		if len(ops) == 0 {
			return CanvasOperationsRequest{}, errExternalCanvasUnchanged
		}
		return CanvasOperationsRequest{MutationID: "external-cli-patch-node:" + newID(), BaseRevision: &rev, Operations: ops}, nil
	})
	if errors.Is(err, errExternalCanvasUnchanged) {
		return &ExternalCLICanvasMutationResult{CanvasID: canvasID, Revision: rev, Node: updated}, nil
	}
	if err != nil {
		return nil, err
	}
	return &ExternalCLICanvasMutationResult{CanvasID: canvasID, Revision: summary.Revision, Node: updated}, nil
}

func updateExternalCanvasNode(current map[string]any, req ExternalCLIUpdateCanvasNodeRequest, nowISO string) (map[string]any, error) {
	updated, err := cloneMapJSON(current)
	if err != nil {
		return nil, err
	}
	updated["updatedAt"] = nowISO
	if req.Title != nil {
		updated["title"] = strings.TrimSpace(*req.Title)
	}
	if req.X != nil || req.Y != nil {
		pos, _ := updated["position"].(map[string]any)
		if pos == nil {
			pos = map[string]any{"x": float64(0), "y": float64(0)}
		}
		if req.X != nil {
			pos["x"] = *req.X
		}
		if req.Y != nil {
			pos["y"] = *req.Y
		}
		updated["position"] = pos
	}
	if req.Width != nil && *req.Width > 0 {
		updated["width"] = *req.Width
	}
	if req.Height != nil && *req.Height > 0 {
		updated["height"] = *req.Height
	}
	if req.ParentID != nil {
		trimmed := strings.TrimSpace(*req.ParentID)
		if trimmed == "" {
			delete(updated, "parentId")
		} else {
			updated["parentId"] = trimmed
		}
	}
	meta, _ := updated["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
	}
	if req.Metadata != nil {
		maps.Copy(meta, req.Metadata)
	}
	if req.Content != nil {
		meta["content"] = *req.Content
	}
	if req.Prompt != nil {
		setExternalCanvasPrompt(stringValue(updated["type"]), meta, *req.Prompt)
	}
	if req.ResourceID != nil {
		for _, key := range []string{
			"resourceId", "storageKey", "assetId", "assetVersionId", "imageUrl", "videoUrl", "audioUrl",
			"width", "height", "naturalWidth", "naturalHeight", "bytes", "mimeType", "durationMs", "primaryImageId",
			"previewContent", "videoPreview", "imageRotation", "hasAudio", "waveform", "waveformVersion",
		} {
			delete(meta, key)
		}
		if kind := stringValue(updated["type"]); kind == "image" || kind == "video" || kind == "audio" {
			delete(meta, "content")
			meta["status"] = "idle"
		}
		if resID := strings.TrimSpace(*req.ResourceID); resID != "" {
			meta["resourceId"] = resID
		}
	}
	updated["metadata"] = meta
	return updated, nil
}

func (s *Service) ExternalCLIDeleteCanvasNode(user *model.User, canvasID string, nodeID string) (*ExternalCLICanvasMutationResult, error) {
	if user == nil {
		return nil, Unauthorized("请先登录")
	}
	canvasID = strings.TrimSpace(canvasID)
	nodeID = strings.TrimSpace(nodeID)
	doc, rev, err := s.readExternalCanvasDoc(user.ID, canvasID)
	if err != nil {
		return nil, err
	}
	var target map[string]any
	for _, item := range extractCanvasObjects(doc["nodes"]) {
		if stringValue(item["id"]) == nodeID {
			target = item
			break
		}
	}
	if target == nil {
		return nil, NotFound("画布节点不存在：" + nodeID)
	}
	ops := make([]CanvasOperation, 0)
	for _, conn := range extractCanvasObjects(doc["connections"]) {
		if stringValue(conn["fromNodeId"]) == nodeID || stringValue(conn["toNodeId"]) == nodeID {
			expected, _ := json.Marshal(conn)
			ops = append(ops, CanvasOperation{
				Type:     "remove_connection",
				ID:       stringValue(conn["id"]),
				Expected: expected,
			})
		}
	}
	expectedNode, _ := json.Marshal(target)
	ops = append(ops, CanvasOperation{
		Type:     "remove_node",
		ID:       nodeID,
		Expected: expectedNode,
	})
	opReq := CanvasOperationsRequest{
		MutationID:            "external-cli-delete-node:" + newID(),
		BaseRevision:          &rev,
		Operations:            ops,
		TrustedServerMutation: false,
	}
	summary, err := s.ApplyUserCanvasOperations(user.ID, canvasID, opReq)
	if err != nil {
		return nil, err
	}
	return &ExternalCLICanvasMutationResult{
		CanvasID:  canvasID,
		Revision:  summary.Revision,
		DeletedID: nodeID,
	}, nil
}

func (s *Service) ExternalCLIAddCanvasConnection(user *model.User, canvasID string, input ExternalCLICanvasConnectionInput) (*ExternalCLICanvasMutationResult, error) {
	if user == nil {
		return nil, Unauthorized("请先登录")
	}
	canvasID = strings.TrimSpace(canvasID)
	doc, rev, err := s.readExternalCanvasDoc(user.ID, canvasID)
	if err != nil {
		return nil, err
	}
	nodes := extractCanvasObjects(doc["nodes"])
	if !canvasHasNodeID(nodes, strings.TrimSpace(input.FromNodeID)) {
		return nil, NotFound("起点节点不存在：" + input.FromNodeID)
	}
	if !canvasHasNodeID(nodes, strings.TrimSpace(input.ToNodeID)) {
		return nil, NotFound("终点节点不存在：" + input.ToNodeID)
	}
	connObj, err := buildExternalCanvasConnection(input)
	if err != nil {
		return nil, err
	}
	connRaw, _ := json.Marshal(connObj)
	opReq := CanvasOperationsRequest{
		MutationID:            "external-cli-add-conn:" + newID(),
		BaseRevision:          &rev,
		Operations:            []CanvasOperation{{Type: "create_connection", Connection: connRaw}},
		TrustedServerMutation: false,
	}
	summary, err := s.ApplyUserCanvasOperations(user.ID, canvasID, opReq)
	if err != nil {
		return nil, err
	}
	return &ExternalCLICanvasMutationResult{
		CanvasID:   canvasID,
		Revision:   summary.Revision,
		Connection: connObj,
	}, nil
}

func (s *Service) ExternalCLIDeleteCanvasConnection(user *model.User, canvasID string, connID string) (*ExternalCLICanvasMutationResult, error) {
	if user == nil {
		return nil, Unauthorized("请先登录")
	}
	canvasID = strings.TrimSpace(canvasID)
	connID = strings.TrimSpace(connID)
	doc, rev, err := s.readExternalCanvasDoc(user.ID, canvasID)
	if err != nil {
		return nil, err
	}
	var target map[string]any
	for _, conn := range extractCanvasObjects(doc["connections"]) {
		if stringValue(conn["id"]) == connID {
			target = conn
			break
		}
	}
	if target == nil {
		return nil, NotFound("画布连线不存在：" + connID)
	}
	expected, _ := json.Marshal(target)
	opReq := CanvasOperationsRequest{
		MutationID:            "external-cli-del-conn:" + newID(),
		BaseRevision:          &rev,
		Operations:            []CanvasOperation{{Type: "remove_connection", ID: connID, Expected: expected}},
		TrustedServerMutation: false,
	}
	summary, err := s.ApplyUserCanvasOperations(user.ID, canvasID, opReq)
	if err != nil {
		return nil, err
	}
	return &ExternalCLICanvasMutationResult{
		CanvasID:  canvasID,
		Revision:  summary.Revision,
		DeletedID: connID,
	}, nil
}

func (s *Service) ExternalCLICreateDrama(user *model.User, input ExternalCLICreateDramaRequest) (any, error) {
	if user == nil {
		return nil, Unauthorized("请先登录")
	}
	if err := s.RequireFeature(FeatureShortDrama); err != nil {
		return nil, err
	}
	preset, err := s.RecommendedDramaSettingsPreset(user.ID)
	if err != nil {
		return nil, err
	}
	req := preset.NewCreationRequest()
	if name := strings.TrimSpace(input.Name); name != "" {
		req.Name = name
	}
	if format := strings.TrimSpace(input.SourceFormat); format != "" {
		req.SourceFormat = format
	}
	if mode := strings.TrimSpace(input.EpisodeMode); mode != "" {
		req.EpisodeMode = mode
	}
	if input.BudgetMicrocredits != nil {
		req.BudgetMicrocredits = *input.BudgetMicrocredits
	}
	if input.Start != nil {
		req.Start = *input.Start
	} else {
		req.Start = false
	}
	if input.Settings != nil {
		req.Settings = *input.Settings
	}
	if len(input.Chapters) > 0 {
		req.Chapters = input.Chapters
	} else if text := strings.TrimSpace(input.SourceText); text != "" {
		req.Chapters = []DramaChapterInput{{Title: "第1章", Text: text}}
		if !req.Start {
			req.Draft = &DramaDraftForm{SourceText: text}
		}
	}
	return s.CreateDrama(user.ID, req)
}

func (s *Service) readExternalCanvasDoc(userID, canvasID string) (map[string]any, int64, error) {
	raw, meta, err := s.UserCanvasProjectWithMetadata(userID, canvasID)
	if err != nil {
		return nil, 0, err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, 0, fmt.Errorf("解析画布数据失败：%w", err)
	}
	if doc == nil {
		doc = map[string]any{}
	}
	return doc, meta.Revision, nil
}

func buildExternalCanvasNode(input ExternalCLICanvasNodeInput, existing []map[string]any, fallbackIndex int, nowISO string) (map[string]any, error) {
	nodeType := strings.ToLower(strings.TrimSpace(input.Type))
	if nodeType == "" {
		nodeType = "text"
	}
	switch nodeType {
	case "text", "image", "video", "audio", "script", "frame", "skill", "config", "drawing", "panorama", "colorgrade", "media-conversion", "batch-table":
	default:
		return nil, BadAuthRequest("不支持的画布节点类型：" + nodeType)
	}
	nodeID := strings.TrimSpace(input.ID)
	if nodeID == "" {
		nodeID = "node-" + newID()
	}
	title := strings.TrimSpace(input.Title)
	if title == "" {
		title = defaultCanvasNodeTitle(nodeType)
	}
	width, height := defaultCanvasNodeSize(nodeType)
	if input.Width != nil && *input.Width > 0 {
		width = *input.Width
	}
	if input.Height != nil && *input.Height > 0 {
		height = *input.Height
	}
	x, y := nextCanvasNodePosition(existing, fallbackIndex)
	if input.X != nil {
		x = *input.X
	}
	if input.Y != nil {
		y = *input.Y
	}
	meta := map[string]any{}
	if input.Metadata != nil {
		maps.Copy(meta, input.Metadata)
	}
	if strings.TrimSpace(input.Content) != "" {
		meta["content"] = input.Content
	}
	if strings.TrimSpace(input.Prompt) != "" {
		setExternalCanvasPrompt(nodeType, meta, input.Prompt)
	}
	if resID := strings.TrimSpace(input.ResourceID); resID != "" {
		meta["resourceId"] = resID
	}
	node := map[string]any{
		"id":        nodeID,
		"type":      nodeType,
		"title":     title,
		"createdAt": nowISO,
		"updatedAt": nowISO,
		"position":  map[string]any{"x": x, "y": y},
		"width":     width,
		"height":    height,
		"metadata":  meta,
	}
	if parentID := strings.TrimSpace(input.ParentID); parentID != "" {
		node["parentId"] = parentID
	}
	return node, nil
}

func buildExternalCanvasConnection(input ExternalCLICanvasConnectionInput) (map[string]any, error) {
	fromID := strings.TrimSpace(input.FromNodeID)
	toID := strings.TrimSpace(input.ToNodeID)
	if fromID == "" || toID == "" {
		return nil, BadAuthRequest("连线必须指定 fromNodeId 和 toNodeId")
	}
	if fromID == toID {
		return nil, BadAuthRequest("节点不能连接到自身")
	}
	connID := strings.TrimSpace(input.ID)
	if connID == "" {
		connID = "conn-" + newID()
	}
	conn := map[string]any{
		"id":         connID,
		"fromNodeId": fromID,
		"toNodeId":   toID,
	}
	if rel := strings.TrimSpace(input.Relation); rel != "" {
		conn["relation"] = rel
	}
	return conn, nil
}

func defaultCanvasNodeTitle(nodeType string) string {
	switch nodeType {
	case "image":
		return "图片节点"
	case "video":
		return "视频节点"
	case "audio":
		return "音频节点"
	case "script":
		return "剧本节点"
	case "frame":
		return "分组画框"
	default:
		return "文本节点"
	}
}

func defaultCanvasNodeSize(nodeType string) (float64, float64) {
	switch nodeType {
	case "frame":
		return 720, 480
	case "image":
		return 360, 270
	case "video":
		return 400, 260
	case "audio":
		return 340, 140
	default:
		return 340, 220
	}
}

func nextCanvasNodePosition(existing []map[string]any, fallbackIndex int) (float64, float64) {
	if len(existing) == 0 {
		return float64(fallbackIndex*420 + 120), 120
	}
	maxX := float64(0)
	baseY := float64(120)
	for _, node := range existing {
		pos, _ := node["position"].(map[string]any)
		if pos == nil {
			continue
		}
		x, _ := pos["x"].(float64)
		y, _ := pos["y"].(float64)
		w, _ := node["width"].(float64)
		if w <= 0 {
			w = 340
		}
		if x+w > maxX {
			maxX = x + w
			baseY = y
		}
	}
	return maxX + 80, baseY
}

func extractCanvasObjects(value any) []map[string]any {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var items []map[string]any
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	return items
}

func canvasHasNodeID(nodes []map[string]any, id string) bool {
	for _, node := range nodes {
		if stringValue(node["id"]) == id {
			return true
		}
	}
	return false
}

func cloneMapJSON(src map[string]any) (map[string]any, error) {
	raw, err := json.Marshal(src)
	if err != nil {
		return nil, err
	}
	var dst map[string]any
	if err := json.Unmarshal(raw, &dst); err != nil {
		return nil, err
	}
	return dst, nil
}
