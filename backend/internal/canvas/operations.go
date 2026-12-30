package canvas

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"
	"yingce/backend/internal/model"
)

var canvasOperationFields = []string{"title", "projectId", "chatSessions", "activeChatId", "starterMode", "appearance", "backgroundMode", "showImageInfo", "previsScenes", "timeline"}
var canvasOptionalOperationFields = map[string]struct{}{"projectId": {}, "starterMode": {}, "appearance": {}, "timeline": {}}

// CanvasOperationsRequest is the durable write envelope shared by the editor,
// Agent and media callbacks. MutationID is the retry identity: a lost response
// must be replayed with the same ID and payload.
type CanvasOperationsRequest struct {
	MutationID            string                  `json:"mutationId"`
	BaseRevision          *int64                  `json:"baseRevision,omitempty"`
	Operations            []CanvasOperation       `json:"operations"`
	EditProofs            []model.CanvasEditProof `json:"editProofs,omitempty"`
	TrustedServerMutation bool                    `json:"-"`
	RequireBaseRevision   bool                    `json:"-"`
}

var (
	ErrCanvasOperationConflict = errors.New("画布操作冲突")
	ErrCanvasObjectMissing     = errors.New("画布对象不存在")
)

type CanvasOperation struct {
	Type                  string                     `json:"type"`
	ID                    string                     `json:"id,omitempty"`
	Node                  json.RawMessage            `json:"node,omitempty"`
	Connection            json.RawMessage            `json:"connection,omitempty"`
	Field                 string                     `json:"field,omitempty"`
	Value                 json.RawMessage            `json:"value,omitempty"`
	Patch                 map[string]json.RawMessage `json:"patch,omitempty"`
	Before                map[string]json.RawMessage `json:"before,omitempty"`
	BeforeValue           json.RawMessage            `json:"beforeValue,omitempty"`
	Expected              json.RawMessage            `json:"expected,omitempty"`
	ConnectionIDs         []string                   `json:"connectionIds,omitempty"`
	ExpectedConnectionIDs []string                   `json:"expectedConnectionIds,omitempty"`
}

