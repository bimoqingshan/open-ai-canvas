package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"yingce/backend/internal/imagebilling"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"

	"gorm.io/gorm"
)

var errCloudAgentStepTokenBudget = BadAuthRequest("模型调用报价超过本轮 Agent 积分上限，尚未创建任务或扣费")

// Internal admission constraints are not JSON fields. Callers cannot select a
// task ID or bypass the quoted-charge ceiling through the public tasks API.
type taskAdmission struct {
	ID           string
	MaxCharge    int64
	AgentRunID   string
	GenerationID string
	ApprovalID   string
	NonBillable  bool
}

// CreateTask 收敛任务进入系统前的 admission 流程：输入标准化、逻辑模型路由、
// 能力/额度校验和持久化。执行阶段由 worker 与 provider 相关模块负责。
// CreateTask 校验并创建一条生成任务。
// 这是常规模型生成任务的写入口：客户端只提交创作意图，模型、渠道、协议和计价信息必须由服务端目录重新解析，
// 以保证“可展示的模型”与“实际执行及扣费的模型”来自同一份有效配置。
func (s *Service) CreateTask(userID string, req CreateTaskRequest) (*model.Task, error) {
	req.Operation = strings.TrimSpace(req.Operation)
	if req.admission == nil && (strings.HasPrefix(strings.ToLower(req.Operation), "cloud_agent") || taskInputHasNonNilFold(req.Input, "cloudAgent")) {
		return nil, BadAuthRequest("Agent 任务必须通过 Agent 接口创建")
	}
	if req.admission == nil && req.creationPrepare == nil && taskInputHasNonNilFold(req.Input, "agentRequests") {
		return nil, BadAuthRequest("普通生成任务不允许携带独立模型协议请求")
	}
	if s.IsDraining() {
		return nil, &AppError{Status: 503, Code: 503, Message: "服务正在维护，暂不接受新的生成任务", Retryable: true}
	}
	ownerKey := strings.TrimSpace(req.ownerKey)
	if ownerKey == "" {
		ownerKey = userID
	}
	prompt := strings.TrimSpace(req.Prompt)
	taskType := strings.TrimSpace(req.Type)
	if err := validateTaskType(taskType); err != nil {
		return nil, err
	}
	normalizedInput, err := normalizeTaskInput(req.Input)
	if err != nil {
		return nil, err
	}
	replay := isTextReplayTaskRequest(normalizedInput)
	if taskType == "text" && !replay {
		return nil, BadAuthRequest(textGenerationTypeMessage)
	}
	if err := validateTaskGenerationModes(normalizedInput, taskType, replay); err != nil {
		return nil, err
	}
	layeredGeneration, err := taskInputRequestsLayeredGeneration(normalizedInput)
	if err != nil {
		return nil, err
	}
	if layeredGeneration {
		// 分层规格是执行合同，不信任调用方是否同步了顶层 operation。
		req.Operation = ImageOperationLayeredGeneration
	}
	draftBinding, err := s.prepareVideoDraftTask(ownerKey, &req, normalizedInput)
	if err != nil {
		return nil, err
	}
	// 样片转成片会替换参考素材，必须对最终进入选价、能力校验和计费的引用做校正。
	if err := s.applyStoredReferenceMediaMetadata(ownerKey, normalizedInput); err != nil {
		return nil, err
	}
	if err := s.requireTaskGenerationFeatures(userID, req.ProjectID, taskType, req.Operation, req.workbenchKind, normalizedInput); err != nil {
		return nil, err
	}
	prompt, err = s.prepareEcommerceWorkbenchTask(userID, normalizedInput, prompt)
	if err != nil {
		return nil, err
	}
	if metadata, ok := normalizedInput["metadata"].(map[string]any); ok && stringValue(metadata["source"]) == "ecommerce-agent" {
		stage := stringValue(metadata["stage"])
		if stage == "planning" || stage == "creative-directions" || stage == "product-understanding" {
			setting, settingErr := s.EcommerceAgentSetting()
			if settingErr != nil {
				return nil, settingErr
			}
			if stage == "planning" {
				if !ecommerceTaskUsesModel(setting.planningRef(), req.LogicalModelID, normalizedInput) {
					return nil, InvalidModelSelection("电商 Agent 策划模型已由管理员更新，请刷新页面后重试")
				}
			} else if !ecommerceTaskUsesModel(setting.visionRef(), req.LogicalModelID, normalizedInput) {
				return nil, InvalidModelSelection("电商 Agent 识图模型已由管理员更新，请刷新页面后重试")
			}
			// 工作台走通用任务队列，阶段思考意图同模型一样由后台配置决定，不能信任客户端覆盖。
			thinking := setting.VisionThinkingLevel
			if stage == "planning" {
				thinking = setting.ThinkingLevel
			}
			options, _ := normalizedInput["textOptions"].(map[string]any)
			if options == nil {
				options = map[string]any{}
			}
			options["thinkingLevel"] = defaultString(strings.TrimSpace(thinking), ThinkingIntentAuto)
			normalizedInput["textOptions"] = options
		}
	}
	// 视频处理（kind=processing）以源视频为主体，不要求 prompt；提示词由服务端生成，
	// 源时长、帧率档和处理参数在这里按资源记录与后台配置重算。
	processing, err := s.prepareVideoProcessingTask(ownerKey, normalizedInput)
	if err != nil {
		return nil, err
	}
	if processing != nil {
		prompt = processing.Prompt
		normalizedInput["prompt"] = prompt
	}
	if prompt == "" {
		return nil, errors.New("prompt is required")
	}
	// 音频执行器在输入提示词为空时使用任务提示词，路由与长度校验也应看到同一份正文。
	if inputPrompt, ok := normalizedInput["prompt"].(string); normalizedInput["mode"] == "audio" && (normalizedInput["prompt"] == nil || (ok && strings.TrimSpace(inputPrompt) == "")) {
		normalizedInput["prompt"] = prompt
	}
	// Fail admission before queueing or charging; the worker validates again in
	// case a tool is deleted or its visibility changes while queued.
	toolMode, _ := normalizedInput["mode"].(string)
	if toolMode == "" {
		if strings.HasPrefix(taskType, "video_") || taskType == "canvas_video" {
			toolMode = "video"
		} else if taskType == "canvas_image" {
			toolMode = "image"
		}
	}
	if _, err := s.ResolveToolMentionTokens(userID, toolMode, prompt); err != nil {
		return nil, err
	}
	if inputPrompt, ok := normalizedInput["prompt"].(string); ok && inputPrompt != prompt {
		if _, err := s.ResolveToolMentionTokens(userID, toolMode, inputPrompt); err != nil {
			return nil, err
		}
	}

	var routed *RoutedModel
	logicalModelID := strings.TrimSpace(req.LogicalModelID)
	workflowProviderTask := taskInputUsesWorkflowProvider(normalizedInput)
	if err := normalizeVoiceSelection(normalizedInput, ownerKey == userID && !workflowProviderTask); err != nil {
		return nil, err
	}
	frontendEnabled := false
	if workflowProviderTask {
		config, _ := normalizedInput["config"].(map[string]any)
		if err := s.RequireWorkflowPluginForUser(userID, strings.TrimSpace(fmt.Sprint(config["interfaceType"]))); err != nil {
			return nil, err
		}
	} else {
		// 工作流是独立执行器；普通模型仍严格使用主线的目录和路由校验。
		frontendEnabled, err = s.FeatureEnabled(FeatureFrontendModels)
		if err != nil {
			return nil, err
		}
	}

	if !workflowProviderTask {
		routed, normalizedInput, err = s.resolveTaskModelSelection(userID, normalizedInput, logicalModelID, taskType, req.Operation, frontendEnabled)
		if err != nil {
			return nil, err
		}
		if err := s.validateVoiceSelection(userID, normalizedInput); err != nil {
			return nil, err
		}
	}

	if strings.HasPrefix(taskType, "video_") && !hasExecutableProviderVideoConfig(normalizedInput) {
		if mode, _ := normalizedInput["mode"].(string); mode != "video" {
			return nil, errors.New("视频任务必须使用 video 模式")
		}
		return nil, errors.New("视频任务缺少可执行的模型配置")
	}
	if containsInlineMediaDataURL(normalizedInput) {
		return nil, BadAuthRequest("任务输入不能包含内嵌媒体，请先上传到资源存储")
	}
	if containsNonDataMediaDataURL(normalizedInput) {
		return nil, BadAuthRequest("参考素材 dataUrl 仅支持 data: 内嵌数据")
	}
	// 前端自管的文本持久化任务：直连模型生成、增量上报 text-deltas，不排入 worker 队列生成。
	if replay {
		if req.creationPrepare != nil {
			return nil, BadAuthRequest("该任务入口不支持文本持久化回放模式")
		}
		if capabilityFromTaskType(taskType) != "text" {
			return nil, BadAuthRequest("仅文本任务支持文本持久化回放模式")
		}
		return s.createTextReplayTask(ownerKey, req, normalizedInput)
	}
	if err := s.requireCustomChannelsForTaskInput(normalizedInput); err != nil {
		return nil, err
	}
	if err := s.ValidateTaskCapability(normalizedInput); err != nil {
		return nil, err
	}
	policy, err := s.RuntimePolicy()
	if err != nil {
		return nil, err
	}
	activeTasks, err := s.repo.ActiveTaskCountForUser(ownerKey)
	if err != nil {
		return nil, err
	}
	if activeTasks >= int64(policy.Task.ActiveTaskLimit) {
		return nil, BadAuthRequest(fmt.Sprintf("同时排队或运行的任务最多 %d 个，请等待已有任务完成", policy.Task.ActiveTaskLimit))
	}
	// 媒体任务在扣费和调用上游前确认账号文件容量，避免容量已满仍然计费却无法回存产物。
	// 调用方已持锁时走不加锁的版本；这里不能再抢同一把 storageMu。
	var capacityErr error
	if req.callerHoldsStorageMu {
		capacityErr = s.requireStoredFileCapacityWhileLocked(ownerKey, taskType, policy)
	} else {
		capacityErr = s.requireStoredFileCapacityForTask(ownerKey, taskType, policy)
	}
	if capacityErr != nil {
		return nil, capacityErr
	}
	workbenchKind := req.workbenchKind
	if workbenchKind == "" {
		workbenchKind = workbenchKindFromTaskInput(normalizedInput, taskType)
	}
	task := model.Task{ID: newID(), UserID: userID, TraceID: req.TraceID, RequestID: req.RequestID, ProjectID: req.ProjectID, Type: taskType, WorkbenchKind: workbenchKind, Status: model.TaskStatusQueued, Stage: "等待队列调度", Progress: 5, Prompt: prompt, Operation: req.Operation, Provider: req.Provider, Model: req.Model}
	if req.admission == nil && req.creationPrepare == nil {
		if key := strings.TrimSpace(req.IdempotencyKey); key != "" {
			if len(key) > 160 {
				return nil, BadAuthRequest("幂等标识长度不能超过 160 个字符")
			}
			identity := sha256.Sum256([]byte("personal\x00" + ownerKey + "\x00" + key))
			task.ID = hex.EncodeToString(identity[:16])
			canonical, marshalErr := json.Marshal(struct {
				Type           string         `json:"type"`
				Operation      string         `json:"operation"`
				Prompt         string         `json:"prompt"`
				ProjectID      string         `json:"projectId"`
				LogicalModelID string         `json:"logicalModelId"`
				Provider       string         `json:"provider"`
				Model          string         `json:"model"`
				WorkbenchKind  string         `json:"workbenchKind"`
				Input          map[string]any `json:"input"`
			}{
				Type:           taskType,
				Operation:      req.Operation,
				Prompt:         prompt,
				ProjectID:      req.ProjectID,
				LogicalModelID: req.LogicalModelID,
				Provider:       req.Provider,
				Model:          req.Model,
				WorkbenchKind:  workbenchKind,
				Input:          normalizedInput,
			})
			if marshalErr != nil {
				return nil, fmt.Errorf("序列化任务幂等摘要失败：%w", marshalErr)
			}
			sum := sha256.Sum256(canonical)
			task.SubmissionHash = hex.EncodeToString(sum[:])
			if saved, lookupErr := s.repo.TaskForUser(ownerKey, task.ID); lookupErr == nil {
				if saved.SubmissionHash != task.SubmissionHash {
					return nil, NewAppError(http.StatusConflict, "同一幂等标识已用于不同的生成参数")
				}
				return taskForOutput(*saved), nil
			} else if !errors.Is(lookupErr, gorm.ErrRecordNotFound) {
				return nil, lookupErr
			}
		}
	}
	var selected *model.ChannelModel
	if routed != nil {
		selected = &routed.ChannelModel
	}
	task.ProtocolBindingJSON, err = s.captureTaskProtocolBinding(normalizedInput, selected)
	if err != nil {
		return nil, err
	}
	if draftBinding != nil {
		if err := requireSameVideoDraftBinding(*draftBinding, task.ProtocolBindingJSON); err != nil {
			return nil, err
		}
	}
	if req.admission != nil {
		task.ID = req.admission.ID
		task.AgentRunID = req.admission.AgentRunID
		task.GenerationID = req.admission.GenerationID
		task.ApprovalID = req.admission.ApprovalID
	}
	if routed != nil {
		task.LogicalModelID = routed.LogicalModel.ID
		task.LogicalModelRevisionID = routed.Revision.ID
		task.RouteID = routed.Route.ID
		task.ChannelModelID = routed.ChannelModel.ID
		task.RouteRun = 1
		task.Model = routed.LogicalModel.Code
		task.Provider = "managed"
	}
	if err := s.ensureTaskProjectActive(userID, req.ProjectID); err != nil {
		return nil, err
	}
	// Agent roots are durable control-plane carriers, not model calls. They
	// must not reserve credits or enter the worker queue; Pi creates the
	// billable cloud_agent_step task for each actual model request instead.
	if req.admission != nil && req.admission.NonBillable && !s.legacyCloudAgentRootTask {
		if err := s.protectTaskSecrets(normalizedInput); err != nil {
			return nil, err
		}
		inputJSON, err := json.Marshal(normalizedInput)
		if err != nil {
			return nil, fmt.Errorf("序列化任务输入失败：%w", err)
		}
		task.Status = model.TaskStatusTextReplay
		task.Stage = "Agent 控制面载体"
		task.Progress = 0
		task.InputJSON = string(inputJSON)
		if err := s.createTaskWithinStorageQuota(&task, nil, policy); err != nil {
			return nil, err
		}
		return taskForOutput(task), nil
	}
	billingOrder, err := s.taskBillingOrderForOwner(userID, ownerKey, &task, normalizedInput)
	if err != nil {
		return nil, err
	}
	if req.admission != nil && billingOrder != nil {
		if billingOrder.AmountMicrocredits > req.admission.MaxCharge {
			if req.Operation == cloudAgentStepOperation && billingOrder.BillingMode == "token" {
				return nil, errCloudAgentStepTokenBudget
			}
			return nil, BadAuthRequest(errCloudAgentStepTokenBudget.Message)
		}
		switch billingOrder.BillingMode {
		case "fixed_request", "per_second", "token", imagebilling.Mode:
			billingOrder.ChargeLimitSet = true
			billingOrder.ChargeLimitMicrocredits = billingOrder.AmountMicrocredits
			task.AuthorizedChargeMicrocredits = billingOrder.AmountMicrocredits
		default:
			return nil, BadAuthRequest("Agent 暂不支持当前模型计费方式")
		}
	}
	if req.creationPrepare != nil {
		encoded, encodeErr := json.Marshal(normalizedInput)
		if encodeErr != nil {
			return nil, encodeErr
		}
		task.InputJSON = string(encoded)
		req.creationPrepare.Order = billingOrder
		return &task, nil
	}
	if err := s.protectTaskSecrets(normalizedInput); err != nil {
		return nil, err
	}
	inputJSON, err := json.Marshal(normalizedInput)
	if err != nil {
		return nil, fmt.Errorf("序列化任务输入失败：%w", err)
	}
	task.InputJSON = string(inputJSON)
	if billingOrder != nil {
		task.BillingOrderID = billingOrder.ID
	}
	err = s.createTaskWithinStorageQuota(&task, billingOrder, policy)
	if err != nil && task.SubmissionHash != "" {
		if saved, lookupErr := s.repo.TaskForUser(ownerKey, task.ID); lookupErr == nil {
			if saved.SubmissionHash != task.SubmissionHash {
				return nil, NewAppError(http.StatusConflict, "同一幂等标识已用于不同的生成参数")
			}
			return taskForOutput(*saved), nil
		}
	}
	if errors.Is(err, repository.ErrActiveTaskLimit) {
		return nil, BadAuthRequest(fmt.Sprintf("同时排队或运行的任务最多 %d 个，请等待已有任务完成", policy.Task.ActiveTaskLimit))
	}
	var poolErr *repository.InsufficientPoolCreditsError
	if errors.As(err, &poolErr) {
		return nil, BadAuthRequest(poolErr.Error())
	}
	if errors.Is(err, repository.ErrInsufficientCredits) {
		return nil, BadAuthRequest("积分不足，请先使用兑换码充值")
	}
	if errors.Is(err, repository.ErrLogicalModelUnavailable) {
		return nil, BadAuthRequest("所选模型已停用、归档或配置已更新，请重新选择")
	}
	if err != nil {
		return nil, err
	}
	s.recordActivity(userID, "task", 1)
	_ = s.log(userID, task.ID, "info", "任务已进入队列", "")
	if req.admission == nil {
		// 用户直接在节点上生成时，关闭 Agent 对同一节点仍在等待的生成审批。
		s.supersedeCloudAgentApprovalsForNodeTask(userID, &task, normalizedInput)
	}
	return taskForOutput(task), nil
}

