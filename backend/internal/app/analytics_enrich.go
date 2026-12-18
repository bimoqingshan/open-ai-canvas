// 调用日志的费用估算与上游响应补全（请求 ID、视频 token、失败摘要）。

package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"gorm.io/gorm"
	"yingce/backend/internal/eventstream"
	"yingce/backend/internal/model"
	"yingce/backend/internal/protocol"
)

func (s *Service) estimateCallCost(log *model.ApiCallLog) {
	if log.Status == model.ApiCallStatusFailed && !log.UsageAvailable {
		return
	}
	pricing, err := s.repo.ModelPricing(log.ChannelID, log.Model, log.Capability)
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return
		}
		return
	}
	cost := int64(0)
	if log.Billable {
		cost = pricing.PerRequestMicros
	}
	cost += log.InputTokens * pricing.InputPerMillionMicros / 1_000_000
	cost += log.OutputTokens * pricing.OutputPerMillionMicros / 1_000_000
	cost += log.CachedTokens * pricing.CachedPerMillionMicros / 1_000_000
	cost += int64(log.MediaCount) * pricing.PerMediaMicros
	cost += int64(log.VideoSeconds) * pricing.PerVideoSecondMicros
	log.EstimatedCostMicros = cost
	log.CostAvailable = true
	log.Currency = pricing.Currency
}

func (s *Service) EnrichAPICallLog(log *model.ApiCallLog, responseBody []byte) {
	if log == nil {
		return
	}
	if log.ProviderRequestID == "" {
		log.ProviderRequestID = providerRequestIDFromPath(log.Path)
	}
	payloads := providerResponsePayloads(responseBody)
	for _, payload := range payloads {
		s.enrichAPICallLogPayload(log, payload)
	}
	s.enrichAPICallLogFailureSummary(log, responseBody)
}

func (s *Service) enrichAPICallLogFailureSummary(log *model.ApiCallLog, responseBody []byte) {
	if log.Status != model.ApiCallStatusFailed || log.StatusCode < 400 {
		return
	}
	userMessage := providerUserFacingErrorMessage(providerHTTPError{
		StatusCode: log.StatusCode,
		Body:       string(responseBody),
	})
	detail := strings.TrimSpace(log.Error)
	if detail == "" || detail == userMessage || strings.Contains(userMessage, "；上游："+detail) {
		log.Error = userMessage
		return
	}
	if strings.Contains(detail, userMessage) {
		return
	}
	log.Error = truncateRunes(userMessage+"；上游："+detail, 2_000)
}

