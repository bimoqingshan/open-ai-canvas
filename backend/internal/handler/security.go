package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
)

var (
	runtimeService             *service.Service
	geminiGeneratePath         = regexp.MustCompile(`^/models/([^/:]+):(generateContent|streamGenerateContent)$`)
	customGeminiRelayPath      = regexp.MustCompile(`(?:^|/)models/[^/:]+:(generateContent|streamGenerateContent|predictLongRunning)$`)
	customVideoTaskPath        = regexp.MustCompile(`(?:^|/)video/generations/[^/]+$`)
	customXAIVideoTaskPath     = regexp.MustCompile(`(?:^|/)videos/[^/]+$`)
	customVideoContentPath     = regexp.MustCompile(`(?:^|/)videos/[^/]+/content$`)
	customArkVideoTaskPath     = regexp.MustCompile(`(?:^|/)contents/generations/tasks/[^/]+$`)
	customGeminiOperationPath  = regexp.MustCompile(`(?:^|/)(?:models/[^/]+/)?operations/[^/]+$`)
	customNovitaTaskResultPath = regexp.MustCompile(`(?:^|/)async/task-result$`)
	customMiniMaxTaskPath      = regexp.MustCompile(`(?:^|/)v2/query/video_generation/[^/]+$`)
	systemMiniMaxTaskPath      = regexp.MustCompile(`^/v2/query/video_generation/[^/]+$`)
	openAIPostEndpoints        = map[string]bool{
		"/responses": true, "/chat/completions": true, "/images/generations": true, "/images/edits": true,
		"/audio/speech": true, "/messages": true,
	}
)

func ConfigureRuntime(svc *service.Service) {
	runtimeService = svc
}

func authorizeCustomRelay(method string, target *url.URL, apiFormat string, contentType string) error {
	requestPath, err := normalizedCustomRelayPath(target.EscapedPath())
	if err != nil {
		return err
	}
	query, err := url.ParseQuery(target.RawQuery)
	if err != nil {
		return errors.New("自定义渠道查询参数无效")
	}
	for key := range query {
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "key", "api_key", "access_token", "token":
			return errors.New("自定义渠道地址不允许在查询参数中携带密钥")
		}
	}

	apiFormat = strings.ToLower(strings.TrimSpace(apiFormat))
	if apiFormat != "openai" && apiFormat != "gemini" && apiFormat != "claude" {
		return errors.New("自定义渠道调用格式无效")
	}
	if method == http.MethodGet {
		if apiFormat == "openai" && requestPath == "/agnesapi" {
			if len(query) == 2 && len(query["video_id"]) == 1 && len(query["model_name"]) == 1 && strings.TrimSpace(query.Get("video_id")) != "" && strings.TrimSpace(query.Get("model_name")) != "" {
				return nil
			}
			return errors.New("Agnes 视频查询必须提供 video_id 和 model_name")
		}
		if customNovitaTaskResultPath.MatchString(requestPath) {
			if len(query) == 1 && len(query["task_id"]) == 1 && strings.TrimSpace(query.Get("task_id")) != "" {
				return nil
			}
			return errors.New("自定义渠道不允许访问该上游接口")
		}
		allowed := requestPath == "/models" || strings.HasSuffix(requestPath, "/models")
		if apiFormat == "openai" {
			allowed = allowed || customVideoTaskPath.MatchString(requestPath) || customXAIVideoTaskPath.MatchString(requestPath) || customVideoContentPath.MatchString(requestPath) || customArkVideoTaskPath.MatchString(requestPath) || customMiniMaxTaskPath.MatchString(requestPath)
		} else if apiFormat == "gemini" {
			allowed = allowed || customGeminiOperationPath.MatchString(requestPath)
		}
		if len(query) != 0 || !allowed {
			return errors.New("自定义渠道不允许访问该上游接口")
		}
		return nil
	}
	if method != http.MethodPost {
		return errors.New("自定义渠道不允许使用该请求方法")
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return errors.New("自定义渠道生成请求类型无效")
	}
	if apiFormat == "openai" {
		multipartAllowed := mediaType == "multipart/form-data" && (strings.HasSuffix(requestPath, "/images/edits") || strings.HasSuffix(requestPath, "/videos"))
		jsonAllowed := mediaType == "application/json" && (strings.HasSuffix(requestPath, "/responses") || strings.HasSuffix(requestPath, "/chat/completions") || strings.HasSuffix(requestPath, "/images/generations") || strings.HasSuffix(requestPath, "/images/edits") || strings.HasSuffix(requestPath, "/audio/speech") || strings.HasSuffix(requestPath, "/video/generations") || strings.HasSuffix(requestPath, "/videos/generations") || strings.HasSuffix(requestPath, "/videos") || strings.HasSuffix(requestPath, "/contents/generations/tasks") || strings.HasSuffix(requestPath, "/video/create") || strings.HasSuffix(requestPath, "/v2/video_generation"))
		if len(query) != 0 || (!multipartAllowed && !jsonAllowed) {
			return errors.New("自定义渠道不允许访问该上游接口")
		}
		return nil
	}
	if apiFormat == "claude" {
		if mediaType != "application/json" || !strings.HasSuffix(requestPath, "/messages") {
			return errors.New("Claude 自定义渠道只允许 application/json 的 /messages 请求")
		}
		return nil
	}
	if mediaType != "application/json" {
		return errors.New("Gemini 自定义渠道生成请求必须使用 application/json")
	}
	if !customGeminiRelayPath.MatchString(requestPath) && !strings.HasSuffix(requestPath, "/v1beta/interactions") {
		return errors.New("自定义渠道不允许访问该上游接口")
	}
	if len(query) == 0 {
		return nil
	}
	if len(query) == 1 && len(query["alt"]) == 1 && query.Get("alt") == "sse" && strings.HasSuffix(requestPath, ":streamGenerateContent") {
		return nil
	}
	return errors.New("自定义渠道不允许使用该查询参数")
}

