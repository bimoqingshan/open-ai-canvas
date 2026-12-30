package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"time"

	"yingce/backend/internal/kernel"
	"yingce/backend/internal/model"
	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
)

const (
	externalMCPProtocolDefault = "2025-03-26"
	externalMCPServerVersion   = "1.0.0"
)

type mcpRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpRPCError    `json:"error,omitempty"`
}

type mcpToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	scope       string
}

func RegisterExternalMCPRoutes(r *gin.RouterGroup, svc *service.Service) {
	handlerFn := func(c *gin.Context) {
		user, token, err := currentExternalCLIActor(c, svc, "")
		if err != nil {
			status := http.StatusUnauthorized
			msg := "未授权或认证无效"
			var appErr *kernel.AppError
			if errors.As(err, &appErr) && appErr != nil {
				switch appErr.Status {
				case http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable:
					status = appErr.Status
				}
				if strings.TrimSpace(appErr.Message) != "" {
					msg = appErr.Message
				}
			} else {
				slog.Error("external mcp authentication failed", "error", err)
			}
			c.JSON(status, mcpRPCResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &mcpRPCError{Code: -32001, Message: msg},
			})
			return
		}
		if c.Request.Method == http.MethodDelete {
			c.Status(http.StatusNoContent)
			return
		}
		if c.Request.Method == http.MethodGet {
			c.Header("Allow", "POST, DELETE")
			c.JSON(http.StatusMethodNotAllowed, gin.H{
				"error": "Streamable HTTP MCP endpoint expects JSON-RPC 2.0 POST requests",
			})
			return
		}
		if !enforceRateLimit(c, "external-mcp:"+user.ID, 120, time.Minute) {
			return
		}

		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<20)
		rawBody, readErr := io.ReadAll(c.Request.Body)
		if readErr != nil {
			c.JSON(http.StatusBadRequest, mcpRPCResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &mcpRPCError{Code: -32700, Message: "无法读取请求体"},
			})
			return
		}
		trimmed := strings.TrimSpace(string(rawBody))
		if trimmed == "" {
			c.JSON(http.StatusBadRequest, mcpRPCResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &mcpRPCError{Code: -32700, Message: "请求体为空"},
			})
			return
		}

		sessionID := strings.TrimSpace(c.GetHeader("Mcp-Session-Id"))
		if sessionID == "" {
			sessionID = fmt.Sprintf("lhmcp-%d", time.Now().UnixNano())
		}
		c.Header("Mcp-Session-Id", sessionID)
		c.Header("Cache-Control", "no-store")

		if strings.HasPrefix(trimmed, "[") {
			var batch []mcpRPCRequest
			if err := json.Unmarshal(rawBody, &batch); err != nil {
				c.JSON(http.StatusBadRequest, mcpRPCResponse{
					JSONRPC: "2.0",
					ID:      json.RawMessage("null"),
					Error:   &mcpRPCError{Code: -32700, Message: "JSON-RPC 批量请求解析失败"},
				})
				return
			}
			const maxMCPBatchSize = 20
			if len(batch) > maxMCPBatchSize {
				c.JSON(http.StatusBadRequest, mcpRPCResponse{
					JSONRPC: "2.0",
					ID:      json.RawMessage("null"),
					Error:   &mcpRPCError{Code: -32600, Message: fmt.Sprintf("JSON-RPC 批量请求单次最多包含 %d 条", maxMCPBatchSize)},
				})
				return
			}
			for i := 1; i < len(batch); i++ {
				if !enforceRateLimit(c, "external-mcp:"+user.ID, 120, time.Minute) {
					return
				}
			}
			responses := make([]mcpRPCResponse, 0, len(batch))
			for _, req := range batch {
				if resp := handleMCPRequest(c, svc, user, token, req); resp != nil {
					responses = append(responses, *resp)
				}
			}
			if len(responses) == 0 {
				c.Status(http.StatusAccepted)
				return
			}
			c.JSON(http.StatusOK, responses)
			return
		}

		var single mcpRPCRequest
		if err := json.Unmarshal(rawBody, &single); err != nil {
			c.JSON(http.StatusBadRequest, mcpRPCResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &mcpRPCError{Code: -32700, Message: "JSON-RPC 请求解析失败"},
			})
			return
		}
		resp := handleMCPRequest(c, svc, user, token, single)
		if resp == nil {
			c.Status(http.StatusAccepted)
			return
		}
		c.JSON(http.StatusOK, resp)
	}

	r.POST("/linghua/mcp", handlerFn)
	r.GET("/linghua/mcp", handlerFn)
	r.DELETE("/linghua/mcp", handlerFn)
}

func isMCPNotification(req mcpRPCRequest) bool {
	return len(req.ID) == 0 || strings.TrimSpace(string(req.ID)) == "null"
}