func (s *Service) applyStoredReferenceMediaMetadata(ownerKey string, input map[string]any) error {
	type reference struct {
		id    string
		index int
		media map[string]any
	}
	var refs []reference
	var ids []string
	for _, field := range []string{"referenceImages", "referenceVideos", "referenceAudios"} {
		list, _ := input[field].([]any)
		for i, raw := range list {
			media, _ := raw.(map[string]any)
			id, stored := strings.CutPrefix(strings.TrimSpace(stringValue(media["storageKey"])), "resource:")
			if !stored {
				continue
			}
			id = strings.TrimSpace(id)
			if id == "" {
				return BadAuthRequest(fmt.Sprintf("第 %d 个参考素材缺少资源 ID", i+1))
			}
			refs = append(refs, reference{id: id, index: i + 1, media: media})
			ids = append(ids, id)
		}
	}
	if len(refs) == 0 {
		return nil
	}
	resources, err := loadResolvedResourcesForUserIDs(s.repo, ownerKey, ids)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		resource := resources[ref.id]
		if resource == nil {
			// 官方素材和已下架的历史引用沿用实际生成时的读取权限。
			resource, err = s.officialResourceForUser(ownerKey, ref.id)
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return BadAuthRequest(fmt.Sprintf("第 %d 个参考素材不存在或不属于当前账号", ref.index))
			}
			if err != nil {
				return err
			}
			resources[ref.id] = resource
		}
		if resource.Status != model.ResourceStatusReady {
			return BadAuthRequest(fmt.Sprintf("第 %d 个参考素材尚未就绪", ref.index))
		}
		// 未知时长也要覆盖客户端值，让报价按未知时长预留，实际计费仍需实测。
		ref.media["storageKey"] = "resource:" + ref.id
		ref.media["bytes"] = resource.Size
		ref.media["durationMs"] = resource.DurationMs
		if resource.Width > 0 && resource.Height > 0 {
			ref.media["width"] = resource.Width
			ref.media["height"] = resource.Height
		}
		if strings.TrimSpace(stringValue(ref.media["mimeType"])) == "" {
			ref.media["mimeType"] = resource.MimeType
		}
	}
	return nil
}