func normalizedCustomRelayPath(value string) (string, error) {
	if len(value) > 2048 {
		return "", errors.New("自定义渠道请求路径过长")
	}
	decoded, err := url.PathUnescape(value)
	if err != nil || strings.Contains(decoded, "\\") || strings.Contains(decoded, "\x00") {
		return "", errors.New("自定义渠道请求路径无效")
	}
	cleaned := path.Clean("/" + strings.TrimPrefix(decoded, "/"))
	if cleaned != decoded && cleaned != "/"+strings.TrimPrefix(decoded, "/") {
		return "", errors.New("自定义渠道请求路径无效")
	}
	return cleaned, nil
}

func enforceRateLimit(c *gin.Context, key string, limit int, window time.Duration) bool {
	return enforceServiceRateLimit(c, runtimeService, key, limit, window)
}

func enforceServiceRateLimit(c *gin.Context, svc *service.Service, key string, limit int, window time.Duration) bool {
	if svc == nil {
		fail(c, http.StatusServiceUnavailable, errors.New("请求协调器尚未初始化"))
		return false
	}
	allowed, err := svc.AllowRequest(c.Request.Context(), key, limit, window)
	if err != nil {
		fail(c, http.StatusServiceUnavailable, errors.New("请求协调服务暂时不可用"))
		return false
	}
	if allowed {
		return true
	}
	wait := svc.RequestRetryAfter(c.Request.Context(), key, window)
	seconds := max(1, int((wait+time.Second-1)/time.Second))
	c.Header("Retry-After", strconv.Itoa(seconds))
	failService(c, service.RateLimited(fmt.Sprintf("请求次数已达上限，请在 %d 秒后重试", seconds)))
	return false
}