func CanvasOperationsDigest(req CanvasOperationsRequest) string {
	// A committed mutation remains replayable after its transient lease expires.
	req.EditProofs = nil
	raw, _ := json.Marshal(req)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// DiffCanvasDocuments turns a full document into object-scoped operations.
// Existing nodes are patched by leaf path so concurrent writers can merge
// unrelated fields without replacing an entire node.
func DiffCanvasDocuments(before, after map[string]any) []CanvasOperation {
	operations := make([]CanvasOperation, 0)
	afterNodesList := orderedCanvasObjects(after["nodes"])
	beforeNodesList := orderedCanvasObjects(before["nodes"])
	beforeNodes := indexCanvasObjects(beforeNodesList)
	afterNodes := indexCanvasObjects(afterNodesList)
	for _, node := range afterNodesList {
		id := canvasString(node["id"])
		previous, exists := beforeNodes[id]
		if !exists {
			operations = append(operations, CanvasOperation{Type: "create_node", Node: jsonRawValue(node)})
			continue
		}
		patch, previousValues := diffCanvasObject(previous, node, "")
		if len(patch) > 0 {
			operations = append(operations, CanvasOperation{Type: "patch_node", ID: id, Patch: patch, Before: previousValues})
		}
	}
	for _, node := range beforeNodesList {
		id := canvasString(node["id"])
		if _, exists := afterNodes[id]; !exists {
			operations = append(operations, CanvasOperation{Type: "remove_node", ID: id, Expected: jsonRawValue(node)})
		}
	}
	afterEdgesList := orderedCanvasObjects(after["connections"])
	beforeEdgesList := orderedCanvasObjects(before["connections"])
	beforeEdges := indexCanvasObjects(beforeEdgesList)
	afterEdges := indexCanvasObjects(afterEdgesList)
	for _, edge := range afterEdgesList {
		id := canvasString(edge["id"])
		if previous, exists := beforeEdges[id]; !exists {
			operations = append(operations, CanvasOperation{Type: "create_connection", Connection: jsonRawValue(edge)})
		} else if !jsonEqual(previous, edge) {
			operations = append(operations, CanvasOperation{Type: "update_connection", ID: id, Connection: jsonRawValue(edge), Expected: jsonRawValue(previous)})
		}
	}
	for _, edge := range beforeEdgesList {
		id := canvasString(edge["id"])
		if _, exists := afterEdges[id]; !exists {
			operations = append(operations, CanvasOperation{Type: "remove_connection", ID: id, Expected: jsonRawValue(edge)})
		}
	}
	// 新连接追加在末尾。只有排序或插入到中间时，增删改操作才不能复现目标顺序。
	if len(beforeEdgesList) != 0 && len(afterEdgesList) != 0 {
		beforeOrder := make([]string, 0, len(beforeEdgesList))
		afterOrder := make([]string, 0, len(afterEdgesList))
		predicted := make([]string, 0, len(afterEdgesList))
		for _, edge := range beforeEdgesList {
			id := canvasString(edge["id"])
			beforeOrder = append(beforeOrder, id)
			if _, exists := afterEdges[id]; exists {
				predicted = append(predicted, id)
			}
		}
		for _, edge := range afterEdgesList {
			id := canvasString(edge["id"])
			afterOrder = append(afterOrder, id)
			if _, exists := beforeEdges[id]; !exists {
				predicted = append(predicted, id)
			}
		}
		if !reflect.DeepEqual(predicted, afterOrder) {
			operations = append(operations, CanvasOperation{Type: "reorder_connections", ConnectionIDs: afterOrder, ExpectedConnectionIDs: beforeOrder})
		}
	}
	for _, field := range canvasOperationFields {
		if !jsonEqual(before[field], after[field]) {
			operations = append(operations, CanvasOperation{Type: "set_field", Field: field, Value: jsonRawValue(after[field]), BeforeValue: jsonRawValue(before[field])})
		}
	}
	return operations
}

func orderedCanvasObjects(value any) []map[string]any {
	if direct, ok := value.([]map[string]any); ok {
		return direct
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var values []map[string]any
	if json.Unmarshal(raw, &values) != nil {
		return nil
	}
	return values
}

func unmarshalCanvasObjects(raw json.RawMessage) ([]map[string]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return []map[string]any{}, nil
	}
	var values []map[string]any
	if err := json.Unmarshal(trimmed, &values); err != nil {
		return nil, err
	}
	if values == nil {
		return []map[string]any{}, nil
	}
	return values, nil
}

func indexCanvasObjects(items []map[string]any) map[string]map[string]any {
	result := make(map[string]map[string]any, len(items))
	for _, item := range items {
		if id := canvasString(item["id"]); id != "" {
			result[id] = item
		}
	}
	return result
}

func indexCanvasObjectPositions(items []map[string]any) map[string]int {
	result := make(map[string]int, len(items))
	for i, item := range items {
		if id := canvasString(item["id"]); id != "" {
			result[id] = i
		}
	}
	return result
}

// 另一端删除的连线不再参与排序，新增的连线保留当前位置。
func canvasOrderPositions(ids []string, positions map[string]int) ([]int, error) {
	if len(ids) == 0 {
		return nil, fmt.Errorf("连线排序操作缺少顺序基线")
	}
	seen := make(map[string]bool, len(ids))
	result := make([]int, 0, len(ids))
	for _, id := range ids {
		if strings.TrimSpace(id) == "" || seen[id] {
			return nil, fmt.Errorf("连线排序不能包含空白或重复 ID")
		}
		seen[id] = true
		if index, exists := positions[id]; exists {
			result = append(result, index)
		}
	}
	return result, nil
}

func reorderCanvasConnections(connections []map[string]any, positions map[string]int, op CanvasOperation) error {
	expected, err := canvasOrderPositions(op.ExpectedConnectionIDs, positions)
	if err != nil {
		return err
	}
	target, err := canvasOrderPositions(op.ConnectionIDs, positions)
	if err != nil {
		return err
	}
	// 目标顺序已应用时允许重放。否则要求仍保留原先的相对次序。
	if sort.IntsAreSorted(target) {
		return nil
	}
	if !sort.IntsAreSorted(expected) {
		return canvasOperationConflict("连线顺序已被其他写入修改，拒绝覆盖")
	}
	selected := make([]bool, len(connections))
	ordered := make([]map[string]any, len(target))
	for i, index := range target {
		selected[index] = true
		ordered[i] = connections[index]
	}
	next := 0
	for i, move := range selected {
		if move {
			connections[i] = ordered[next]
			positions[canvasString(ordered[next]["id"])] = i
			next++
		}
	}
	return nil
}

func removeCanvasObjectPosition(positions map[string]int, removedID string, removedIndex int) {
	delete(positions, removedID)
	for id, idx := range positions {
		if idx > removedIndex {
			positions[id] = idx - 1
		}
	}
}

func canvasString(value any) string {
	text, _ := value.(string)
	return text
}

func diffCanvasObject(before, after map[string]any, prefix string) (map[string]json.RawMessage, map[string]json.RawMessage) {
	patch, previous := map[string]json.RawMessage{}, map[string]json.RawMessage{}
	keys := map[string]bool{}
	for key := range before {
		keys[key] = true
	}
	for key := range after {
		keys[key] = true
	}
	ordered := make([]string, 0, len(keys))
	for key := range keys {
		ordered = append(ordered, key)
	}
	sort.Strings(ordered)
	for _, key := range ordered {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		oldValue, oldExists := before[key]
		newValue, newExists := after[key]
		if oldExists && newExists {
			oldObject, oldOK := oldValue.(map[string]any)
			newObject, newOK := newValue.(map[string]any)
			if oldOK && newOK && !hasDotKey(oldObject) && !hasDotKey(newObject) {
				nested, nestedBefore := diffCanvasObject(oldObject, newObject, path)
				for k, v := range nested {
					patch[k] = v
				}
				for k, v := range nestedBefore {
					previous[k] = v
				}
				continue
			}
			if jsonEqual(oldValue, newValue) {
				continue
			}
		}
		if oldExists {
			previous[path] = jsonRawValue(oldValue)
		} else {
			previous[path] = json.RawMessage("null")
		}
		if newExists {
			patch[path] = jsonRawValue(newValue)
		} else {
			patch[path] = json.RawMessage("null")
		}
	}
	return patch, previous
}

func hasDotKey(m map[string]any) bool {
	for k := range m {
		if strings.Contains(k, ".") {
			return true
		}
	}
	return false
}

func isProtectedNodeIDPath(path string) bool {
	return path == "id" || strings.HasPrefix(path, "id.")
}

func validCanvasPathParts(path string) ([]string, bool) {
	parts := strings.Split(path, ".")
	if len(parts) == 0 {
		return nil, false
	}
	for _, part := range parts {
		if strings.TrimSpace(part) == "" {
			return nil, false
		}
	}
	return parts, true
}

func setCanvasPath(target map[string]any, path string, raw json.RawMessage) error {
	parts, valid := validCanvasPathParts(path)
	if !valid {
		return errors.New("节点字段路径无效")
	}
	current := target
	for _, part := range parts[:len(parts)-1] {
		rawNext, exists := current[part]
		if !exists || rawNext == nil {
			next := map[string]any{}
			current[part] = next
			current = next
			continue
		}
		next, ok := rawNext.(map[string]any)
		if !ok {
			return fmt.Errorf("节点字段路径 %q 冲突：中间字段不是对象", path)
		}
		current = next
	}
	key := parts[len(parts)-1]
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		delete(current, key)
		return nil
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	current[key] = value
	return nil
}

func canvasPatchPathCoveredByBefore(before map[string]json.RawMessage, path string) bool {
	if _, bookkeeping := canvasNodeBookkeepingFields[path]; bookkeeping {
		return true
	}
	if _, ok := before[path]; ok {
		return true
	}
	for idx := len(path) - 1; idx > 0; idx-- {
		if path[idx] == '.' {
			if _, ok := before[path[:idx]]; ok {
				return true
			}
		}
	}
	return false
}

// canvasNodeBookkeepingFields 是节点顶层的写入簿记字段，补丁按后写覆盖，不参与冲突基线校验。
var canvasNodeBookkeepingFields = map[string]struct{}{"updatedAt": {}}

func canvasOperationConflict(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrCanvasOperationConflict, fmt.Sprintf(format, args...))
}