// Admission uses server-owned workbench identity and an owned ecommerce project.
// Client metadata can request a stricter gate, but cannot grant an exemption.
func (s *Service) requireTaskGenerationFeatures(userID, projectID, taskType, operation, workbenchKind string, input map[string]any) error {
	metadata, _ := input["metadata"].(map[string]any)
	ecommerceID := strings.TrimSpace(stringValue(metadata["ecommerceProjectId"]))
	ecommerce := false
	if ecommerceID != "" {
		if _, err := s.repo.EcommerceProject(userID, ecommerceID); err != nil {
			return NotFound("电商项目不存在")
		}
		ecommerce = true
	}
	if projectID = strings.TrimSpace(projectID); projectID != "" && projectID != ecommerceID {
		if _, err := s.repo.EcommerceProject(userID, projectID); err == nil {
			ecommerce = true
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
	}
	if stringValue(metadata["source"]) == "ecommerce-agent" && !ecommerce {
		return BadAuthRequest("电商任务必须关联当前用户的电商项目")
	}
	if ecommerce {
		if err := s.RequireFeature(FeatureEcommerce); err != nil {
			return err
		}
	}
	if workbenchKind == "" {
		workbenchKind = workbenchKindFromTaskInput(input, taskType)
	}
	if !ecommerce && workbenchKind == "" {
		return nil
	}
	// The provider dispatches by mode; type and persisted kind are additional
	// evidence so a mismatched public request cannot weaken media admission.
	if isVideoTaskType(taskType) || stringValue(input["mode"]) == "video" || workbenchKind == WorkbenchKindVideo {
		if ecommerce {
			if err := s.RequireFeature(FeatureEcommerceVideo); err != nil {
				return err
			}
		}
		return s.RequireFeature(FeatureVideoWorkbench)
	}
	if taskType == "canvas_image" || stringValue(input["mode"]) == "image" || workbenchKind == WorkbenchKindImage {
		return s.RequireFeature(FeatureImageWorkbench)
	}
	return nil
}

// resolveTaskModelSelection 根据请求实际携带的模型选择决定路由方式。
// 显式系统渠道和用户自定义渠道请求不能被全局前台模型开关误判；
// 它们仍分别进入系统目录校验或自定义渠道的功能、能力与安全校验。
func (s *Service) resolveTaskModelSelection(userID string, input map[string]any, logicalModelID string, taskType string, operation string, frontendEnabled bool) (*RoutedModel, map[string]any, error) {
	customChannelTask := taskInputUsesCustomChannel(input)
	if frontendEnabled && !taskInputUsesSystemChannel(input) && !customChannelTask {
		if logicalModelID == "" {
			return nil, input, InvalidModelSelection("前台模型模式下必须指定 logicalModelId")
		}
		// 系统渠道和前台模型都按用户分组过滤可用渠道；自定义渠道不受分组约束。
		access, err := s.userGroupAccess(userID)
		if err != nil {
			return nil, input, err
		}
		intent := ModelRequestIntentFromTaskInput(input, taskType, operation)
		metadata, _ := input["metadata"].(map[string]any)
		routed, err := s.resolveLogicalModel(access, logicalModelID, intent, metadataString(metadata, "videoDraftRouteId"))
		if err != nil {
			return nil, input, err
		}
		if normalizeCapability(routed.Intent.Capability) == "image" && routed.Intent.Options != nil {
			input["capabilityOptions"] = maps.Clone(routed.Intent.Options)
		}
		return routed, applyRoutedProviderSelection(input, routed), nil
	}

	if logicalModelID != "" {
		return nil, input, ModelCatalogMismatch("模型目录已更新，请重新选择")
	}
	// 自定义渠道没有系统 channelId；它会在后续由自定义渠道功能开关、
	// 能力校验和 provider 配置校验共同处理，不能误报为“缺少系统渠道”。
	if !customChannelTask {
		access, err := s.userGroupAccess(userID)
		if err != nil {
			return nil, input, err
		}
		resolvedInput, err := s.resolveSystemChannelModelSelection(access, input, taskType, operation)
		if err != nil {
			return nil, input, err
		}
		return nil, resolvedInput, nil
	}
	return nil, input, nil
}

func applyRoutedProviderSelection(input map[string]any, routed *RoutedModel) map[string]any {
	config, _ := input["config"].(map[string]any)
	nextConfig := make(map[string]any, len(config)+2)
	for key, value := range config {
		switch key {
		case "channelId", "channelModelKey", "priceTierId", "providerModelKey", "apiFormat", "interfaceType", "baseUrl", "apiKey", "secretKey", "headers", "model", "capabilityConfig":
			continue
		default:
			nextConfig[key] = value
		}
	}
	for key, value := range routed.Defaults {
		canonical := canonicalModelOptionName(routed.Intent.Capability, key)
		if !isProviderCapabilityOption(canonical) {
			continue
		}
		if existing, exists := nextConfig[canonical]; !exists || existing == nil || strings.TrimSpace(fmt.Sprint(existing)) == "" {
			nextConfig[canonical] = providerConfigOptionValue(value)
		}
	}
	// 路由匹配和真实请求必须使用同一组参数；逻辑能力参数覆盖空的页面配置，但不携带供应链字段。
	if options, ok := input["capabilityOptions"].(map[string]any); ok {
		for key, value := range options {
			canonical := canonicalModelOptionName(routed.Intent.Capability, key)
			if isProviderCapabilityOption(canonical) {
				nextConfig[canonical] = providerConfigOptionValue(value)
			}
		}
	}
	nextConfig["channelId"] = routed.ChannelModel.ChannelID
	nextConfig["model"] = routed.ChannelModel.ModelKey
	nextConfig["channelModelKey"] = routed.ChannelModel.ModelKey
	// 协议必须以服务端记录为唯一权威：受管逻辑模型流程的客户端只表达创作参数，不携带
	// interfaceType；缺失会让依赖协议的尺寸换算（比例 → 像素）静默跳过，把 16:9 这类比例
	// 原样发给只认 WIDTHxHEIGHT 的上游（OpenAI Images 直接拒绝）。
	nextConfig["interfaceType"] = string(routed.ChannelModel.Protocol)
	nextConfig["protocolRelease"], nextConfig["priceRevision"], nextConfig["profileRevision"] = routed.ChannelModel.ProtocolRelease, routed.ChannelModel.PriceVersion, routed.ChannelModel.CapabilityVersion
	providerModelKey := routed.ChannelModel.ProviderModelKey
	if routed.PriceTier != nil {
		nextConfig["priceTierId"] = routed.PriceTier.ID
		providerModelKey = firstNonEmpty(routed.PriceTier.ProviderModelKey, providerModelKey)
	}
	nextConfig["providerModelKey"] = firstNonEmpty(providerModelKey, routed.ChannelModel.ModelKey)
	if routed.Intent.Capability == "image" && routed.CapabilitySpec.ImageParameters != nil {
		nextConfig["imageParameters"] = maps.Clone(routed.Intent.Options)
		for _, key := range []string{"size", "quality", "imageResolution", "transparentBackground", "count"} {
			delete(nextConfig, key)
			if value, exists := routed.Intent.Options[key]; exists {
				nextConfig[key] = providerConfigOptionValue(value)
			}
		}
	}
	input["config"] = nextConfig
	return input
}

func providerConfigOptionValue(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case json.Number:
		return typed.String()
	default:
		return fmt.Sprint(value)
	}
}