func allowRateLimit(c *gin.Context, key string, limit int, window time.Duration) (bool, error) {
	if runtimeService == nil {
		return false, service.NewAppError(http.StatusServiceUnavailable, "请求协调器尚未初始化")
	}
	allowed, err := runtimeService.AllowRequest(c.Request.Context(), key, limit, window)
	if err != nil {
		return false, service.NewAppError(http.StatusServiceUnavailable, "请求协调服务暂时不可用")
	}
	return allowed, nil
}

func loadRuntimePolicy(c *gin.Context, svc *service.Service) (service.RuntimePolicySetting, bool) {
	policy, err := svc.RuntimePolicy()
	if err != nil {
		failInternal(c, http.StatusServiceUnavailable, err)
		return service.RuntimePolicySetting{}, false
	}
	return policy, true
}

// authorizeSystemProxy 校验系统代理请求。declaredPaths 是已安装插件声明的 POST 路径
// （见 SystemProxyDeclaredPostPaths），只用于内置合同之外的协议。
func authorizeSystemProxy(channel *model.ModelChannel, protocol model.ChannelInterfaceType, declaredPaths []string, method string, requestPath string, contentType string, body []byte) error {
	return authorizeSystemProxyWithModel(channel, protocol, declaredPaths, method, requestPath, contentType, proxyRequestModel(contentType, body))
}

func authorizeSystemProxyWithModel(channel *model.ModelChannel, protocol model.ChannelInterfaceType, declaredPaths []string, method string, requestPath string, contentType string, bodyModel string) error {
	requestPath, err := normalizedProxyPath(requestPath)
	if err != nil {
		return err
	}
	if method == http.MethodGet && requestPath == "/models" {
		return nil
	}
	if protocol == model.ChannelInterfaceAgnesVideo {
		if method == http.MethodGet && requestPath == "/agnesapi" {
			return nil
		}
		if method != http.MethodPost || requestPath != "/videos" {
			return errors.New("系统渠道不允许访问该上游接口")
		}
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || mediaType != "application/json" {
			return errors.New("Agnes 视频生成请求必须使用 application/json")
		}
		if modelName := bodyModel; modelName == "" || !channelAllowsModel(channel, modelName) {
			return errors.New("当前系统渠道未授权该模型")
		}
		return nil
	}
	if protocol == model.ChannelInterfaceMiniMaxVideo {
		if method == http.MethodGet && systemMiniMaxTaskPath.MatchString(requestPath) {
			return nil
		}
		if method != http.MethodPost || requestPath != "/v2/video_generation" {
			return errors.New("系统渠道不允许访问该上游接口")
		}
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || mediaType != "application/json" {
			return errors.New("MiniMax 视频生成请求必须使用 application/json")
		}
		if modelName := bodyModel; modelName == "" || !channelAllowsModel(channel, modelName) {
			return errors.New("当前系统渠道未授权该模型")
		}
		return nil
	}
	if protocol == model.ChannelInterfaceGeminiVeo || protocol == model.ChannelInterfaceGeminiImage {
		matches := geminiGeneratePath.FindStringSubmatch(requestPath)
		if method != http.MethodPost || len(matches) != 3 {
			return errors.New("系统渠道不允许访问该上游接口")
		}
		if strings.TrimSpace(contentType) != "" {
			mediaType, _, ctErr := mime.ParseMediaType(contentType)
			if ctErr != nil || (mediaType != "application/json" && !strings.HasSuffix(mediaType, "+json")) {
				return errors.New("Gemini 生成请求必须使用 application/json")
			}
		}
		modelName, err := url.PathUnescape(matches[1])
		if err != nil || !channelAllowsModel(channel, modelName) {
			return errors.New("当前系统渠道未授权该模型")
		}
		return nil
	}
	if method != http.MethodPost || !openAIPostEndpoints[requestPath] {
		return errors.New("系统渠道不允许访问该上游接口")
	}
	if protocol != "" && !interfaceAllowsProxyPath(protocol, requestPath, declaredPaths) {
		return errors.New("当前接口类型不允许访问该上游接口")
	}
	if strings.TrimSpace(contentType) != "" {
		mediaType, _, ctErr := mime.ParseMediaType(contentType)
		if ctErr != nil {
			return errors.New("系统渠道请求 Content-Type 无效")
		}
		allowsMultipart := requestPath == "/images/edits" || requestPath == "/videos" || requestPath == "/audio/transcriptions" || requestPath == "/audio/translations"
		if mediaType != "application/json" && !strings.HasSuffix(mediaType, "+json") && !(allowsMultipart && mediaType == "multipart/form-data") {
			return errors.New("系统渠道请求必须使用受支持的 Content-Type")
		}
	}
	modelName := bodyModel
	if modelName == "" || !channelAllowsModel(channel, modelName) {
		return errors.New("当前系统渠道未授权该模型")
	}
	return nil
}