func (s *Service) enrichAPICallLogPayload(log *model.ApiCallLog, payload map[string]any) {
	nestedTaskID := ""
	if data, ok := payload["data"].(map[string]any); ok {
		if log.Capability == "video" && strings.Contains(log.Path, "/v1/video/generations") {
			if extracted, err := firstJSONString(data, "task_id", "taskId"); err == nil {
				nestedTaskID = extracted
			}
		}
		for key, value := range data {
			if _, exists := payload[key]; !exists {
				payload[key] = value
			}
		}
	}
	// Responses API 的终态 SSE 把实际响应（包括 usage）放在 response 字段中。
	if response, ok := payload["response"].(map[string]any); ok {
		for key, value := range response {
			if _, exists := payload[key]; !exists {
				payload[key] = value
			}
		}
	}
	if log.Status == model.ApiCallStatusFailed {
		errorCode, errorMessage := providerFailureDetails(payload)
		log.ErrorCode = errorCode
		if errorMessage != "" {
			log.Error = errorMessage
		}
	}
	arkVideo := log.Capability == "video" && strings.Contains(log.Path, "/contents/generations/tasks")
	usage, _ := payload["usage"].(map[string]any)
	// Anthropic 流式把输入与缓存用量放在 message_start.message.usage，message_delta 只补输出。
	if message, ok := payload["message"].(map[string]any); ok && usage == nil {
		usage, _ = message["usage"].(map[string]any)
	}
	if log.Capability == "video" {
		log.InputTokens, log.CachedTokens, log.CacheWriteTokens = 0, 0, 0
		log.OutputTokens, log.UsageAvailable = videoCompletionTokens(payload, arkVideo)
	} else if usage != nil {
		applyTextTokenUsage(log, usage)
	}
	if usageMetadata, ok := payload["usageMetadata"].(map[string]any); ok && log.Capability != "video" {
		inputTokens, inputAvailable := firstInt64Value(usageMetadata, "promptTokenCount")
		outputTokens, outputAvailable := firstInt64Value(usageMetadata, "candidatesTokenCount")
		if inputAvailable {
			log.InputTokens = inputTokens
		}
		if outputAvailable {
			log.OutputTokens = outputTokens
		}
		if inputAvailable || outputAvailable {
			log.UsageAvailable = true
		}
		log.CachedTokens = firstInt64(usageMetadata, "cachedContentTokenCount")
	}
	if log.ProviderRequestID == "" && log.RequestKind != "poll" && log.RequestKind != "cancel" {
		keys := []string{"task_id", "taskId", "id", "name"}
		if log.Capability == "text" {
			keys = append(keys, "request_id")
		}
		extracted, _ := firstJSONString(payload, keys...)
		log.ProviderRequestID = firstNonEmpty(nestedTaskID, extracted)
	}
	log.ProviderStatus = strings.ToLower(firstNonEmpty(stringField(payload, "status"), log.ProviderStatus))
	if providerStatus := protocol.NormalizeStatus(log.ProviderStatus); providerStatus == protocol.StatusFailed || providerStatus == protocol.StatusCancelled {
		log.Status = model.ApiCallStatusFailed
		errorCode, errorMessage := providerFailureDetails(payload)
		log.ErrorCode = firstNonEmpty(errorCode, log.ErrorCode)
		log.Error = firstNonEmpty(errorMessage, log.Error)
	}
	if log.Capability == "image" {
		if data, ok := payload["data"].([]any); ok {
			log.MediaCount = len(data)
		} else if images, ok := payload["images"].([]any); ok {
			log.MediaCount = len(images)
		}
	}
}

// applyTextTokenUsage 把各协议的文本 usage 归一为：InputTokens 含缓存命中和缓存写入，
// CachedTokens 是缓存命中，CacheWriteTokens 是缓存写入。结算按 InputTokens - CachedTokens - CacheWriteTokens 计普通输入。
//
// OpenAI 兼容协议的 prompt_tokens / input_tokens 已包含缓存；百炼和 OpenRouter 的缓存写入分别在
// prompt_tokens_details.cache_creation_input_tokens 与 cache_write_tokens。Anthropic 原生 usage 的
// input_tokens 不含 cache_read_input_tokens 和 cache_creation_input_tokens，这里补齐成总输入。
func applyTextTokenUsage(log *model.ApiCallLog, usage map[string]any) {
	inputTokens, inputAvailable := firstInt64Value(usage, "input_tokens", "prompt_tokens")
	outputTokens, outputAvailable := firstInt64Value(usage, "output_tokens", "completion_tokens")
	if outputAvailable {
		log.OutputTokens = outputTokens
	}
	if inputAvailable || outputAvailable {
		log.UsageAvailable = true
	}
	inputDetails, hasInputDetails := usage["input_tokens_details"].(map[string]any)
	promptDetails, hasPromptDetails := usage["prompt_tokens_details"].(map[string]any)
	if hasInputDetails {
		log.CachedTokens = firstInt64(inputDetails, "cached_tokens", "cache_read_input_tokens")
	}
	if hasPromptDetails && log.CachedTokens == 0 {
		log.CachedTokens = firstInt64(promptDetails, "cached_tokens", "cache_read_input_tokens")
	}
	if log.CachedTokens == 0 {
		log.CachedTokens = firstInt64(usage, "cached_tokens", "cache_read_input_tokens", "prompt_cache_hit_tokens")
	}
	for _, details := range []map[string]any{inputDetails, promptDetails} {
		if written, ok := firstInt64Value(details, "cache_creation_input_tokens", "cache_write_tokens"); ok {
			log.CacheWriteTokens = written
		}
	}
	_, hasPromptTokens := usage["prompt_tokens"]
	written, hasWrite := firstInt64Value(usage, "cache_creation_input_tokens")
	read, hasRead := firstInt64Value(usage, "cache_read_input_tokens")
	// 只有带 Anthropic 缓存字段、且没有 OpenAI prompt_tokens / input_tokens_details 的 usage 才按“不含缓存”补齐，
	// LiteLLM 等网关把 cache_creation_input_tokens 放在 prompt_tokens 旁时是否已计入并不一致，保持原口径。
	if inputAvailable && !hasPromptTokens && !hasInputDetails && (hasWrite || hasRead) {
		log.CachedTokens, log.CacheWriteTokens = read, written
		inputTokens += read + written
	}
	if inputAvailable {
		log.InputTokens = inputTokens
	}
}