// 所有任务输入先收敛为 JSON 对象，确保计费与密钥保护不会因 Go 结构体类型不同而被绕过。
func normalizeTaskInput(input map[string]any) (map[string]any, error) {
	if input == nil {
		return map[string]any{}, nil
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return nil, BadAuthRequest("任务输入格式无效")
	}
	var normalized map[string]any
	if err := json.Unmarshal(encoded, &normalized); err != nil {
		return nil, BadAuthRequest("任务输入格式无效")
	}
	if config, ok := normalized["config"].(map[string]any); ok {
		if encoded, ok := config["imageParameters"].(string); ok {
			var parameters map[string]any
			if err := json.Unmarshal([]byte(encoded), &parameters); err != nil || parameters == nil {
				return nil, BadAuthRequest("图片扩展参数必须为有效对象")
			}
			config["imageParameters"] = parameters
		}
	}
	if snapshot, ok := normalized["canvasSnapshot"]; ok {
		normalized["canvasSnapshot"] = compactPersistedValue(snapshot)
	}
	return normalized, nil
}

func hasDataURLPrefix(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	return len(trimmed) >= len("data:") && strings.EqualFold(trimmed[:len("data:")], "data:")
}

func containsNonDataMediaDataURL(input map[string]any) bool {
	if input == nil {
		return false
	}
	checkMedia := func(item any) bool {
		media, ok := item.(map[string]any)
		if !ok {
			return false
		}
		raw, ok := media["dataUrl"].(string)
		if !ok {
			return false
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || hasDataURLPrefix(trimmed) {
			return false
		}
		// 兼容旧客户端在已上传 resource: 节点上附带同源相对路径 /api/resources/... 的形态：由服务端清理，不放行任意协议。
		storageKey, _ := media["storageKey"].(string)
		if strings.HasPrefix(strings.TrimSpace(storageKey), "resource:") && strings.HasPrefix(trimmed, "/api/resources/") {
			delete(media, "dataUrl")
			return false
		}
		return true
	}
	for _, key := range []string{"referenceImages", "referenceVideos", "referenceAudios"} {
		items, ok := input[key].([]any)
		if !ok {
			continue
		}
		for _, item := range items {
			if checkMedia(item) {
				return true
			}
		}
	}
	return checkMedia(input["mask"])
}

// 新建和重试都在选价前检查显式模式，避免格式错误时静默按普通视频或单张图执行。
func validateTaskGenerationModes(input map[string]any, taskType string, replayOnly bool) error {
	metadata, _ := input["metadata"].(map[string]any)
	if !replayOnly {
		mode, _ := input["mode"].(string)
		if err := validateGenerationMediaMetadata(mode, taskType, metadata); err != nil {
			return err
		}
		if _, _, err := generationPromptTemplate(mode, metadata); err != nil {
			return err
		}
	}
	if draft := metadata["videoDraft"]; draft != nil {
		if _, ok := draft.(bool); !ok {
			return BadAuthRequest("视频样片开关 metadata.videoDraft 必须是布尔值")
		}
	}
	// 新版 layering 优先于历史工作流附带的分层设置。
	if layering := input["layering"]; layering != nil {
		if _, ok := layering.(map[string]any); !ok {
			return BadAuthRequest("分层生成配置 layering 必须是对象")
		}
		return nil
	}
	if legacy := metadata["layeredGeneration"]; legacy != nil {
		settings, ok := legacy.(map[string]any)
		if !ok {
			return BadAuthRequest("分层生成配置 metadata.layeredGeneration 必须是对象")
		}
		if _, ok := settings["enabled"].(bool); !ok {
			return BadAuthRequest("分层生成开关 metadata.layeredGeneration.enabled 必须是布尔值")
		}
	}
	return nil
}

func taskInputRequestsLayeredGeneration(input map[string]any) (bool, error) {
	settings, _ := input["layering"].(map[string]any)
	if input["layering"] == nil {
		metadata, _ := input["metadata"].(map[string]any)
		settings, _ = metadata["layeredGeneration"].(map[string]any)
		if settings["enabled"] != true {
			return false, nil
		}
	}
	if strings.TrimSpace(stringValue(input["mode"])) != "image" {
		return false, BadAuthRequest("只有图片任务可以开启分层生成")
	}
	// 模型路由和计费使用能力选项，实际生成使用分层规格，两处显式层数必须一致。
	config, _ := input["config"].(map[string]any)
	count := imageLayerCountOption(input, config)
	if count != nil && strings.TrimSpace(fmt.Sprint(count)) != strings.TrimSpace(fmt.Sprint(settings[ImageOptionLayerCount])) {
		return false, newModelCapabilityArgumentError(ImageOptionLayerCount, "unsupported_value", BadAuthRequest("分层生成图层数与模型请求规格不一致"))
	}
	return true, nil
}

func imageLayerCountOption(input, config map[string]any) any {
	options, _ := input["capabilityOptions"].(map[string]any)
	if count := options[ImageOptionLayerCount]; count != nil {
		return count
	}
	return config[ImageOptionLayerCount]
}

func workbenchKindFromTaskInput(input map[string]any, taskType string) string {
	metadata, ok := input["metadata"].(map[string]any)
	if !ok || metadata["source"] != "workbench" {
		return ""
	}
	kind := stringValue(metadata["workbenchKind"])
	if stringValue(input["mode"]) != kind {
		return ""
	}
	switch kind {
	case model.WorkbenchKindImage:
		if taskType == "canvas_image" {
			return kind
		}
	case model.WorkbenchKindVideo:
		if taskType == "canvas_video" || strings.HasPrefix(taskType, "video_") {
			return kind
		}
	}
	return ""
}

// createTextReplayTask 创建前端自管的文本持久化任务：状态为 text_replay，
// 不排队执行、不计 active 队列、不产生计费，仅作为正文增量（text-deltas）的存储容器。
func (s *Service) createTextReplayTask(userID string, req CreateTaskRequest, normalizedInput map[string]any) (*model.Task, error) {
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		prompt = strings.TrimSpace(fmt.Sprint(normalizedInput["prompt"]))
	}
	if prompt == "" {
		return nil, errors.New("prompt is required")
	}
	taskType := strings.TrimSpace(req.Type)
	if err := validateTaskType(taskType); err != nil {
		return nil, err
	}
	task := model.Task{
		ID: newID(), UserID: userID, TraceID: req.TraceID, RequestID: req.RequestID, ProjectID: req.ProjectID,
		Type: taskType, Status: model.TaskStatusTextReplay, Stage: "文本持久化（前端自管）", Progress: 5,
		Prompt: prompt, Operation: req.Operation, Provider: req.Provider, Model: strings.TrimSpace(req.Model),
	}
	if err := s.protectTaskSecrets(normalizedInput); err != nil {
		return nil, err
	}
	inputJSON, _ := json.Marshal(normalizedInput)
	task.InputJSON = string(inputJSON)
	policy, err := s.RuntimePolicy()
	if err != nil {
		return nil, err
	}
	if err := s.createTaskWithinStorageQuota(&task, nil, policy); err != nil {
		return nil, err
	}
	_ = s.log(userID, task.ID, "info", "文本持久化任务已创建（前端自管）", "")
	return taskForOutput(task), nil
}