func interfaceAllowsProxyPath(interfaceType model.ChannelInterfaceType, requestPath string, declaredPaths []string) bool {
	switch interfaceType {
	case model.ChannelInterfaceChatCompletion:
		return requestPath == "/chat/completions"
	case model.ChannelInterfaceOpenAIResponse:
		return requestPath == "/responses"
	case model.ChannelInterfaceClaudeAPI:
		return requestPath == "/messages"
	case model.ChannelInterfaceOpenAIImage, model.ChannelInterfaceGrokImage:
		return requestPath == "/images/generations" || requestPath == "/images/edits"
	case model.ChannelInterfaceVolcengineArkImage, model.ChannelInterfaceVolcengineArkAgentPlanImage:
		return requestPath == "/images/generations"
	case model.ChannelInterfaceOpenAIAudio:
		return requestPath == "/audio/speech"
	case model.ChannelInterfaceAsyncAudio, model.ChannelInterfaceNewAPIVideo, model.ChannelInterfaceNewAPIChannel1, model.ChannelInterfaceNewAPIChannel2, model.ChannelInterfaceXAIVideo, model.ChannelInterfaceVolcengineArkVideo, model.ChannelInterfaceVolcengineArkSeedance25, model.ChannelInterfaceVolcengineArkAgentPlanVideo, model.ChannelInterfaceVolcengineJiMengImage, model.ChannelInterfaceVolcengineJiMengVideo, model.ChannelInterfaceGeminiVeo, model.ChannelInterfaceGeminiImage, model.ChannelInterfaceNovitaVideo, model.ChannelInterfaceMiniMaxVideo:
		return false
	default:
		// 内置合同之外的协议只能访问插件自己声明的 create / agent 路径；未安装插件时失败关闭。
		for _, declared := range declaredPaths {
			if declared == requestPath {
				return true
			}
		}
		return false
	}
}

func normalizedProxyPath(value string) (string, error) {
	decoded, err := url.PathUnescape(value)
	if err != nil || strings.Contains(decoded, "\\") || strings.Contains(decoded, "\x00") {
		return "", errors.New("系统渠道请求路径无效")
	}
	cleaned := path.Clean("/" + strings.TrimPrefix(decoded, "/"))
	if cleaned != decoded && cleaned != "/"+strings.TrimPrefix(decoded, "/") {
		return "", errors.New("系统渠道请求路径无效")
	}
	return cleaned, nil
}

func channelAllowsModel(channel *model.ModelChannel, requested string) bool {
	requested = strings.TrimPrefix(strings.TrimSpace(requested), "models/")
	var models []string
	_ = json.Unmarshal([]byte(channel.ModelsJSON), &models)
	for _, configured := range models {
		if strings.TrimPrefix(strings.TrimSpace(configured), "models/") == requested {
			return true
		}
	}
	return false
}