func canvasObjectMissing(id string) error {
	return fmt.Errorf("%w: 节点 %q 已删除，迟到更新未应用", ErrCanvasObjectMissing, id)
}

func canvasPathValue(target map[string]any, path string) (any, bool) {
	parts, valid := validCanvasPathParts(path)
	if !valid {
		return nil, false
	}
	var current any = target
	for _, part := range parts {
		object, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		value, exists := object[part]
		if !exists {
			return nil, false
		}
		current = value
	}
	return current, true
}

func hasTaskIdentityFence(node map[string]any, before map[string]json.RawMessage) bool {
	raw, ok := before["metadata.taskId"]
	if !ok {
		return false
	}
	var taskID string
	if json.Unmarshal(raw, &taskID) != nil || strings.TrimSpace(taskID) == "" {
		return false
	}
	actual, exists := canvasPathValue(node, "metadata.taskId")
	currentTaskID, ok := actual.(string)
	return exists && ok && currentTaskID == taskID
}

func taskTimestampPatchIsMergeable(patch map[string]json.RawMessage, before map[string]json.RawMessage) bool {
	raw, ok := patch["metadata.taskUpdatedAt"]
	if !ok || string(raw) == "null" {
		return false
	}
	var timestamp string
	if json.Unmarshal(raw, &timestamp) != nil || strings.TrimSpace(timestamp) == "" {
		return false
	}
	if _, hasTaskIDPatch := patch["metadata.taskId"]; hasTaskIDPatch {
		return false
	}
	if _, hasWholeMetadataPatch := patch["metadata"]; hasWholeMetadataPatch {
		return false
	}
	_, hasTaskIDBefore := before["metadata.taskId"]
	return hasTaskIDBefore
}