const textGenerationTypeMessage = "文本生成任务必须使用 canvas_text 类型"

// text 仅供前端自管的回放存档，不能进入生成队列。
func validateTaskType(taskType string) error {
	switch taskType {
	case "text", "canvas_text", "canvas_image", "canvas_video", "canvas_audio":
		return nil
	}
	if strings.HasPrefix(taskType, "video_") && strings.TrimPrefix(taskType, "video_") != "" {
		return nil
	}
	if taskType == "" {
		return errors.New("task type is required")
	}
	return fmt.Errorf("不支持的任务类型：%s", taskType)
}

func (s *Service) requireCustomChannelsForTaskInput(input map[string]any) error {
	if !taskInputUsesCustomChannel(input) {
		return nil
	}
	return s.RequireFeature(FeatureCustomChannels)
}

func (s *Service) loadSystemChannelSelectionModel(access *userGroupAccess, config map[string]any) (*model.ModelChannel, *model.ChannelModel, error) {
	channelID := strings.TrimSpace(stringValue(config["channelId"]))
	modelKey := strings.TrimPrefix(strings.TrimSpace(stringValue(config["model"])), "models/")

	if channelID == "" || modelKey == "" {
		return nil, nil, InvalidModelSelection("必须指定系统渠道和模型")
	}
	channel, err := s.repo.SystemChannel(channelID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, InvalidModelSelection("指定的渠道不存在")
	}
	if err != nil {
		return nil, nil, err
	}
	if !channel.Enabled || channel.Scope != model.ChannelScopeSystem {
		return nil, nil, InvalidModelSelection("指定的渠道不可用")
	}
	if err := access.requireChannel(channelID); err != nil {
		return nil, nil, err
	}
	channelModel, err := s.repo.ChannelModelByKey(channelID, modelKey)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, InvalidModelSelection("指定的模型不存在")
	}
	if err != nil {
		return nil, nil, err
	}
	if !channelModel.Enabled {
		return nil, nil, InvalidModelSelection("指定的模型已停用")
	}
	if channelModel.Protocol == "" {
		return nil, nil, InvalidModelSelection("指定的模型未配置请求协议")
	}
	return channel, channelModel, nil
}