func handleMCPRequest(c *gin.Context, svc *service.Service, user *model.User, token *service.ExternalAccessTokenView, req mcpRPCRequest) *mcpRPCResponse {
	if strings.HasPrefix(req.Method, "notifications/") {
		return nil
	}
	id := req.ID
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	okResp := func(result any) *mcpRPCResponse {
		if isMCPNotification(req) {
			return nil
		}
		return &mcpRPCResponse{JSONRPC: "2.0", ID: id, Result: result}
	}
	errResp := func(code int, msg string) *mcpRPCResponse {
		if isMCPNotification(req) {
			return nil
		}
		return &mcpRPCResponse{JSONRPC: "2.0", ID: id, Error: &mcpRPCError{Code: code, Message: msg}}
	}

	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &params)
		version := externalMCPProtocolDefault
		switch strings.TrimSpace(params.ProtocolVersion) {
		case "2024-11-05", "2025-03-26", "2025-06-18":
			version = strings.TrimSpace(params.ProtocolVersion)
		}
		brand := externalBrandName(svc)
		return okResp(map[string]any{
			"protocolVersion": version,
			"capabilities": map[string]any{
				"tools":     map[string]any{"listChanged": false},
				"resources": map[string]any{"listChanged": false},
			},
			"serverInfo": map[string]any{
				"name":    "linghua-tv",
				"title":   brand + " MCP Server",
				"version": externalMCPServerVersion,
			},
			"instructions": fmt.Sprintf("Connected to %s creative workspace. Call linghua_whoami and linghua_list_models before generating media, editing canvas nodes, or managing short drama projects.", brand),
		})

	case "ping":
		return okResp(map[string]any{})

	case "tools/list":
		defs := externalMCPTools()
		visible := make([]mcpToolDef, 0, len(defs))
		for _, tool := range defs {
			if token == nil || tool.scope == "" || token.HasScope(tool.scope) {
				visible = append(visible, tool)
			}
		}
		return okResp(map[string]any{"tools": visible})

	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || strings.TrimSpace(params.Name) == "" {
			return errResp(-32602, "tools/call 缺少有效的 name 参数")
		}
		data, callErr := dispatchExternalMCPTool(c, svc, user, token, strings.TrimSpace(params.Name), params.Arguments)
		if callErr != nil {
			return okResp(map[string]any{
				"content": []map[string]any{{"type": "text", "text": safeExternalMCPMessage(c, callErr)}},
				"isError": true,
			})
		}
		pretty, _ := json.MarshalIndent(data, "", "  ")
		return okResp(map[string]any{
			"content":           []map[string]any{{"type": "text", "text": string(pretty)}},
			"structuredContent": data,
			"isError":           false,
		})

	case "resources/list":
		resources := []map[string]any{}
		if token == nil || token.HasScope(service.ExternalScopeRead) {
			resources = append(resources,
				map[string]any{"uri": "linghua://whoami", "name": "Current Account & Credits", "mimeType": "application/json"},
				map[string]any{"uri": "linghua://models", "name": "Available AI Models & Pricing", "mimeType": "application/json"},
			)
		}
		if token == nil || token.HasScope(service.ExternalScopeCanvas) {
			resources = append(resources, map[string]any{"uri": "linghua://canvases", "name": "Canvas Projects", "mimeType": "application/json"})
		}
		if token == nil || token.HasScope(service.ExternalScopeDrama) {
			resources = append(resources, map[string]any{"uri": "linghua://dramas", "name": "Short Drama Projects", "mimeType": "application/json"})
		}
		return okResp(map[string]any{"resources": resources})

	case "resources/read":
		var params struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return errResp(-32602, "resources/read 缺少 uri 参数")
		}
		data, readErr := readExternalMCPResource(c, svc, user, token, strings.TrimSpace(params.URI))
		if readErr != nil {
			return errResp(-32002, safeExternalMCPMessage(c, readErr))
		}
		pretty, _ := json.MarshalIndent(data, "", "  ")
		return okResp(map[string]any{
			"contents": []map[string]any{
				{"uri": params.URI, "mimeType": "application/json", "text": string(pretty)},
			},
		})

	default:
		return errResp(-32601, "不支持的 MCP 方法："+req.Method)
	}
}

func safeExternalMCPMessage(c *gin.Context, err error) string {
	var appErr *kernel.AppError
	if errors.As(err, &appErr) && appErr != nil && strings.TrimSpace(appErr.Message) != "" {
		return appErr.Message
	}
	slog.Error("external mcp request failed", "path", c.Request.URL.Path, "error", err)
	return internalErrorMessage
}

func readExternalMCPResource(c *gin.Context, svc *service.Service, user *model.User, token *service.ExternalAccessTokenView, uri string) (any, error) {
	requireScope := func(scope string) error {
		if token != nil && !token.HasScope(scope) {
			return kernel.Forbidden(fmt.Sprintf("当前密钥缺少 %s 权限", scope))
		}
		return nil
	}
	switch uri {
	case "linghua://whoami":
		if err := requireScope(service.ExternalScopeRead); err != nil {
			return nil, err
		}
		return svc.ExternalCLIWhoAmI(user, token, requestOrigin(c))
	case "linghua://models":
		if err := requireScope(service.ExternalScopeRead); err != nil {
			return nil, err
		}
		return svc.ExternalCLIModels(user, "")
	case "linghua://canvases":
		if err := requireScope(service.ExternalScopeCanvas); err != nil {
			return nil, err
		}
		items, err := svc.ExternalCLICanvases(user)
		return map[string]any{"items": items}, err
	case "linghua://dramas":
		if err := requireScope(service.ExternalScopeDrama); err != nil {
			return nil, err
		}
		if err := svc.RequireFeature(service.FeatureShortDrama); err != nil {
			return nil, err
		}
		return svc.ListDramas(user.ID, service.DramaListRequest{Page: 1, PageSize: 20})
	default:
		return nil, kernel.NotFound(fmt.Sprintf("未知资源 URI：%s", uri))
	}
}

func isExternalMCPWriteTool(name string, rawArgs json.RawMessage) bool {
	switch name {
	case "linghua_whoami", "linghua_list_models", "linghua_get_model", "linghua_list_tasks", "linghua_get_task",
		"linghua_cancel_task", "linghua_list_assets", "linghua_list_resources", "linghua_get_resource",
		"linghua_list_canvases", "linghua_get_canvas",
		"linghua_list_dramas", "linghua_get_drama", "linghua_get_drama_episode",
		"linghua_list_drama_cast", "linghua_list_skills", "linghua_get_skill":
		return false
	case "linghua_control_drama":
		var args struct {
			Action string `json:"action"`
		}
		if json.Unmarshal(rawArgs, &args) == nil && strings.EqualFold(strings.TrimSpace(args.Action), "pause") {
			return false
		}
		return true
	default:
		return true
	}
}