// canvasPatchAlreadyApplied 判断补丁路径的当前值是否已等于目标值。
// 多个观察者或重放写入同一结果时按幂等收敛处理；只出现在 before 里的断言（如 taskId 围栏）不在 patch 中，仍严格校验。
func canvasPatchAlreadyApplied(node map[string]any, patch map[string]json.RawMessage, path string) bool {
	desired, ok := patch[path]
	if !ok {
		return false
	}
	actual, exists := canvasPathValue(node, path)
	return canvasExpectedValueMatches(actual, exists, desired)
}

func mergeTaskUpdatedAtMonotonically(node map[string]any, raw json.RawMessage) error {
	var incoming string
	if err := json.Unmarshal(raw, &incoming); err != nil || strings.TrimSpace(incoming) == "" {
		return errors.New("任务更新时间无效")
	}
	incomingTime, err := time.Parse(time.RFC3339Nano, incoming)
	if err != nil {
		return errors.New("任务更新时间无效")
	}
	current, exists := canvasPathValue(node, "metadata.taskUpdatedAt")
	if exists {
		currentText, ok := current.(string)
		if !ok {
			return errors.New("当前任务更新时间无效")
		}
		currentTime, err := time.Parse(time.RFC3339Nano, currentText)
		if err != nil {
			return errors.New("当前任务更新时间无效")
		}
		if !incomingTime.After(currentTime) {
			return nil
		}
	}
	return setCanvasPath(node, "metadata.taskUpdatedAt", raw)
}

func canvasExpectedValueMatches(actual any, exists bool, expected json.RawMessage) bool {
	if len(expected) == 0 {
		return true
	}
	if bytes.Equal(bytes.TrimSpace(expected), []byte("null")) {
		return !exists || actual == nil
	}
	if !exists {
		return false
	}
	var expectedValue any
	if json.Unmarshal(expected, &expectedValue) != nil {
		return false
	}
	return jsonEqual(actual, expectedValue)
}

// canvasObjectExpectedMatches 比较整对象基线。顶层簿记字段（updatedAt）由服务端写入随时刷新，
// 与 patch_node 一样不参与比较，否则 Agent 或生成回写碰过的节点会让删除、连线更新整笔冲突。
func canvasObjectExpectedMatches(actual map[string]any, expected json.RawMessage) bool {
	if len(expected) == 0 {
		return true
	}
	var expectedValue map[string]any
	if json.Unmarshal(expected, &expectedValue) != nil {
		return false
	}
	return jsonEqual(withoutCanvasBookkeeping(actual), withoutCanvasBookkeeping(expectedValue))
}