// resolveSystemChannelModelSelection 是系统渠道任务的 admission 边界。
// 客户端只负责表达创作参数；模型协议、能力合同、价格档和上游模型标识必须从服务端记录重建，
// 避免出现“按一个规格校验/计费，却按另一个规格执行”的跨阶段漂移。
func (s *Service) resolveSystemChannelModelSelection(access *userGroupAccess, input map[string]any, taskType string, operation string) (map[string]any, error) {
	config, ok := input["config"].(map[string]any)
	if !ok {
		return input, InvalidModelSelection("缺少模型配置")
	}

	channel, channelModel, err := s.loadSystemChannelSelectionModel(access, config)
	if err != nil {
		return input, err
	}

	nextConfig := make(map[string]any, len(config)+6)
	for key, value := range config {
		switch key {
		case "channelId", "channelModelKey", "priceTierId", "providerModelKey", "apiFormat", "interfaceType", "baseUrl", "apiKey", "secretKey", "headers", "model", "capabilityConfig":
			continue
		default:
			nextConfig[key] = value
		}
	}
	// capabilityOptions 是路由、校验和计价共同使用的请求规格；存在时必须覆盖 config 中的同名字段，
	// 不能让两份客户端数据分别驱动计费与真实上游请求。
	if options, ok := input["capabilityOptions"].(map[string]any); ok {
		for key, value := range options {
			canonical := canonicalModelOptionName(channelModel.Capability, key)
			if isCapabilityOptionFor(channelModel.Capability, canonical) {
				nextConfig[canonical] = value
			}
		}
	}

	capabilityConfig, err := normalizedChannelModelCapability(channelModel, s.protocolRegistry())
	if err != nil {
		return input, WrapAppError(http.StatusInternalServerError, "指定的模型能力配置无效，请联系管理员", err)
	}
	if legacyImageResolutionProtocol(string(channelModel.Protocol)) && capabilityConfig != nil && capabilityConfig.Image != nil && capabilityConfig.Image.Resolution.Supported {
		legacyQuality := strings.ToLower(strings.TrimSpace(metadataString(nextConfig, "quality")))
		if legacyQuality != "" && legacyQuality != "<nil>" && legacyQuality != "auto" && legacyQuality != "any" && !containsCapabilityString(capabilityConfig.Image.Resolution.Values, legacyQuality) {
			return input, ModelCapabilityNotSupported("所选模型不支持当前图片分辨率：" + legacyQuality)
		}
	}
	legacyImageResolutionTier := normalizeLegacyImageResolutionRequest(string(channelModel.Protocol), capabilityConfig, nextConfig)
	if capabilityConfig != nil && capabilityConfig.Video != nil && capabilityConfig.Video.FixedScreenSpec != nil {
		videoInput := canvasGenerationInput{Config: providerConfig{
			Size: metadataString(nextConfig, "size"), VQuality: metadataString(nextConfig, "vquality"),
		}}
		applyAutoDLVideoScreenSpec(&videoInput, capabilityConfig.Video)
		nextConfig["size"], nextConfig["vquality"] = videoInput.Config.Size, videoInput.Config.VQuality
	}
	// 只有真实能力配置声明过的参数才能进入路由意图。客户端 config 可能保留
	// 旧模型的质量/分辨率值；若直接重新汇总，会把已关闭的参数误报为“不支持”。
	var capabilitySpec *CapabilitySpec
	if normalizeCapability(channelModel.Capability) != "audio" {
		spec, specErr := CapabilitySpecFromModelCapabilityConfig(capabilityConfig, channelModel.Capability)
		if specErr != nil {
			return input, WrapAppError(http.StatusInternalServerError, "指定的模型能力配置无效，请联系管理员", specErr)
		}
		capabilitySpec = &spec
	}
	applyChannelCapabilityDefaults(nextConfig, channelModel.Capability, capabilityConfig)
	// layerCount 属于路由与计价规格，不属于协议声明的图片参数，不能交给参数解析器。
	layeredLayerCount := imageLayerCountOption(input, nextConfig)
	if capabilityConfig != nil && capabilityConfig.Image != nil && capabilityConfig.Image.Parameters != nil {
		parameters := capabilityConfig.Image.Parameters
		values := declaredImageParameterValues(nextConfig, parameters)
		if explicit, ok := input["capabilityOptions"].(map[string]any); ok {
			values = imageProtocolParameterValues(explicit)
		}
		if value, ok := values["size"]; ok && capabilitySpec != nil && capabilityImageSizePresetMatches(*capabilitySpec, value, values) {
			values = maps.Clone(values)
			if encoded := imageSizeValueForDeclaredPreset(capabilityConfig.Image, fmt.Sprint(value), stringValue(values["imageResolution"])); encoded != "" {
				values["size"] = encoded
			}
		}
		resolved, parameterErr := resolveImageParameterValues(parameters, values)
		if parameterErr != nil {
			return input, parameterErr
		}
		nextConfig["imageParameters"] = resolved
		for _, p := range parameters {
			if value, ok := resolved[p.Name]; ok && isCapabilityOptionFor("image", p.Name) {
				nextConfig[p.Name] = providerConfigOptionValue(value)
			}
		}
		for _, name := range []string{"size", "quality", "imageResolution", "transparentBackground"} {
			if _, ok := resolved[name]; !ok {
				delete(nextConfig, name)
			}
		}
	}
	input["config"] = nextConfig
	var declaredOptions map[string]OptionConstraint
	if capabilitySpec != nil {
		declaredOptions = capabilitySpec.Options
	}
	input["capabilityOptions"] = capabilityOptionsFromConfig(channelModel.Capability, nextConfig, declaredOptions)
	if layeredLayerCount != nil && normalizeCapability(channelModel.Capability) == "image" {
		options, _ := input["capabilityOptions"].(map[string]any)
		if options == nil {
			options = map[string]any{}
			input["capabilityOptions"] = options
		}
		options[ImageOptionLayerCount] = layeredLayerCount
	}

	intent := ModelRequestIntentFromTaskInput(input, taskType, operation)
	if capabilitySpec != nil && normalizeCapability(intent.Capability) == "image" {
		intent = normalizeImageSizeIntent(*capabilitySpec, intent)
		input["capabilityOptions"] = maps.Clone(intent.Options)
		for key, value := range intent.Options {
			if isProviderCapabilityOption(key) {
				nextConfig[key] = providerConfigOptionValue(value)
			}
		}
	}
	if normalizeCapability(intent.Capability) != normalizeCapability(channelModel.Capability) {
		return input, ModelCapabilityNotSupported("所选模型与任务能力不匹配")
	}
	if normalizeCapability(channelModel.Capability) != "audio" {
		if capabilitySpec == nil {
			return input, InvalidModelSelection("指定的模型能力配置无效，请联系管理员")
		}
		if match := MatchCapability(*capabilitySpec, intent); !match.Matched {
			return input, modelCapabilityMismatchError(match)
		}
	}

	pricingIntent := intent
	if normalizeCapability(channelModel.Capability) == "image" && (capabilityConfig == nil || capabilityConfig.Image == nil || capabilityConfig.Image.Parameters == nil) {
		pricingOptions := make(map[string]any, len(intent.Options)+2)
		for k, v := range intent.Options {
			pricingOptions[k] = v
		}
		rawQuality := strings.ToLower(strings.TrimSpace(fmt.Sprint(nextConfig["quality"])))
		if legacyImageResolutionTier != "" {
			// Match pre-split price tiers without forwarding the legacy quality field upstream.
			pricingOptions["quality"] = strings.ToLower(legacyImageResolutionTier)
		} else if capabilityConfig == nil || capabilityConfig.Image == nil || !capabilityConfig.Image.Resolution.Supported {
			if rawQuality != "" && rawQuality != "<nil>" && rawQuality != "auto" && rawQuality != "any" {
				pricingOptions["quality"] = rawQuality
			} else if pricingOptions["quality"] == nil || pricingOptions["quality"] == "" || pricingOptions["quality"] == "auto" {
				pricingOptions["quality"] = "1k"
			}
		}
		if rawResolution := strings.ToLower(strings.TrimSpace(fmt.Sprint(nextConfig["imageResolution"]))); rawResolution != "" && rawResolution != "<nil>" && rawResolution != "auto" {
			pricingOptions["imageResolution"] = rawResolution
		}
		if rawSize := strings.ToLower(strings.TrimSpace(fmt.Sprint(nextConfig["size"]))); rawSize != "" && rawSize != "<nil>" && rawSize != "auto" {
			pricingOptions["size"] = rawSize
		}
		pricingIntent.Options = pricingOptions
	}

	var pricingSpecs []CapabilitySpec
	if capabilitySpec != nil {
		pricingSpecs = append(pricingSpecs, *capabilitySpec)
	}
	priceTier := channelModelPriceTierForIntent(*channelModel, pricingIntent, pricingSpecs...)
	if priceTier == nil {
		priceTier = channelModelPriceTierForIntent(*channelModel, intent, pricingSpecs...)
	}
	if priceTier == nil || !ValidatePriceTierPrice(priceTier, channelModel.Capability, channelModel.Protocol) {
		return input, ModelPriceNotConfigured("指定的模型未配置当前规格的有效价格")
	}

	finalizeSystemChannelConfig(nextConfig, channel, channelModel, priceTier)
	return input, nil
}