func videoCompletionTokens(payload map[string]any, arkProtocol bool) (int64, bool) {
	if status, exists := payload["status"]; exists {
		text, ok := status.(string)
		status := strings.ToLower(strings.TrimSpace(text))
		if !ok || (status != "succeeded" && (arkProtocol || (status != "completed" && status != "success"))) {
			return 0, false
		}
	}
	usage, _ := payload["usage"].(map[string]any)
	value, exists := usage["completion_tokens"]
	if !exists && !arkProtocol {
		value, exists = usage["output_tokens"]
	}
	if !exists {
		value = usage["total_tokens"]
	}
	// completion_tokens 一旦返回就是唯一结算依据，非法值不能用 total_tokens 掩盖。
	// JSON Number 保留整数精度，避免浮点取整把小数或超出 int64 的值变成可计费用量。
	number, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	tokens, err := number.Int64()
	if err != nil || tokens <= 0 {
		return 0, false
	}
	return tokens, true
}

const (
	maxProviderPayloadDecodeBytes = 4 << 20
	maxSSEAuditPreviewBytes       = 128 << 10
	maxSSEAuditFrameBytes         = 256 << 10
	maxSSEAuditInputFrameBytes    = 8 << 20
	maxSSEAuditOutputBytes        = 2 << 20
	maxSSEAuditTailFrames         = 16
	maxSSEAuditMessageBytes       = 2048
)

// SSEAuditCollector 在 SSE 流式传输期间增量提取首帧、尾帧和携带 usage/status/error 的元数据帧，
// 避免长流在内存里全量堆积或因头部 4 MiB 截断丢失末尾计费用量。
type SSEAuditCollector struct {
	decoder        eventstream.Decoder
	preview        bytes.Buffer
	firstFrame     string
	tailMetaFrames []string
	lastFrame      string
}

func NewSSEAuditCollector() *SSEAuditCollector {
	return &SSEAuditCollector{}
}

func (c *SSEAuditCollector) Feed(chunk []byte) {
	if c == nil || len(chunk) == 0 {
		return
	}
	if remaining := maxSSEAuditPreviewBytes - c.preview.Len(); remaining > 0 {
		_, _ = c.preview.Write(chunk[:min(len(chunk), remaining)])
	}
	c.decoder.Feed(chunk, func(_, raw string) {
		frame := strings.TrimSpace(raw)
		if frame == "" || frame == "[DONE]" {
			return
		}
		if len(frame) > maxSSEAuditFrameBytes {
			if len(frame) > maxSSEAuditInputFrameBytes || !isAuditRelevantSSEData(frame) {
				return
			}
			compact, ok := compactOversizedAuditSSEFrame(frame)
			if !ok {
				return
			}
			frame = compact
		}
		if c.firstFrame == "" {
			c.firstFrame = frame
		}
		c.lastFrame = frame
		if isAuditRelevantSSEData(frame) {
			c.tailMetaFrames = append(c.tailMetaFrames, frame)
			if len(c.tailMetaFrames) > maxSSEAuditTailFrames {
				c.tailMetaFrames = c.tailMetaFrames[len(c.tailMetaFrames)-maxSSEAuditTailFrames:]
			}
		}
	})
}

func (c *SSEAuditCollector) PreviewBody() []byte {
	if c == nil {
		return nil
	}
	return c.preview.Bytes()
}