func withoutCanvasBookkeeping(object map[string]any) map[string]any {
	result := make(map[string]any, len(object))
	for key, value := range object {
		if _, bookkeeping := canvasNodeBookkeepingFields[key]; !bookkeeping {
			result[key] = value
		}
	}
	return result
}

func applyCanvasOperations(payload map[string]json.RawMessage, operations []CanvasOperation) error {
	_, _, err := applyCanvasOperationsWithCounts(payload, operations)
	return err
}

func applyCanvasOperationsWithCounts(payload map[string]json.RawMessage, operations []CanvasOperation) (nodesBefore int, nodesAfter int, err error) {
	nodes, err := unmarshalCanvasObjects(payload["nodes"])
	if err != nil {
		return 0, 0, fmt.Errorf("画布节点列表格式无效：%w", err)
	}
	connections, err := unmarshalCanvasObjects(payload["connections"])
	if err != nil {
		return 0, 0, fmt.Errorf("画布连接列表格式无效：%w", err)
	}
	nodesBefore = len(nodes)
	if err := applyCanvasOperationsOnObjects(payload, &nodes, &connections, operations); err != nil {
		return 0, 0, err
	}
	payload["nodes"], _ = marshalJSONNoEscape(nodes)
	payload["connections"], _ = marshalJSONNoEscape(connections)
	return nodesBefore, len(nodes), nil
}