func finalizeSystemChannelConfig(nextConfig map[string]any, channel *model.ModelChannel, channelModel *model.ChannelModel, priceTier *model.ChannelModelPriceTier) {
	nextConfig["channelId"] = channel.ID
	nextConfig["model"] = channelModel.ModelKey
	nextConfig["channelModelKey"] = channelModel.ModelKey
	nextConfig["priceTierId"] = priceTier.ID
	nextConfig["providerModelKey"] = firstNonEmpty(priceTier.ProviderModelKey, channelModel.ProviderModelKey, channelModel.ModelKey)
	nextConfig["interfaceType"] = string(channelModel.Protocol)
	nextConfig["protocolRelease"], nextConfig["priceRevision"], nextConfig["profileRevision"] = channelModel.ProtocolRelease, channelModel.PriceVersion, channelModel.CapabilityVersion
	nextConfig["apiFormat"] = channelAPIFormatForProtocol(channel.APIFormat, channelModel.Protocol)
}

// applyChannelCapabilityDefaults 只采用管理员保存的能力默认值，且仅填补客户端未表达的参数。
// 这些值随后会写回 capabilityOptions，使能力校验、SKU 选择和 provider 执行看到同一份规格。
func applyChannelCapabilityDefaults(config map[string]any, capability string, profile *ModelCapabilityConfig) {
	setDefault := func(key string, value any) {
		if existing, exists := config[key]; !exists || existing == nil || strings.TrimSpace(fmt.Sprint(existing)) == "" {
			// providerConfig uses string-valued controls, including booleans and counts.
			config[key] = fmt.Sprint(value)
		}
	}
	switch normalizeCapability(capability) {
	case "image":
		if profile == nil || profile.Image == nil {
			return
		}
		if profile.Image.Parameters != nil {
			for _, parameter := range profile.Image.Parameters {
				if parameter.IsEnabled() && parameter.Default != nil && isCapabilityOptionFor("image", parameter.Name) {
					setDefault(parameter.Name, parameter.Default)
				}
			}
			return
		}
		if profile.Image.Size.Parameter != "none" {
			setDefault("size", profile.Image.Size.Default)
		}
		if profile.Image.Resolution.Supported {
			setDefault("imageResolution", profile.Image.Resolution.Default)
		}
		if profile.Image.Quality.Supported {
			setDefault("quality", profile.Image.Quality.Default)
		}
		setDefault("transparentBackground", profile.Image.TransparentBackground.Default)
		setDefault("count", 1)
	case "video":
		if profile == nil || profile.Video == nil {
			return
		}
		if videoDurationSupported(profile.Video) {
			setDefault("videoSeconds", profile.Video.Duration.Default)
		}
		setDefault("size", profile.Video.DefaultRatio)
		setDefault("vquality", profile.Video.DefaultResolution)
		setDefault("videoGenerateAudio", profile.Video.GenerateAudio.Default)
		setDefault("videoWatermark", profile.Video.Watermark.Default)
	}
}