func (c *SSEAuditCollector) AuditBody() []byte {
	if c == nil {
		return nil
	}
	// 先去重保留顺序：[firstFrame, tailMetaFrames..., lastFrame]，再按总字节上限优先保留首帧与最新尾帧。
	ordered := make([]string, 0, len(c.tailMetaFrames)+2)
	seen := make(map[string]struct{}, maxSSEAuditTailFrames+2)
	addFrame := func(frame string) {
		if frame == "" {
			return
		}
		if _, ok := seen[frame]; ok {
			return
		}
		seen[frame] = struct{}{}
		ordered = append(ordered, frame)
	}
	addFrame(c.firstFrame)
	for _, frame := range c.tailMetaFrames {
		addFrame(frame)
	}
	addFrame(c.lastFrame)
	if len(ordered) == 0 {
		return c.preview.Bytes()
	}

	formatted := make([]string, len(ordered))
	for i, frame := range ordered {
		formatted[i] = formatAuditSSEFrame(frame)
	}

	kept := make([]bool, len(formatted))
	usedBytes := 0
	tryKeep := func(idx int) {
		if kept[idx] {
			return
		}
		if usedBytes+len(formatted[idx]) <= maxSSEAuditOutputBytes || (usedBytes == 0 && len(formatted[idx]) < maxProviderPayloadDecodeBytes) {
			kept[idx] = true
			usedBytes += len(formatted[idx])
		}
	}
	tryKeep(0)
	if len(formatted) > 1 {
		tryKeep(len(formatted) - 1)
	}
	for idx := len(formatted) - 2; idx >= 1; idx-- {
		tryKeep(idx)
	}

	var out bytes.Buffer
	out.Grow(usedBytes)
	for idx, entry := range formatted {
		if kept[idx] {
			out.WriteString(entry)
		}
	}
	if out.Len() == 0 {
		return c.preview.Bytes()
	}
	return out.Bytes()
}

func formatAuditSSEFrame(frame string) string {
	var out bytes.Buffer
	lines := strings.Split(frame, "\n")
	for _, line := range lines {
		out.WriteString("data: ")
		out.WriteString(strings.TrimSuffix(line, "\r"))
		out.WriteByte('\n')
	}
	out.WriteByte('\n')
	return out.String()
}

func compactOversizedAuditSSEFrame(frame string) (string, bool) {
	payload, ok := decodeProviderResponsePayload([]byte(frame))
	if !ok {
		return "", false
	}
	compact := make(map[string]any, 16)
	copyAuditScalarKeys(payload, compact, "id", "task_id", "taskId", "name", "request_id", "type", "status", "task_status", "code", "msg", "fail_reason")
	if msg, ok := payload["message"].(string); ok {
		compact["message"] = truncateAuditString(msg, maxSSEAuditMessageBytes)
	}
	if usage, ok := payload["usage"].(map[string]any); ok {
		compact["usage"] = usage
	}
	if usageMeta, ok := payload["usageMetadata"].(map[string]any); ok {
		compact["usageMetadata"] = usageMeta
	}
	if errVal, exists := payload["error"]; exists && errVal != nil {
		compact["error"] = compactAuditErrorValue(errVal)
	}
	if resp, ok := payload["response"].(map[string]any); ok {
		compactResp := make(map[string]any, 6)
		copyAuditScalarKeys(resp, compactResp, "id", "status")
		if usage, ok := resp["usage"].(map[string]any); ok {
			compactResp["usage"] = usage
		}
		if errVal, exists := resp["error"]; exists && errVal != nil {
			compactResp["error"] = compactAuditErrorValue(errVal)
		}
		if incomplete, exists := resp["incomplete_details"]; exists && incomplete != nil {
			compactResp["incomplete_details"] = incomplete
		}
		if len(compactResp) > 0 {
			compact["response"] = compactResp
		}
	}
	if msgObj, ok := payload["message"].(map[string]any); ok {
		compactMsg := make(map[string]any, 5)
		copyAuditScalarKeys(msgObj, compactMsg, "id", "type", "status", "stop_reason")
		if usage, ok := msgObj["usage"].(map[string]any); ok {
			compactMsg["usage"] = usage
		}
		if len(compactMsg) > 0 {
			compact["message"] = compactMsg
		}
	}
	if dataObj, ok := payload["data"].(map[string]any); ok {
		compactData := make(map[string]any, 12)
		copyAuditScalarKeys(dataObj, compactData, "id", "task_id", "taskId", "name", "status", "code", "msg", "fail_reason")
		if msg, ok := dataObj["message"].(string); ok {
			compactData["message"] = truncateAuditString(msg, maxSSEAuditMessageBytes)
		}
		if errVal, exists := dataObj["error"]; exists && errVal != nil {
			compactData["error"] = compactAuditErrorValue(errVal)
		}
		if usage, ok := dataObj["usage"].(map[string]any); ok {
			compactData["usage"] = usage
		}
		if len(compactData) > 0 {
			compact["data"] = compactData
		}
	}
	if len(compact) == 0 {
		return "", false
	}
	encoded, err := json.Marshal(compact)
	if err != nil || len(encoded) == 0 || len(encoded) > maxSSEAuditFrameBytes {
		return "", false
	}
	return string(encoded), true
}