func applyCanvasOperationsOnObjects(payload map[string]json.RawMessage, nodesPtr *[]map[string]any, connectionsPtr *[]map[string]any, operations []CanvasOperation) error {
	nodes := *nodesPtr
	connections := *connectionsPtr
	defer func() {
		*nodesPtr = nodes
		*connectionsPtr = connections
	}()
	nodePos := indexCanvasObjectPositions(nodes)
	connPos := indexCanvasObjectPositions(connections)
	lookupNode := func(id string) int {
		if id == "" {
			return -1
		}
		if idx, ok := nodePos[id]; ok {
			return idx
		}
		return -1
	}
	lookupConn := func(id string) int {
		if id == "" {
			return -1
		}
		if idx, ok := connPos[id]; ok {
			return idx
		}
		return -1
	}
	for _, op := range operations {
		switch op.Type {
		case "create_node":
			var node map[string]any
			if err := json.Unmarshal(op.Node, &node); err != nil || canvasString(node["id"]) == "" {
				return fmt.Errorf("节点操作缺少有效节点")
			}
			id := canvasString(node["id"])
			if index := lookupNode(id); index >= 0 {
				// 同一节点已按相同内容存在（重放或另一端已提交同一结果）时幂等通过，不覆盖任何内容。
				if canvasObjectExpectedMatches(nodes[index], op.Node) {
					continue
				}
				return canvasOperationConflict("节点 %q 已存在，显式新增不能覆盖已有节点", id)
			}
			nodePos[id] = len(nodes)
			nodes = append(nodes, node)
		case "patch_node":
			if strings.TrimSpace(op.ID) == "" {
				return fmt.Errorf("节点补丁缺少 ID")
			}
			if len(op.Patch) == 0 || len(op.Before) == 0 {
				return fmt.Errorf("节点补丁缺少字段基线")
			}
			index := lookupNode(op.ID)
			if index < 0 {
				return canvasObjectMissing(op.ID)
			}
			mergeTaskTimestamp := hasTaskIdentityFence(nodes[index], op.Before) && taskTimestampPatchIsMergeable(op.Patch, op.Before)
			for path, expected := range op.Before {
				if isProtectedNodeIDPath(path) {
					return fmt.Errorf("节点 ID 不可修改")
				}
				// updatedAt 只是写入簿记，服务端（Agent/生成回写）会随时刷新它；
				// 用它做基线会让任何被服务端触碰过的节点永久拒绝用户保存。
				if _, bookkeeping := canvasNodeBookkeepingFields[path]; bookkeeping {
					continue
				}
				// Task timestamps are produced by independent task observers. When the
				// task identity is fenced by the same operation's before map, merge the
				// timestamp monotonically instead of treating observer order as content.
				if path == "metadata.taskUpdatedAt" && mergeTaskTimestamp {
					continue
				}
				actual, exists := canvasPathValue(nodes[index], path)
				if !canvasExpectedValueMatches(actual, exists, expected) {
					if canvasPatchAlreadyApplied(nodes[index], op.Patch, path) {
						continue
					}
					return canvasOperationConflict("节点 %q 的字段 %q 已被其他写入修改", op.ID, path)
				}
			}
			keys := make([]string, 0, len(op.Patch))
			for key := range op.Patch {
				if isProtectedNodeIDPath(key) {
					return fmt.Errorf("节点 ID 不可修改")
				}
				if !canvasPatchPathCoveredByBefore(op.Before, key) {
					return fmt.Errorf("节点补丁字段 %q 缺少基线", key)
				}
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, path := range keys {
				if path == "metadata.taskUpdatedAt" && mergeTaskTimestamp {
					if err := mergeTaskUpdatedAtMonotonically(nodes[index], op.Patch[path]); err != nil {
						return err
					}
					continue
				}
				if err := setCanvasPath(nodes[index], path, op.Patch[path]); err != nil {
					return err
				}
			}
		case "remove_node":
			if strings.TrimSpace(op.ID) == "" {
				return fmt.Errorf("删除节点缺少 ID")
			}
			if len(op.Expected) == 0 {
				return fmt.Errorf("删除节点缺少对象基线")
			}
			index := lookupNode(op.ID)
			if index < 0 {
				continue
			}
			if !canvasObjectExpectedMatches(nodes[index], op.Expected) {
				return canvasOperationConflict("节点 %q 已被其他写入修改，拒绝删除", op.ID)
			}
			nodes = append(nodes[:index], nodes[index+1:]...)
			removeCanvasObjectPosition(nodePos, op.ID, index)
			next := connections[:0]
			for _, edge := range connections {
				if canvasString(edge["fromNodeId"]) != op.ID && canvasString(edge["toNodeId"]) != op.ID {
					next = append(next, edge)
				}
			}
			connections = next
			connPos = indexCanvasObjectPositions(connections)
		case "create_connection":
			var edge map[string]any
			if err := json.Unmarshal(op.Connection, &edge); err != nil || canvasString(edge["id"]) == "" {
				return fmt.Errorf("连线操作缺少有效连线")
			}
			fromID := canvasString(edge["fromNodeId"])
			toID := canvasString(edge["toNodeId"])
			if fromID == "" || toID == "" || lookupNode(fromID) < 0 || lookupNode(toID) < 0 {
				return fmt.Errorf("连线端点节点不存在")
			}
			id := canvasString(edge["id"])
			if index := lookupConn(id); index >= 0 {
				if canvasObjectExpectedMatches(connections[index], op.Connection) {
					continue
				}
				return canvasOperationConflict("连线 %q 已存在，显式新增不能覆盖已有连线", id)
			}
			connPos[id] = len(connections)
			connections = append(connections, edge)
		case "update_connection":
			var edge map[string]any
			if err := json.Unmarshal(op.Connection, &edge); err != nil || canvasString(edge["id"]) == "" {
				return fmt.Errorf("连线更新操作缺少有效连线")
			}
			if strings.TrimSpace(op.ID) == "" || op.ID != canvasString(edge["id"]) {
				return fmt.Errorf("连线操作 ID 与对象 ID 不一致")
			}
			if len(op.Expected) == 0 {
				return fmt.Errorf("连线更新缺少对象基线")
			}
			fromID := canvasString(edge["fromNodeId"])
			toID := canvasString(edge["toNodeId"])
			if fromID == "" || toID == "" || lookupNode(fromID) < 0 || lookupNode(toID) < 0 {
				return fmt.Errorf("连线端点节点不存在")
			}
			index := lookupConn(op.ID)
			if index < 0 {
				return canvasObjectMissing("连线 " + op.ID)
			}
			if !canvasObjectExpectedMatches(connections[index], op.Expected) && !canvasObjectExpectedMatches(connections[index], op.Connection) {
				return canvasOperationConflict("连线 %q 已被其他写入修改，拒绝覆盖", op.ID)
			}
			connections[index] = edge
		case "remove_connection":
			if strings.TrimSpace(op.ID) == "" {
				return fmt.Errorf("删除连线缺少 ID")
			}
			if len(op.Expected) == 0 {
				return fmt.Errorf("删除连线缺少对象基线")
			}
			index := lookupConn(op.ID)
			if index < 0 {
				continue
			}
			if !canvasObjectExpectedMatches(connections[index], op.Expected) {
				return canvasOperationConflict("连线 %q 已被其他写入修改，拒绝删除", op.ID)
			}
			connections = append(connections[:index], connections[index+1:]...)
			removeCanvasObjectPosition(connPos, op.ID, index)
		case "reorder_connections":
			if err := reorderCanvasConnections(connections, connPos, op); err != nil {
				return err
			}
		case "set_field":
			if !allowedCanvasOperationField(op.Field) {
				return fmt.Errorf("不支持的画布字段操作: 字段 %q", op.Field)
			}
			// Older clients serialized an undefined optional field by omitting the
			// property entirely. Treat that wire form as JSON null so the original
			// mutation ID and payload can be replayed safely after an upgrade. The
			// expected-value check below still rejects the write when the server
			// field is present, so this compatibility path cannot overwrite a value.
			value := op.Value
			if len(value) == 0 {
				if _, optional := canvasOptionalOperationFields[op.Field]; !optional {
					return fmt.Errorf("画布字段操作缺少 value: 字段 %q", op.Field)
				}
				value = json.RawMessage("null")
			}
			beforeValue := op.BeforeValue
			if len(beforeValue) == 0 {
				if _, optional := canvasOptionalOperationFields[op.Field]; !optional {
					return fmt.Errorf("画布字段操作缺少 beforeValue: 字段 %q", op.Field)
				}
				beforeValue = json.RawMessage("null")
			}
			current, exists := rawJSON(payload[op.Field]), payload[op.Field] != nil
			if !canvasExpectedValueMatches(current, exists, beforeValue) && !canvasExpectedValueMatches(current, exists, value) {
				return canvasOperationConflict("画布字段 %q 已被其他写入修改", op.Field)
			}
			if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
				delete(payload, op.Field)
			} else {
				payload[op.Field] = append(json.RawMessage(nil), value...)
			}
		default:
			return fmt.Errorf("不支持的画布操作")
		}
	}
	return nil
}