// validateProxyMultipartParams 拒绝包含重复 model / seconds / duration 字段的 multipart 表单，
// 避免网关取首值鉴权计费而上游取末值执行导致的参数混淆绕过。
func validateProxyMultipartParams(contentType string, body []byte) error {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		if strings.Contains(strings.ToLower(contentType), "multipart/") {
			return errors.New("multipart 请求头格式无效")
		}
		return nil
	}
	if !strings.HasPrefix(mediaType, "multipart/") {
		return nil
	}
	boundary := strings.TrimSpace(params["boundary"])
	if boundary == "" {
		return errors.New("multipart 请求缺少 boundary 参数")
	}
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	partCount := 0
	modelSeen := 0
	durationSeen := 0
	countSeen := 0
	sizeSeen := 0
	qualitySeen := 0
	resolutionSeen := 0
	aspectSeen := 0
	for {
		part, err := reader.NextPart()
		if err != nil {
			if errors.Is(err, io.EOF) {
				if partCount == 0 && len(bytes.TrimSpace(body)) > 0 {
					return errors.New("multipart 表单解析失败")
				}
				return nil
			}
			return errors.New("multipart 表单解析失败")
		}
		partCount++
		name := part.FormName()
		_ = part.Close()
		switch name {
		case "model":
			modelSeen++
			if modelSeen > 1 {
				return errors.New("请求表单包含重复的 model 参数")
			}
		case "seconds", "duration":
			durationSeen++
			if durationSeen > 1 {
				return errors.New("请求表单包含重复的视频时长参数")
			}
		case "n", "count":
			countSeen++
			if countSeen > 1 {
				return errors.New("请求表单包含重复的生成数量参数")
			}
		case "size":
			sizeSeen++
			if sizeSeen > 1 {
				return errors.New("请求表单包含重复的尺寸参数")
			}
		case "quality":
			qualitySeen++
			if qualitySeen > 1 {
				return errors.New("请求表单包含重复的质量参数")
			}
		case "resolution", "imageResolution", "image_resolution":
			resolutionSeen++
			if resolutionSeen > 1 {
				return errors.New("请求表单包含重复的分辨率参数")
			}
		case "aspect_ratio", "aspectRatio":
			aspectSeen++
			if aspectSeen > 1 {
				return errors.New("请求表单包含重复的画幅比例参数")
			}
		}
	}
}

type proxyJSONMetadata struct {
	parsed       bool
	model        string
	videoSeconds int64
	stream       bool
}

func validateProxyJSONParams(contentType string, body []byte) error {
	_, err := inspectProxyJSONParams(contentType, body)
	return err
}