func copyAuditScalarKeys(src, dst map[string]any, keys ...string) {
	for _, key := range keys {
		val, exists := src[key]
		if !exists || val == nil {
			continue
		}
		switch v := val.(type) {
		case string:
			dst[key] = truncateAuditString(v, maxSSEAuditMessageBytes)
		case bool, json.Number, float64, int64:
			dst[key] = v
		}
	}
}

func compactAuditErrorValue(val any) any {
	switch v := val.(type) {
	case string:
		return truncateAuditString(v, maxSSEAuditMessageBytes)
	case map[string]any:
		out := make(map[string]any, 6)
		copyAuditScalarKeys(v, out, "code", "type", "status", "msg", "param", "message")
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

func truncateAuditString(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	return s[:maxBytes]
}

func isAuditRelevantSSEData(data string) bool {
	return strings.Contains(data, `"usage"`) ||
		strings.Contains(data, `"usageMetadata"`) ||
		strings.Contains(data, `"message_start"`) ||
		strings.Contains(data, `"message_delta"`) ||
		strings.Contains(data, `"response.completed"`) ||
		strings.Contains(data, `"response.failed"`) ||
		strings.Contains(data, `"error"`) ||
		strings.Contains(data, `"failed"`) ||
		strings.Contains(data, `"status"`)
}

func looksLikeBinaryMediaPayload(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	sample := data
	if len(sample) > 512 {
		sample = sample[:512]
	}
	return bytes.IndexByte(sample, 0) >= 0
}

func providerResponsePayloads(responseBody []byte) []map[string]any {
	if len(responseBody) == 0 || len(responseBody) > maxProviderPayloadDecodeBytes || looksLikeBinaryMediaPayload(responseBody) {
		return nil
	}
	if payload, ok := decodeProviderResponsePayload(responseBody); ok {
		return []map[string]any{payload}
	}

	// 收集 SSE data 帧后只对元信息相关帧做 JSON 解码，避免长文本流中上千个 delta 帧触发大量 map 分配。
	rawFrames := make([]string, 0, 32)
	var decoder eventstream.Decoder
	decoder.Feed(responseBody, func(_, raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed != "" && trimmed != "[DONE]" {
			rawFrames = append(rawFrames, trimmed)
		}
	})
	if len(rawFrames) == 0 {
		return nil
	}
	result := make([]map[string]any, 0, min(len(rawFrames), 32))
	decodeAll := len(rawFrames) <= 32
	for idx, raw := range rawFrames {
		if !decodeAll && idx != 0 && idx != len(rawFrames)-1 && !isAuditRelevantSSEData(raw) {
			continue
		}
		if event, ok := decodeProviderResponsePayload([]byte(raw)); ok {
			result = append(result, event)
		}
	}
	return result
}

func decodeProviderResponsePayload(data []byte) (map[string]any, bool) {
	if !json.Valid(data) {
		return nil, false
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var payload map[string]any
	err := decoder.Decode(&payload)
	return payload, err == nil && payload != nil
}

func providerRequestIDFromPath(path string) string {
	parts := strings.Split(strings.Trim(strings.TrimSpace(path), "/"), "/")
	for index := len(parts) - 1; index >= 0; index-- {
		part := strings.TrimSpace(parts[index])
		if part == "" || part == "content" || part == "download" {
			continue
		}
		if index > 0 && (parts[index-1] == "videos" || parts[index-1] == "tasks") {
			return part
		}
		break
	}
	return ""
}

func firstInt64(values map[string]any, keys ...string) int64 {
	value, _ := firstInt64Value(values, keys...)
	return value
}

func firstInt64Value(values map[string]any, keys ...string) (int64, bool) {
	for _, key := range keys {
		switch value := values[key].(type) {
		case float64:
			return int64(value), true
		case int64:
			return value, true
		case json.Number:
			parsed, err := value.Int64()
			return parsed, err == nil
		}
	}
	return 0, false
}