func marshalJSONNoEscape(value any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	out := buf.Bytes()
	if len(out) > 0 && out[len(out)-1] == '\n' {
		out = out[:len(out)-1]
	}
	return out, nil
}

func rawJSON(raw json.RawMessage) any {
	if len(raw) == 0 {
		return []any{}
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return []any{}
	}
	return value
}

func jsonRawValue(value any) json.RawMessage {
	raw, _ := marshalJSONNoEscape(value)
	return raw
}

func jsonEqual(left, right any) bool { return reflect.DeepEqual(left, right) }

func indexOfCanvasObject(items []map[string]any, id string) int {
	for i, item := range items {
		if canvasString(item["id"]) == id {
			return i
		}
	}
	return -1
}

// canvasOperationsTouchOnlyNonMediaFields 判断一批增量操作是否只修改了节点布局/展示属性或非媒体顶层字段，
// 不涉及任何节点增删、metadata/资源/资产/类型变更。此类高频热路径（如拖拽节点、调整尺寸、改标题、切换背景）
// 可以安全跳过对整份画布文档的媒体引用扫描与重新规范化。
func canvasOperationsTouchOnlyNonMediaFields(operations []CanvasOperation) bool {
	if len(operations) == 0 {
		return false
	}
	for _, op := range operations {
		switch op.Type {
		case "patch_node":
			if len(op.Patch) == 0 {
				return false
			}
			for path := range op.Patch {
				switch path {
				case "x", "y", "width", "height", "title", "zIndex", "collapsed", "locked", "hidden", "rotation", "opacity", "color", "label", "groupId", "parentId", "updatedAt":
				default:
					return false
				}
			}
		case "set_field":
			switch op.Field {
			case "title", "activeChatId", "starterMode", "appearance", "backgroundMode", "showImageInfo":
			default:
				return false
			}
		case "create_connection", "update_connection", "remove_connection", "reorder_connections":
			// 连线不含媒体资源或资产引用。
		default:
			return false
		}
	}
	return true
}

func allowedCanvasOperationField(field string) bool {
	for _, allowed := range canvasOperationFields {
		if field == allowed {
			return true
		}
	}
	return false
}