func dispatchExternalMCPTool(c *gin.Context, svc *service.Service, user *model.User, token *service.ExternalAccessTokenView, name string, rawArgs json.RawMessage) (any, error) {
	if len(rawArgs) == 0 {
		rawArgs = json.RawMessage("{}")
	}
	if isExternalMCPWriteTool(name, rawArgs) {
		if err := svc.RequireStorageWritable(user.ID); err != nil {
			return nil, err
		}
	}
	requireScope := func(scope string) error {
		if token != nil && !token.HasScope(scope) {
			return kernel.Forbidden(fmt.Sprintf("当前接入密钥缺少 %s 权限，请在网页端重新创建包含该权限的密钥", scope))
		}
		return nil
	}
	decode := func(dst any) error {
		if err := json.Unmarshal(rawArgs, dst); err != nil {
			return kernel.BadAuthRequest("工具参数格式错误：" + err.Error())
		}
		return nil
	}

	switch name {
	case "linghua_whoami":
		if err := requireScope(service.ExternalScopeRead); err != nil {
			return nil, err
		}
		return svc.ExternalCLIWhoAmI(user, token, requestOrigin(c))

	case "linghua_list_models":
		if err := requireScope(service.ExternalScopeRead); err != nil {
			return nil, err
		}
		var args struct {
			Type      string `json:"type"`
			Query     string `json:"q"`
			ChannelID string `json:"channelId"`
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		return svc.ExternalCLISearchModels(user, args.Type, args.Query, args.ChannelID)

	case "linghua_get_model":
		if err := requireScope(service.ExternalScopeRead); err != nil {
			return nil, err
		}
		var args struct {
			ModelID   string `json:"modelId"`
			ChannelID string `json:"channelId"`
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		item, err := svc.ExternalCLIModel(user, args.ModelID, args.ChannelID)
		if err != nil {
			return nil, err
		}
		return gin.H{"model": item}, nil

	case "linghua_generate_media":
		if err := requireScope(service.ExternalScopeGenerate); err != nil {
			return nil, err
		}
		policy, policyErr := svc.RuntimePolicy()
		if policyErr != nil {
			return nil, policyErr
		}
		allowed, rlErr := allowRateLimit(c, "tasks:"+user.ID, policy.Request.TaskCreatePerMinute, time.Minute)
		if rlErr != nil {
			return nil, rlErr
		}
		if !allowed {
			return nil, service.RateLimited("任务提交过于频繁，请稍后再试")
		}
		var req service.ExternalCLIGenerateRequest
		if err := decode(&req); err != nil {
			return nil, err
		}
		req.TraceID = TraceID(c)
		req.RequestID = RequestID(c)
		task, err := svc.ExternalCLIGenerate(user, req)
		return map[string]any{"task": task}, err

	case "linghua_list_tasks":
		if err := requireScope(service.ExternalScopeRead); err != nil {
			return nil, err
		}
		var args struct {
			Limit      int    `json:"limit"`
			ActiveOnly bool   `json:"activeOnly"`
			ProjectID  string `json:"projectId"`
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		items, err := svc.ExternalCLITasks(user, args.Limit, args.ActiveOnly, args.ProjectID)
		return map[string]any{"items": items}, err

	case "linghua_get_task":
		if err := requireScope(service.ExternalScopeRead); err != nil {
			return nil, err
		}
		var args struct {
			TaskID string `json:"taskId"`
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		task, err := svc.ExternalCLITask(user, args.TaskID)
		return map[string]any{"task": task}, err

	case "linghua_cancel_task":
		if err := requireScope(service.ExternalScopeGenerate); err != nil {
			return nil, err
		}
		var args struct {
			TaskID string `json:"taskId"`
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		task, err := svc.CancelTask(c.Request.Context(), user.ID, args.TaskID)
		return map[string]any{"task": task}, err

	case "linghua_list_resources":
		if err := requireScope(service.ExternalScopeRead); err != nil {
			return nil, err
		}
		var args service.ExternalCLIResourceQuery
		if err := decode(&args); err != nil {
			return nil, err
		}
		return svc.ExternalCLIListResources(user, args)

	case "linghua_get_resource":
		if err := requireScope(service.ExternalScopeRead); err != nil {
			return nil, err
		}
		var args struct {
			ResourceID string `json:"resourceId"`
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		return svc.ExternalCLIGetResource(user, args.ResourceID)

	case "linghua_list_assets":
		if err := requireScope(service.ExternalScopeRead); err != nil {
			return nil, err
		}
		var args struct {
			Kind     string `json:"kind"`
			Query    string `json:"query"`
			Page     int    `json:"page"`
			PageSize int    `json:"pageSize"`
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		if args.Page <= 0 {
			args.Page = 1
		}
		if args.PageSize <= 0 || args.PageSize > 50 {
			args.PageSize = 20
		}
		return svc.UserAssetsPage(user.ID, args.Page, args.PageSize, service.UserAssetPageFilter{Kind: args.Kind, Query: args.Query})

	case "linghua_import_asset_url":
		if err := requireScope(service.ExternalScopeAssets); err != nil {
			return nil, err
		}
		policy, policyErr := svc.RuntimePolicy()
		if policyErr != nil {
			return nil, policyErr
		}
		allowed, rlErr := allowRateLimit(c, "resources-import:"+user.ID, policy.Request.ResourceImportPerMinute, time.Minute)
		if rlErr != nil {
			return nil, rlErr
		}
		if !allowed {
			return nil, service.RateLimited("素材导入过于频繁，请稍后再试")
		}
		var args struct {
			URL  string `json:"url"`
			Kind string `json:"kind"`
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		res, err := svc.ImportResourceURLContext(c.Request.Context(), user.ID, args.URL, args.Kind, 0, 0, 0)
		return map[string]any{"resource": res}, err

	case "linghua_list_canvases":
		if err := requireScope(service.ExternalScopeCanvas); err != nil {
			return nil, err
		}
		var args service.ExternalCLICanvasQuery
		if err := decode(&args); err != nil {
			return nil, err
		}
		return svc.ExternalCLIListCanvases(user, args)

	case "linghua_get_canvas":
		if err := requireScope(service.ExternalScopeCanvas); err != nil {
			return nil, err
		}
		var args struct {
			CanvasID string `json:"canvasId"`
			Mode     string `json:"mode"`
			NodeID   string `json:"nodeId"`
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		canvas, err := svc.ExternalCLIReadCanvas(user, args.CanvasID, args.Mode, args.NodeID)
		return map[string]any{"canvas": canvas}, err

	case "linghua_batch_canvas":
		if err := requireScope(service.ExternalScopeCanvas); err != nil {
			return nil, err
		}
		var args struct {
			CanvasID string `json:"canvasId"`
			service.ExternalCLICanvasBatchRequest
		}
		decoder := json.NewDecoder(bytes.NewReader(rawArgs))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&args); err != nil {
			return nil, kernel.BadAuthRequest("画布批量编辑参数格式错误")
		}
		return svc.ExternalCLIBatchCanvas(user, args.CanvasID, args.ExternalCLICanvasBatchRequest)

	case "linghua_create_canvas":
		if err := requireScope(service.ExternalScopeCanvas); err != nil {
			return nil, err
		}
		var req service.ExternalCLICreateCanvasRequest
		if err := decode(&req); err != nil {
			return nil, err
		}
		return svc.ExternalCLICreateCanvas(user, req)

	case "linghua_add_canvas_node":
		if err := requireScope(service.ExternalScopeCanvas); err != nil {
			return nil, err
		}
		var args struct {
			CanvasID string `json:"canvasId"`
			service.ExternalCLICanvasNodeInput
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		return svc.ExternalCLIAddCanvasNode(user, args.CanvasID, args.ExternalCLICanvasNodeInput)

	case "linghua_update_canvas_node":
		if err := requireScope(service.ExternalScopeCanvas); err != nil {
			return nil, err
		}
		var args struct {
			CanvasID string `json:"canvasId"`
			NodeID   string `json:"nodeId"`
			service.ExternalCLIUpdateCanvasNodeRequest
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		return svc.ExternalCLIUpdateCanvasNode(user, args.CanvasID, args.NodeID, args.ExternalCLIUpdateCanvasNodeRequest)

	case "linghua_delete_canvas_node":
		if err := requireScope(service.ExternalScopeCanvas); err != nil {
			return nil, err
		}
		var args struct {
			CanvasID string `json:"canvasId"`
			NodeID   string `json:"nodeId"`
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		return svc.ExternalCLIDeleteCanvasNode(user, args.CanvasID, args.NodeID)

	case "linghua_connect_canvas_nodes":
		if err := requireScope(service.ExternalScopeCanvas); err != nil {
			return nil, err
		}
		var args struct {
			CanvasID string `json:"canvasId"`
			service.ExternalCLICanvasConnectionInput
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		return svc.ExternalCLIAddCanvasConnection(user, args.CanvasID, args.ExternalCLICanvasConnectionInput)

	case "linghua_list_dramas":
		if err := requireScope(service.ExternalScopeDrama); err != nil {
			return nil, err
		}
		if err := svc.RequireFeature(service.FeatureShortDrama); err != nil {
			return nil, err
		}
		var args struct {
			Page     int    `json:"page"`
			PageSize int    `json:"pageSize"`
			Query    string `json:"query"`
			Status   string `json:"status"`
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		if args.Page <= 0 {
			args.Page = 1
		}
		if args.PageSize <= 0 || args.PageSize > 50 {
			args.PageSize = 20
		}
		return svc.ListDramas(user.ID, service.DramaListRequest{Page: args.Page, PageSize: args.PageSize, Query: args.Query, Status: args.Status})

	case "linghua_create_drama":
		if err := requireScope(service.ExternalScopeDrama); err != nil {
			return nil, err
		}
		var req service.ExternalCLICreateDramaRequest
		if err := decode(&req); err != nil {
			return nil, err
		}
		return svc.ExternalCLICreateDrama(user, req)

	case "linghua_get_drama":
		if err := requireScope(service.ExternalScopeDrama); err != nil {
			return nil, err
		}
		if err := svc.RequireFeature(service.FeatureShortDrama); err != nil {
			return nil, err
		}
		var args struct {
			DramaID string `json:"dramaId"`
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		return svc.DramaSummary(user.ID, args.DramaID)

	case "linghua_control_drama":
		if err := requireScope(service.ExternalScopeDrama); err != nil {
			return nil, err
		}
		if err := svc.RequireFeature(service.FeatureShortDrama); err != nil {
			return nil, err
		}
		var args struct {
			DramaID string `json:"dramaId"`
			Action  string `json:"action"`
			Scope   string `json:"scope"`
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		switch strings.ToLower(strings.TrimSpace(args.Action)) {
		case "start":
			return svc.SetDramaRunning(user.ID, args.DramaID, true)
		case "pause":
			return svc.SetDramaRunning(user.ID, args.DramaID, false)
		case "retry_failed", "retry":
			scope := strings.TrimSpace(args.Scope)
			if scope == "" {
				scope = "all"
			}
			return svc.RetryFailedDrama(user.ID, args.DramaID, scope)
		default:
			return nil, kernel.BadAuthRequest("action 必须是 start、pause 或 retry_failed")
		}

	case "linghua_add_drama_episode":
		if err := requireScope(service.ExternalScopeDrama); err != nil {
			return nil, err
		}
		if err := svc.RequireFeature(service.FeatureShortDrama); err != nil {
			return nil, err
		}
		var args struct {
			DramaID string `json:"dramaId"`
			service.AddDramaEpisodeRequest
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		return svc.AddDramaEpisode(user.ID, args.DramaID, args.AddDramaEpisodeRequest)

	case "linghua_get_drama_episode":
		if err := requireScope(service.ExternalScopeDrama); err != nil {
			return nil, err
		}
		if err := svc.RequireFeature(service.FeatureShortDrama); err != nil {
			return nil, err
		}
		var args struct {
			DramaID   string `json:"dramaId"`
			EpisodeID string `json:"episodeId"`
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		return svc.ExternalCLIDramaEpisodeDetail(user.ID, args.DramaID, args.EpisodeID)

	case "linghua_approve_drama_episode":
		if err := requireScope(service.ExternalScopeDrama); err != nil {
			return nil, err
		}
		if err := svc.RequireFeature(service.FeatureShortDrama); err != nil {
			return nil, err
		}
		var args struct {
			DramaID   string `json:"dramaId"`
			EpisodeID string `json:"episodeId"`
			service.ApproveDramaEpisodeRequest
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		return svc.ApproveDramaEpisode(user.ID, args.DramaID, args.EpisodeID, args.ApproveDramaEpisodeRequest)

	case "linghua_update_drama_shot":
		if err := requireScope(service.ExternalScopeDrama); err != nil {
			return nil, err
		}
		if err := svc.RequireFeature(service.FeatureShortDrama); err != nil {
			return nil, err
		}
		var args struct {
			DramaID string `json:"dramaId"`
			ShotID  string `json:"shotId"`
			service.UpdateDramaShotRequest
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		shot, err := svc.UpdateDramaShot(user.ID, args.DramaID, args.ShotID, args.UpdateDramaShotRequest)
		return map[string]any{"shot": shot}, err

	case "linghua_list_drama_cast":
		if err := requireScope(service.ExternalScopeDrama); err != nil {
			return nil, err
		}
		if err := svc.RequireFeature(service.FeatureShortDrama); err != nil {
			return nil, err
		}
		var args struct {
			DramaID string `json:"dramaId"`
			Kind    string `json:"kind"`
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		cast, err := svc.ExternalCLIDramaCasts(user.ID, args.DramaID, args.Kind)
		return map[string]any{"cast": cast}, err

	case "linghua_create_drama_cast":
		if err := requireScope(service.ExternalScopeDrama); err != nil {
			return nil, err
		}
		if err := svc.RequireFeature(service.FeatureShortDrama); err != nil {
			return nil, err
		}
		var args struct {
			DramaID string `json:"dramaId"`
			service.CreateDramaCastRequest
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		cast, err := svc.CreateDramaCast(user.ID, args.DramaID, args.CreateDramaCastRequest)
		return map[string]any{"cast": cast}, err

	case "linghua_update_drama_cast":
		if err := requireScope(service.ExternalScopeDrama); err != nil {
			return nil, err
		}
		if err := svc.RequireFeature(service.FeatureShortDrama); err != nil {
			return nil, err
		}
		var args struct {
			DramaID string `json:"dramaId"`
			CastID  string `json:"castId"`
			service.UpdateDramaCastRequest
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		cast, err := svc.UpdateDramaCast(user.ID, args.DramaID, args.CastID, args.UpdateDramaCastRequest)
		return map[string]any{"cast": cast}, err

	case "linghua_list_skills":
		if err := requireScope(service.ExternalScopeSkills); err != nil {
			return nil, err
		}
		var args struct {
			Scope    string `json:"scope"`
			Search   string `json:"search"`
			Page     int    `json:"page"`
			PageSize int    `json:"pageSize"`
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		if args.Page <= 0 {
			args.Page = 1
		}
		if args.PageSize <= 0 || args.PageSize > 50 {
			args.PageSize = 20
		}
		if strings.TrimSpace(args.Scope) == "" {
			args.Scope = "public"
		}
		return svc.Skills(user.ID, service.SkillListRequest{Page: args.Page, PageSize: args.PageSize, Scope: args.Scope, Search: args.Search, Sort: "popular"})

	case "linghua_get_skill":
		if err := requireScope(service.ExternalScopeSkills); err != nil {
			return nil, err
		}
		var args struct {
			SkillID string `json:"skillId"`
		}
		if err := decode(&args); err != nil {
			return nil, err
		}
		return svc.ExternalCLISkillDetail(user, args.SkillID)

	default:
		return nil, kernel.NotFound(fmt.Sprintf("未知工具：%s", name))
	}
}

func mcpObjSchema(properties map[string]any, required ...string) map[string]any {
	schema := map[string]any{
		"type":       "object",
		"properties": properties,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func mcpCanvasBatchSchema() map[string]any {
	text := map[string]any{"type": "string"}
	number := map[string]any{"type": "number"}
	fields := map[string]any{
		"title": text, "content": text, "prompt": text, "parentId": text, "resourceId": text,
		"x": number, "y": number, "width": number, "height": number,
		"metadata": map[string]any{"type": "object"},
	}
	node := maps.Clone(fields)
	node["id"], node["type"], node["connectFromNodeId"] = text, text, text
	connection := mcpObjSchema(map[string]any{
		"id": text, "fromNodeId": text, "toNodeId": text, "relation": text,
	}, "fromNodeId", "toNodeId")
	operation := func(kind string, props map[string]any, required ...string) map[string]any {
		props["type"] = map[string]any{"const": kind}
		schema := mcpObjSchema(props, append([]string{"type"}, required...)...)
		schema["additionalProperties"] = false
		return schema
	}
	items := map[string]any{"oneOf": []map[string]any{
		operation("create_node", map[string]any{"node": mcpObjSchema(node, "type")}, "node"),
		operation("update_node", map[string]any{"nodeId": text, "patch": mcpObjSchema(fields)}, "nodeId", "patch"),
		operation("delete_node", map[string]any{"nodeId": text}, "nodeId"),
		operation("create_connection", map[string]any{"connection": connection}, "connection"),
		operation("delete_connection", map[string]any{"connectionId": text}, "connectionId"),
	}}
	return mcpObjSchema(map[string]any{
		"canvasId":         text,
		"expectedRevision": map[string]any{"type": "integer", "minimum": 0},
		"operations":       map[string]any{"type": "array", "minItems": 1, "maxItems": 25, "items": items},
	}, "canvasId", "expectedRevision", "operations")
}

func externalMCPTools() []mcpToolDef {
	return []mcpToolDef{
		{
			Name:        "linghua_whoami",
			Description: "Get authenticated user profile, available credits balance, active token scopes, and model counts.",
			InputSchema: mcpObjSchema(map[string]any{}),
			scope:       service.ExternalScopeRead,
		},
		{
			Name:        "linghua_list_models",
			Description: "Search the account's models by name, key or ID. Returns channel-specific capability and pricing information.",
			InputSchema: mcpObjSchema(map[string]any{
				"type":      map[string]any{"type": "string", "enum": []string{"image", "video", "text", "audio"}, "description": "Optional capability filter."},
				"q":         map[string]any{"type": "string", "description": "Case-insensitive substring of the model's display name, modelKey or ID."},
				"channelId": map[string]any{"type": "string", "description": "Restrict results to this channel."},
			}),
			scope: service.ExternalScopeRead,
		},
		{
			Name:        "linghua_get_model",
			Description: "Read one model's supported options, defaults, availability and price tiers for the current account.",
			InputSchema: mcpObjSchema(map[string]any{
				"modelId":   map[string]any{"type": "string", "description": "Exact id returned by linghua_list_models."},
				"channelId": map[string]any{"type": "string", "description": "Require a match on this channel."},
			}, "modelId"),
			scope: service.ExternalScopeRead,
		},
		{
			Name:        "linghua_generate_media",
			Description: "Submit an image, video, text, or audio generation task. Returns a task object; poll linghua_get_task until status is succeeded.",
			InputSchema: mcpObjSchema(map[string]any{
				"type":             map[string]any{"type": "string", "enum": []string{"image", "video", "text", "audio"}},
				"prompt":           map[string]any{"type": "string"},
				"model":            map[string]any{"type": "string", "description": "Optional modelKey from linghua_list_models."},
				"channelId":        map[string]any{"type": "string"},
				"aspectRatio":      map[string]any{"type": "string", "description": "e.g. 16:9, 9:16, 1:1"},
				"resolution":       map[string]any{"type": "string", "description": "e.g. 1K, 2K, 1080p"},
				"duration":         map[string]any{"type": "integer", "description": "Video seconds, e.g. 5 or 10"},
				"generateAudio":    map[string]any{"type": "boolean"},
				"imageResourceIds": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"videoResourceIds": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"audioResourceIds": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"systemPrompt":     map[string]any{"type": "string"},
			}, "type", "prompt"),
			scope: service.ExternalScopeGenerate,
		},
		{
			Name:        "linghua_list_tasks",
			Description: "List recent generation tasks.",
			InputSchema: mcpObjSchema(map[string]any{
				"limit":      map[string]any{"type": "integer"},
				"activeOnly": map[string]any{"type": "boolean"},
				"projectId":  map[string]any{"type": "string"},
			}),
			scope: service.ExternalScopeRead,
		},
		{
			Name:        "linghua_get_task",
			Description: "Get task status, progress, text output, and downloadable resource IDs.",
			InputSchema: mcpObjSchema(map[string]any{
				"taskId": map[string]any{"type": "string"},
			}, "taskId"),
			scope: service.ExternalScopeRead,
		},
		{
			Name:        "linghua_cancel_task",
			Description: "Cancel a queued or running generation task.",
			InputSchema: mcpObjSchema(map[string]any{
				"taskId": map[string]any{"type": "string"},
			}, "taskId"),
			scope: service.ExternalScopeGenerate,
		},
		{
			Name:        "linghua_list_resources",
			Description: "List your uploaded and generated files, including files outside the asset library. Use a ready item's id as resourceId.",
			InputSchema: mcpObjSchema(map[string]any{
				"kind":     map[string]any{"type": "string", "enum": []string{"image", "video", "audio", "file"}},
				"page":     map[string]any{"type": "integer", "minimum": 1, "maximum": 100000},
				"pageSize": map[string]any{"type": "integer", "minimum": 1, "maximum": 50, "description": "Defaults to 20."},
			}),
			scope: service.ExternalScopeRead,
		},
		{
			Name:        "linghua_get_resource",
			Description: "Inspect the status, MIME type, size in bytes, dimensions and duration in milliseconds of a file by resourceId.",
			InputSchema: mcpObjSchema(map[string]any{
				"resourceId": map[string]any{"type": "string"},
			}, "resourceId"),
			scope: service.ExternalScopeRead,
		},
		{
			Name:        "linghua_list_assets",
			Description: "List user workspace assets.",
			InputSchema: mcpObjSchema(map[string]any{
				"kind":     map[string]any{"type": "string", "enum": []string{"image", "video", "audio"}},
				"query":    map[string]any{"type": "string"},
				"page":     map[string]any{"type": "integer"},
				"pageSize": map[string]any{"type": "integer"},
			}),
			scope: service.ExternalScopeRead,
		},
		{
			Name:        "linghua_import_asset_url",
			Description: "Import a remote media URL into the user's workspace resources and return its resourceId.",
			InputSchema: mcpObjSchema(map[string]any{
				"url":  map[string]any{"type": "string"},
				"kind": map[string]any{"type": "string", "enum": []string{"image", "video", "audio"}},
			}, "url"),
			scope: service.ExternalScopeAssets,
		},
		{
			Name:        "linghua_list_canvases",
			Description: "List canvases with node and connection counts. Omit all arguments for the original list. Supply q, page or pageSize to receive items, page, pageSize, total and hasMore.",
			InputSchema: mcpObjSchema(map[string]any{
				"q":        map[string]any{"type": "string", "description": "Search by canvas title."},
				"page":     map[string]any{"type": "integer", "minimum": 1, "maximum": maxQueryPage, "description": "Defaults to 1."},
				"pageSize": map[string]any{"type": "integer", "minimum": 1, "maximum": 50, "description": "Defaults to 20."},
			}),
			scope: service.ExternalScopeCanvas,
		},
		{
			Name:        "linghua_get_canvas",
			Description: "Read a full canvas by default. Use mode=summary for up to 120 node summaries and 200 connections, or nodeId alone for one complete node. Use the returned revision for batch edits.",
			InputSchema: mcpObjSchema(map[string]any{
				"canvasId": map[string]any{"type": "string"},
				"mode":     map[string]any{"type": "string", "enum": []string{"summary", "full"}},
				"nodeId":   map[string]any{"type": "string"},
			}, "canvasId"),
			scope: service.ExternalScopeCanvas,
		},
		{
			Name:        "linghua_batch_canvas",
			Description: "Apply 1–25 ordered canvas operations atomically. Supply the revision returned by linghua_get_canvas. On conflict, read the canvas again before revising the changes.",
			InputSchema: mcpCanvasBatchSchema(),
			scope:       service.ExternalScopeCanvas,
		},
		{
			Name:        "linghua_create_canvas",
			Description: "Create a new canvas project with optional initial nodes and connections.",
			InputSchema: mcpObjSchema(map[string]any{
				"title": map[string]any{"type": "string"},
				"nodes": map[string]any{
					"type": "array",
					"items": mcpObjSchema(map[string]any{
						"id":         map[string]any{"type": "string"},
						"type":       map[string]any{"type": "string", "enum": []string{"text", "image", "video", "audio", "script", "frame"}},
						"title":      map[string]any{"type": "string"},
						"x":          map[string]any{"type": "number"},
						"y":          map[string]any{"type": "number"},
						"content":    map[string]any{"type": "string"},
						"prompt":     map[string]any{"type": "string"},
						"resourceId": map[string]any{"type": "string"},
					}),
				},
				"connections": map[string]any{
					"type": "array",
					"items": mcpObjSchema(map[string]any{
						"fromNodeId": map[string]any{"type": "string"},
						"toNodeId":   map[string]any{"type": "string"},
					}, "fromNodeId", "toNodeId"),
				},
			}, "title"),
			scope: service.ExternalScopeCanvas,
		},
		{
			Name:        "linghua_add_canvas_node",
			Description: "Add a node (text/image/video/audio/script/frame) to an existing canvas, optionally binding a resourceId and connecting from an upstream node.",
			InputSchema: mcpObjSchema(map[string]any{
				"canvasId":          map[string]any{"type": "string"},
				"type":              map[string]any{"type": "string", "enum": []string{"text", "image", "video", "audio", "script", "frame"}},
				"title":             map[string]any{"type": "string"},
				"x":                 map[string]any{"type": "number"},
				"y":                 map[string]any{"type": "number"},
				"width":             map[string]any{"type": "number"},
				"height":            map[string]any{"type": "number"},
				"content":           map[string]any{"type": "string"},
				"prompt":            map[string]any{"type": "string"},
				"resourceId":        map[string]any{"type": "string"},
				"connectFromNodeId": map[string]any{"type": "string"},
			}, "canvasId", "type"),
			scope: service.ExternalScopeCanvas,
		},
		{
			Name:        "linghua_update_canvas_node",
			Description: "Edit an existing canvas node's title, position, size, content, prompt, resourceId, or metadata.",
			InputSchema: mcpObjSchema(map[string]any{
				"canvasId":   map[string]any{"type": "string"},
				"nodeId":     map[string]any{"type": "string"},
				"title":      map[string]any{"type": "string"},
				"x":          map[string]any{"type": "number"},
				"y":          map[string]any{"type": "number"},
				"width":      map[string]any{"type": "number"},
				"height":     map[string]any{"type": "number"},
				"content":    map[string]any{"type": "string"},
				"prompt":     map[string]any{"type": "string"},
				"resourceId": map[string]any{"type": "string"},
			}, "canvasId", "nodeId"),
			scope: service.ExternalScopeCanvas,
		},
		{
			Name:        "linghua_delete_canvas_node",
			Description: "Delete a node and its attached connections from a canvas.",
			InputSchema: mcpObjSchema(map[string]any{
				"canvasId": map[string]any{"type": "string"},
				"nodeId":   map[string]any{"type": "string"},
			}, "canvasId", "nodeId"),
			scope: service.ExternalScopeCanvas,
		},
		{
			Name:        "linghua_connect_canvas_nodes",
			Description: "Create a directed connection between two nodes on a canvas.",
			InputSchema: mcpObjSchema(map[string]any{
				"canvasId":   map[string]any{"type": "string"},
				"fromNodeId": map[string]any{"type": "string"},
				"toNodeId":   map[string]any{"type": "string"},
			}, "canvasId", "fromNodeId", "toNodeId"),
			scope: service.ExternalScopeCanvas,
		},
		{
			Name:        "linghua_list_dramas",
			Description: "List user short drama projects.",
			InputSchema: mcpObjSchema(map[string]any{
				"page":     map[string]any{"type": "integer"},
				"pageSize": map[string]any{"type": "integer"},
				"query":    map[string]any{"type": "string"},
				"status":   map[string]any{"type": "string"},
			}),
			scope: service.ExternalScopeDrama,
		},
		{
			Name:        "linghua_create_drama",
			Description: "Create a new short drama project from sourceText or chapters using recommended settings preset.",
			InputSchema: mcpObjSchema(map[string]any{
				"name":         map[string]any{"type": "string"},
				"sourceText":   map[string]any{"type": "string", "description": "Plain story/script text (automatically wrapped as chapter 1 if chapters is omitted)."},
				"sourceFormat": map[string]any{"type": "string", "enum": []string{"novel", "script", "storyboard"}},
				"start":        map[string]any{"type": "boolean", "description": "If true, immediately start production; default false (save as draft)."},
			}, "name"),
			scope: service.ExternalScopeDrama,
		},
		{
			Name:        "linghua_get_drama",
			Description: "Get short drama project summary, episodes, chapters, status, and budget usage.",
			InputSchema: mcpObjSchema(map[string]any{
				"dramaId": map[string]any{"type": "string"},
			}, "dramaId"),
			scope: service.ExternalScopeDrama,
		},
		{
			Name:        "linghua_control_drama",
			Description: "Start, pause, or retry failed jobs on a short drama project.",
			InputSchema: mcpObjSchema(map[string]any{
				"dramaId": map[string]any{"type": "string"},
				"action":  map[string]any{"type": "string", "enum": []string{"start", "pause", "retry_failed"}},
				"scope":   map[string]any{"type": "string", "description": "Optional retry scope when action=retry_failed (default all)."},
			}, "dramaId", "action"),
			scope: service.ExternalScopeDrama,
		},
		{
			Name:        "linghua_add_drama_episode",
			Description: "Append or insert a new episode into a short drama project.",
			InputSchema: mcpObjSchema(map[string]any{
				"dramaId":      map[string]any{"type": "string"},
				"title":        map[string]any{"type": "string"},
				"text":         map[string]any{"type": "string"},
				"sourceFormat": map[string]any{"type": "string", "enum": []string{"novel", "script", "storyboard"}},
			}, "dramaId", "title", "text"),
			scope: service.ExternalScopeDrama,
		},
		{
			Name:        "linghua_get_drama_episode",
			Description: "Get short drama episode details including script, storyboard segments, and shots.",
			InputSchema: mcpObjSchema(map[string]any{
				"dramaId":   map[string]any{"type": "string"},
				"episodeId": map[string]any{"type": "string", "description": "Exact episode ID or a 1-based episode number as a string. Use the returned episode.id for writes."},
			}, "dramaId", "episodeId"),
			scope: service.ExternalScopeDrama,
		},
		{
			Name:        "linghua_approve_drama_episode",
			Description: "Approve an episode stage to advance short drama production.",
			InputSchema: mcpObjSchema(map[string]any{
				"dramaId":   map[string]any{"type": "string"},
				"episodeId": map[string]any{"type": "string"},
			}, "dramaId", "episodeId"),
			scope: service.ExternalScopeDrama,
		},
		{
			Name:        "linghua_update_drama_shot",
			Description: "Edit a storyboard shot's dialogue, speaker, action, camera, shotSize, imagePrompt, videoPrompt, or durationSeconds.",
			InputSchema: mcpObjSchema(map[string]any{
				"dramaId":         map[string]any{"type": "string"},
				"shotId":          map[string]any{"type": "string"},
				"speaker":         map[string]any{"type": "string"},
				"dialogue":        map[string]any{"type": "string"},
				"action":          map[string]any{"type": "string"},
				"shotSize":        map[string]any{"type": "string"},
				"camera":          map[string]any{"type": "string"},
				"imagePrompt":     map[string]any{"type": "string"},
				"videoPrompt":     map[string]any{"type": "string"},
				"transition":      map[string]any{"type": "string"},
				"durationSeconds": map[string]any{"type": "number"},
			}, "dramaId", "shotId"),
			scope: service.ExternalScopeDrama,
		},
		{
			Name:        "linghua_list_drama_cast",
			Description: "List characters, scenes, and props (cast) for a short drama project.",
			InputSchema: mcpObjSchema(map[string]any{
				"dramaId": map[string]any{"type": "string"},
				"kind":    map[string]any{"type": "string", "enum": []string{"character", "scene", "prop"}},
			}, "dramaId"),
			scope: service.ExternalScopeDrama,
		},
		{
			Name:        "linghua_create_drama_cast",
			Description: "Create a character, scene, or prop setting in a short drama project.",
			InputSchema: mcpObjSchema(map[string]any{
				"dramaId":     map[string]any{"type": "string"},
				"kind":        map[string]any{"type": "string", "enum": []string{"character", "scene", "prop"}},
				"name":        map[string]any{"type": "string"},
				"appearance":  map[string]any{"type": "string"},
				"description": map[string]any{"type": "string"},
				"imagePrompt": map[string]any{"type": "string"},
			}, "dramaId", "kind", "name"),
			scope: service.ExternalScopeDrama,
		},
		{
			Name:        "linghua_update_drama_cast",
			Description: "Update an existing character, scene, or prop setting in a short drama project.",
			InputSchema: mcpObjSchema(map[string]any{
				"dramaId":     map[string]any{"type": "string"},
				"castId":      map[string]any{"type": "string"},
				"name":        map[string]any{"type": "string"},
				"appearance":  map[string]any{"type": "string"},
				"description": map[string]any{"type": "string"},
				"imagePrompt": map[string]any{"type": "string"},
			}, "dramaId", "castId"),
			scope: service.ExternalScopeDrama,
		},
		{
			Name:        "linghua_list_skills",
			Description: "Search platform and personal skills.",
			InputSchema: mcpObjSchema(map[string]any{
				"scope":  map[string]any{"type": "string", "enum": []string{"public", "mine", "added"}},
				"search": map[string]any{"type": "string"},
			}),
			scope: service.ExternalScopeSkills,
		},
		{
			Name:        "linghua_get_skill",
			Description: "Read a platform skill's metadata, files list, and SKILL.md content.",
			InputSchema: mcpObjSchema(map[string]any{
				"skillId": map[string]any{"type": "string"},
			}, "skillId"),
			scope: service.ExternalScopeSkills,
		},
	}
}