// inspectProxyJSONParams 拒绝包含重复字段或相互冲突计费别名（如 seconds 与 duration、顶层 n 与 generationConfig.candidateCount）
// 的 JSON 代理请求，并在同一次流式扫描中提取顶层 model 与 videoSeconds，避免后续重复 json.Unmarshal 大体积多模态请求体。
func inspectProxyJSONParams(contentType string, body []byte) (proxyJSONMetadata, error) {
	var meta proxyJSONMetadata
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return meta, nil
	}
	mediaType, _, _ := mime.ParseMediaType(contentType)
	// 仅 multipart 表单允许跳过 JSON 对象校验；其他任意 Content-Type（如 text/plain）携带 JSON 体
	// 均必须经过重复键与别名冲突检查，防止绕过计费参数校验。
	if mediaType == "multipart/form-data" {
		return meta, nil
	}
	root, err := parseStrictJSONObject(trimmed)
	if err != nil {
		return meta, err
	}
	meta.parsed = true
	if modelVal, ok := root["model"].(string); ok {
		meta.model = strings.TrimSpace(modelVal)
	}
	if streamVal, ok := root["stream"].(bool); ok {
		meta.stream = streamVal
	}
	for _, key := range []string{"seconds", "duration"} {
		value, exists := root[key]
		if !exists || value == nil {
			continue
		}
		if seconds := parsePositiveVideoSeconds(fmt.Sprint(value)); seconds > meta.videoSeconds {
			meta.videoSeconds = seconds
		}
	}
	if err := checkConflictingScalarAliases(root, []string{"seconds", "duration"}, "视频时长"); err != nil {
		return meta, err
	}
	if err := checkConflictingScalarAliases(root, []string{"n", "count", "candidateCount", "candidate_count"}, "生成数量"); err != nil {
		return meta, err
	}
	if err := checkConflictingScalarAliases(root, []string{"resolution", "imageResolution", "image_resolution"}, "分辨率"); err != nil {
		return meta, err
	}
	if err := checkConflictingScalarAliases(root, []string{"aspect_ratio", "aspectRatio"}, "画幅比例"); err != nil {
		return meta, err
	}
	if err := checkConflictingScalarAliases(root, []string{"max_output_tokens", "max_tokens", "maxOutputTokens", "max_completion_tokens"}, "最大输出 Token"); err != nil {
		return meta, err
	}
	if err := checkConflictingScalarAliases(root, []string{"sequential_image_generation", "sequentialImageGeneration"}, "组图生成"); err != nil {
		return meta, err
	}
	if err := checkConflictingScalarAliases(root, []string{"layer_decomposition", "layerDecomposition"}, "图层拆分"); err != nil {
		return meta, err
	}
	if raw, exists := root["sequential_image_generation_options"]; exists && raw != nil {
		if _, ok := raw.(map[string]any); !ok {
			return meta, errors.New("组图选项 sequential_image_generation_options 必须是对象")
		}
	}
	if raw, exists := root["layer_decomposition_options"]; exists && raw != nil {
		if _, ok := raw.(map[string]any); !ok {
			return meta, errors.New("图层拆分选项 layer_decomposition_options 必须是对象")
		}
	}
	if root["generationConfig"] != nil && root["generation_config"] != nil {
		return meta, errors.New("请求包含相互冲突的生成配置参数")
	}
	var genCfg map[string]any
	if cfg, ok := root["generationConfig"].(map[string]any); ok {
		genCfg = cfg
	} else if cfg, ok := root["generation_config"].(map[string]any); ok {
		genCfg = cfg
	}
	if genCfg != nil {
		if err := checkConflictingScalarAliases(genCfg, []string{"candidateCount", "candidate_count"}, "生成数量"); err != nil {
			return meta, err
		}
		if topCount, ok := firstNonNilAlias(root, "n", "count", "candidateCount", "candidate_count"); ok {
			if nestedCount, ok := firstNonNilAlias(genCfg, "candidateCount", "candidate_count"); ok && normalizedScalar(topCount) != normalizedScalar(nestedCount) {
				return meta, errors.New("请求包含相互冲突的生成数量参数")
			}
		}
		if err := checkConflictingScalarAliases(genCfg, []string{"maxOutputTokens", "max_output_tokens"}, "最大输出 Token"); err != nil {
			return meta, err
		}
		if topTokens, ok := firstNonNilAlias(root, "max_output_tokens", "max_tokens", "maxOutputTokens", "max_completion_tokens"); ok {
			if nestedTokens, ok := firstNonNilAlias(genCfg, "maxOutputTokens", "max_output_tokens"); ok && normalizedScalar(topTokens) != normalizedScalar(nestedTokens) {
				return meta, errors.New("请求包含相互冲突的最大输出 Token 参数")
			}
		}
		if genCfg["imageConfig"] != nil && genCfg["image_config"] != nil {
			return meta, errors.New("请求包含相互冲突的图片配置参数")
		}
		var imgCfg map[string]any
		if cfg, ok := genCfg["imageConfig"].(map[string]any); ok {
			imgCfg = cfg
		} else if cfg, ok := genCfg["image_config"].(map[string]any); ok {
			imgCfg = cfg
		}
		if imgCfg != nil {
			if err := checkConflictingScalarAliases(imgCfg, []string{"imageSize", "image_size"}, "分辨率"); err != nil {
				return meta, err
			}
			if err := checkConflictingScalarAliases(imgCfg, []string{"aspectRatio", "aspect_ratio"}, "画幅比例"); err != nil {
				return meta, err
			}
			if topRes, ok := firstNonNilAlias(root, "resolution", "imageResolution", "image_resolution"); ok {
				if nestedRes, ok := firstNonNilAlias(imgCfg, "imageSize", "image_size"); ok && normalizedScalar(topRes) != normalizedScalar(nestedRes) {
					return meta, errors.New("请求包含相互冲突的分辨率参数")
				}
			}
			if topRatio, ok := firstNonNilAlias(root, "aspect_ratio", "aspectRatio"); ok {
				if nestedRatio, ok := firstNonNilAlias(imgCfg, "aspectRatio", "aspect_ratio"); ok && normalizedScalar(topRatio) != normalizedScalar(nestedRatio) {
					return meta, errors.New("请求包含相互冲突的画幅比例参数")
				}
			}
		}
	}
	return meta, nil
}