func capabilityOptionsFromConfig(capability string, config map[string]any, declared map[string]OptionConstraint) map[string]any {
	options := map[string]any{}
	if capability == "image" {
		if parameters, ok := config["imageParameters"].(map[string]any); ok {
			return maps.Clone(parameters)
		}
	}
	for key, value := range config {
		canonical := canonicalCapabilityOptionName(key)
		if !isCapabilityOptionFor(capability, canonical) || value == nil || strings.TrimSpace(fmt.Sprint(value)) == "" {
			continue
		}
		if declared != nil {
			if _, ok := declared[canonical]; !ok {
				continue
			}
		}
		options[canonical] = value
	}
	return options
}

func taskInputUsesCustomChannel(input map[string]any) bool {
	if taskInputUsesWorkflowProvider(input) {
		return false
	}
	config, ok := input["config"].(map[string]any)
	if !ok {
		return false
	}
	channelID, _ := config["channelId"].(string)
	baseURL, _ := config["baseUrl"].(string)
	apiKey, _ := config["apiKey"].(string)
	if strings.TrimSpace(channelID) != "" || systemChannelIDFromBaseURL(baseURL) != "" {
		return false
	}
	return strings.TrimSpace(baseURL) != "" && strings.TrimSpace(apiKey) != ""
}

func taskInputUsesSystemChannel(input map[string]any) bool {
	config, ok := input["config"].(map[string]any)
	if !ok {
		return false
	}
	channelID, _ := config["channelId"].(string)
	return strings.TrimSpace(channelID) != ""
}

func taskInputUsesWorkflowProvider(input map[string]any) bool {
	config, ok := input["config"].(map[string]any)
	if !ok {
		return false
	}
	// 系统渠道的 interfaceType 是客户端缓存，不是授权事实；必须先走系统模型 admission，
	// 不能通过伪造工作流协议绕开渠道模型、能力和价格校验。
	if strings.TrimSpace(stringValue(config["channelId"])) != "" {
		return false
	}
	return isWorkflowProviderInterface(strings.TrimSpace(fmt.Sprint(config["interfaceType"])))
}

func taskInputHasNonNilFold(input map[string]any, target string) bool {
	for key, value := range input {
		if strings.EqualFold(key, target) && value != nil {
			return true
		}
	}
	return false
}

func compactPersistedValue(value interface{}) interface{} {
	switch item := value.(type) {
	case map[string]interface{}:
		result := make(map[string]interface{}, len(item))
		for key, child := range item {
			if text, ok := child.(string); ok && strings.HasPrefix(text, "data:") {
				result[key] = ""
				continue
			}
			result[key] = compactPersistedValue(child)
		}
		return result
	case []interface{}:
		result := make([]interface{}, len(item))
		for index, child := range item {
			result[index] = compactPersistedValue(child)
		}
		return result
	default:
		return value
	}
}