func parseStrictJSONObject(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	val, err := decodeStrictJSONValue(dec, 0, "")
	if err != nil {
		return nil, err
	}
	obj, ok := val.(map[string]any)
	if !ok {
		return nil, nil
	}
	return obj, nil
}

// Only retain the small control/billing subtrees needed by validateProxyJSONParams.
// All other subtrees (such as multi-MB base64 media payloads in messages/contents/instances)
// are still strictly validated for duplicate keys and depth, but immediately discarded.
func shouldRetainProxyJSONKey(depth int, parentKey string, key string) bool {
	if depth == 0 {
		switch key {
		case "model", "stream", "seconds", "duration", "n", "count", "candidateCount", "candidate_count",
			"resolution", "imageResolution", "image_resolution",
			"aspect_ratio", "aspectRatio",
			"max_output_tokens", "max_tokens", "maxOutputTokens", "max_completion_tokens",
			"generationConfig", "generation_config",
			"sequential_image_generation", "sequentialImageGeneration", "sequential_image_generation_options",
			"layer_decomposition", "layerDecomposition", "layer_decomposition_options":
			return true
		}
		return false
	}
	if depth == 1 && (parentKey == "sequential_image_generation_options" || parentKey == "layer_decomposition_options") {
		return key == "max_images"
	}
	if depth == 1 && (parentKey == "generationConfig" || parentKey == "generation_config") {
		switch key {
		case "candidateCount", "candidate_count", "maxOutputTokens", "max_output_tokens", "imageConfig", "image_config":
			return true
		}
		return false
	}
	if depth == 2 && (parentKey == "imageConfig" || parentKey == "image_config") {
		switch key {
		case "imageSize", "image_size", "aspectRatio", "aspect_ratio":
			return true
		}
		return false
	}
	return false
}

func decodeStrictJSONValue(dec *json.Decoder, depth int, parentKey string) (any, error) {
	if depth > 32 {
		return nil, errors.New("JSON 嵌套层级过深")
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, errors.New("JSON 请求体解析失败")
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{})
		var out map[string]any
		if depth == 0 || parentKey == "generationConfig" || parentKey == "generation_config" || parentKey == "imageConfig" || parentKey == "image_config" || parentKey == "sequential_image_generation_options" || parentKey == "layer_decomposition_options" {
			out = make(map[string]any)
		}
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return nil, errors.New("JSON 请求体解析失败")
			}
			key, ok := keyTok.(string)
			if !ok {
				return nil, errors.New("JSON 请求体键名无效")
			}
			if _, dup := seen[key]; dup {
				return nil, fmt.Errorf("JSON 请求体包含重复字段 %q", key)
			}
			seen[key] = struct{}{}
			val, err := decodeStrictJSONValue(dec, depth+1, key)
			if err != nil {
				return nil, err
			}
			if out != nil && shouldRetainProxyJSONKey(depth, parentKey, key) {
				out[key] = val
			}
		}
		if _, err := dec.Token(); err != nil {
			return nil, errors.New("JSON 请求体解析失败")
		}
		return out, nil
	case '[':
		for dec.More() {
			if _, err := decodeStrictJSONValue(dec, depth+1, ""); err != nil {
				return nil, err
			}
		}
		if _, err := dec.Token(); err != nil {
			return nil, errors.New("JSON 请求体解析失败")
		}
		return nil, nil
	default:
		return nil, errors.New("JSON 请求体格式无效")
	}
}

func normalizedScalar(v any) string {
	return strings.ToLower(strings.TrimSpace(fmt.Sprint(v)))
}

func firstNonNilAlias(obj map[string]any, keys ...string) (any, bool) {
	for _, key := range keys {
		if v, exists := obj[key]; exists && v != nil && normalizedScalar(v) != "" {
			return v, true
		}
	}
	return nil, false
}

func checkConflictingScalarAliases(obj map[string]any, keys []string, label string) error {
	seen := ""
	hasSeen := false
	for _, key := range keys {
		val, exists := obj[key]
		if !exists || val == nil {
			continue
		}
		norm := normalizedScalar(val)
		if norm == "" {
			continue
		}
		if hasSeen && norm != seen {
			return fmt.Errorf("请求包含相互冲突的%s参数", label)
		}
		seen = norm
		hasSeen = true
	}
	return nil
}

func proxyRequestModel(contentType string, body []byte) string {
	mediaType, params, _ := mime.ParseMediaType(contentType)
	if strings.HasPrefix(mediaType, "multipart/") {
		reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		for {
			part, err := reader.NextPart()
			if err != nil {
				return ""
			}
			if part.FormName() == "model" {
				value, _ := io.ReadAll(io.LimitReader(part, 1024))
				return strings.TrimSpace(string(value))
			}
			_ = part.Close()
		}
	}
	var payload map[string]interface{}
	if json.Unmarshal(body, &payload) != nil {
		return ""
	}
	modelName, _ := payload["model"].(string)
	return strings.TrimSpace(modelName)
}

func proxyRequestModelForPath(requestPath string, contentType string, body []byte) string {
	if matches := geminiGeneratePath.FindStringSubmatch(requestPath); len(matches) == 3 {
		modelName, err := url.PathUnescape(matches[1])
		if err == nil {
			return strings.TrimPrefix(strings.TrimSpace(modelName), "models/")
		}
	}
	return proxyRequestModel(contentType, body)
}

func parsePositiveVideoSeconds(raw string) int64 {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0
	}
	if seconds, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
		if seconds > 0 {
			return seconds
		}
		return 0
	}
	if f, err := strconv.ParseFloat(trimmed, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f > 0 && f <= 86400 {
		return int64(math.Ceil(f))
	}
	return 0
}

func proxyRequestVideoSeconds(contentType string, body []byte) int64 {
	mediaType, params, _ := mime.ParseMediaType(contentType)
	if strings.HasPrefix(mediaType, "multipart/") {
		boundary := strings.TrimSpace(params["boundary"])
		if boundary == "" {
			return 0
		}
		reader := multipart.NewReader(bytes.NewReader(body), boundary)
		var maxSeconds int64
		for {
			part, err := reader.NextPart()
			if err != nil {
				return maxSeconds
			}
			name := part.FormName()
			if name == "seconds" || name == "duration" {
				value, _ := io.ReadAll(io.LimitReader(part, 32))
				_ = part.Close()
				if seconds := parsePositiveVideoSeconds(string(value)); seconds > maxSeconds {
					maxSeconds = seconds
				}
				continue
			}
			_ = part.Close()
		}
	}
	var payload map[string]any
	if json.Unmarshal(body, &payload) != nil {
		return 0
	}
	var maxSeconds int64
	for _, key := range []string{"seconds", "duration"} {
		value, exists := payload[key]
		if !exists || value == nil {
			continue
		}
		if seconds := parsePositiveVideoSeconds(fmt.Sprint(value)); seconds > maxSeconds {
			maxSeconds = seconds
		}
	}
	return maxSeconds
}
