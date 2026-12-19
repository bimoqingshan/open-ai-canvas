// Agent 模型步的流式（SSE）解析：把三种协议的增量事件拼成完整的文本、推理与工具调用。
//
// 工具调用参数按 index/ID 逐段拼接；解析器只在 flush 时产出结果，中途断流视为失败而不是截断成功。

package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"

	"yingce/backend/internal/eventstream"
	"yingce/backend/internal/model"
)

func postStreamingAgent(ctx context.Context, config providerConfig, path string, body map[string]interface{}, protocol string, onDelta func(string), onReasoning ...func(string)) (map[string]interface{}, error) {
	body["stream"] = true
	if protocol == "chat-completion" {
		if err := ensureChatCompletionStreamUsage(body); err != nil {
			return nil, err
		}
	}
	newParser := func() *streamingAgentParser {
		parser := newStreamingAgentRequestParser(protocol, body, onDelta)
		if len(onReasoning) > 0 {
			parser.emitReasoning = onReasoning[0]
		}
		return parser
	}
	parser := newParser()
	data, mimeType, err := postStreamingBinary(ctx, config, path, body, parser.consume)
	if err != nil && protocol == "chat-completion" && streamUsageOptionRejected(err) {
		// 宿主补的 stream_options 被严格 schema 的上游拒收：去掉后重试一次，见 streamUsageOptionRejected。
		delete(body, "stream_options")
		parser = newParser()
		data, mimeType, err = postStreamingBinary(ctx, config, path, body, parser.consume)
	}
	if err != nil {
		return nil, err
	}
	if !strings.Contains(strings.ToLower(mimeType), "event-stream") {
		var payload map[string]interface{}
		if err := json.Unmarshal(data, &payload); err != nil {
			return nil, fmt.Errorf("Agent 接口返回格式无效：%w", err)
		}
		return parseAgentToolPayload(payload, protocol)
	}
	parser.flush()
	return parser.result()
}

type streamingAgentToolCall struct {
	id        string
	itemID    string
	name      string
	arguments strings.Builder
}

type claudeThinkingBuilder struct {
	kind      string
	data      string
	thinking  strings.Builder
	signature strings.Builder
}

type streamingAgentParser struct {
	protocol      string
	frames        eventstream.Decoder
	text          strings.Builder
	reasoning     strings.Builder
	toolCalls     map[int]*streamingAgentToolCall
	toolCallByID  map[string]int
	completed     map[string]interface{}
	terminal      bool
	diagnostic    model.AgentToolStreamDiagnostic
	err           error
	emit          func(string)
	emitReasoning func(string)
	// claudeThinking 按内容块下标收集 Claude thinking / redacted_thinking 原文与签名，供多轮原样回传。
	claudeThinking   map[int]*claudeThinkingBuilder
	maxBytes         int
	accumulatedBytes int
}

const (
	streamingAgentMaxToolCalls      = 512
	streamingAgentMaxThinkingBlocks = 128
)

func (p *streamingAgentParser) reserveBytes(n int) bool {
	if n <= 0 {
		return p.err == nil
	}
	limit := p.maxBytes
	if limit <= 0 {
		limit = int(providerBufferedResponseLimit)
	}
	if p.accumulatedBytes+n > limit || p.accumulatedBytes > limit-n {
		p.err = errors.New("上游流式输出超过内存上限")
		return false
	}
	p.accumulatedBytes += n
	return true
}

func newStreamingAgentParser(protocol string, emit func(string)) *streamingAgentParser {
	return &streamingAgentParser{
		protocol:     protocol,
		toolCalls:    map[int]*streamingAgentToolCall{},
		toolCallByID: map[string]int{},
		emit:         emit,
		maxBytes:     int(providerBufferedResponseLimit),
	}
}

func newStreamingAgentRequestParser(protocol string, body map[string]any, emit func(string)) *streamingAgentParser {
	parser := newStreamingAgentParser(protocol, emit)
	for _, field := range []string{"max_completion_tokens", "max_tokens", "max_output_tokens"} {
		if limit := intFromAny(body[field]); limit > 0 {
			parser.diagnostic.MaxOutputTokens = limit
			break
		}
	}
	return parser
}

const agentToolStreamOutputLimit = "output_limit"

type agentToolStreamError struct {
	error
	diagnostic model.AgentToolStreamDiagnostic
}

func (e *agentToolStreamError) Unwrap() error { return e.error }

func (p *streamingAgentParser) streamFailure(failure string, cause error) error {
	diagnostic := p.diagnostic
	diagnostic.Failure = failure
	return &agentToolStreamError{error: cause, diagnostic: diagnostic}
}

func (p *streamingAgentParser) consume(mimeType string, chunk []byte) error {
	if p == nil || !strings.Contains(strings.ToLower(mimeType), "event-stream") || len(chunk) == 0 {
		return nil
	}
	p.frames.Feed(chunk, p.consumeEvent)
	return p.err
}

func (p *streamingAgentParser) flush() {
	p.frames = eventstream.Decoder{}
}

func (p *streamingAgentParser) consumeEvent(eventName, data string) {
	if p.err != nil {
		return
	}
	raw := strings.TrimSpace(data)
	if raw == "" {
		return
	}
	if raw == "[DONE]" {
		p.terminal = true
		return
	}
	var payload map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		p.err = fmt.Errorf("Agent 流式事件解析失败：%w", err)
		return
	}
	if err := validateTextPayload(payload); err != nil {
		p.err = err
		return
	}
	switch p.protocol {
	case "responses":
		p.consumeResponsesEvent(eventName, payload)
	case "claude-api":
		p.consumeClaudeEvent(payload)
	default:
		p.consumeChatCompletionEvent(payload)
	}
}

func (p *streamingAgentParser) consumeResponsesEvent(eventName string, payload map[string]interface{}) {
	eventType := firstNonEmptyString(strings.TrimSpace(eventName), stringField(payload, "type"))
	switch eventType {
	case "response.output_text.delta", "output_text.delta":
		p.appendText(stringField(payload, "delta"))
	case "response.reasoning.delta", "response.reasoning_text.delta", "response.reasoning_summary_text.delta":
		p.appendReasoning(stringField(payload, "delta"))
	case "response.completed":
		p.terminal = true
		p.completed, _ = payload["response"].(map[string]interface{})
	case "response.incomplete":
		p.terminal = true
		resp, _ := payload["response"].(map[string]interface{})
		if details, _ := resp["incomplete_details"].(map[string]interface{}); stringField(details, "reason") == "max_output_tokens" || stringField(details, "reason") == "" {
			p.diagnostic.FinishReason = "length"
		}
	case "response.failed":
		p.terminal = true
		response, _ := payload["response"].(map[string]interface{})
		errorValue, _ := response["error"].(map[string]interface{})
		p.err = errors.New(defaultString(stringField(errorValue, "message"), "Responses 上游返回失败"))
	case "response.output_item.added":
		item, _ := payload["item"].(map[string]interface{})
		if stringField(item, "type") == "function_call" {
			index := intField(payload, "output_index", len(p.toolCalls))
			p.setToolCall(index, firstNonEmptyString(stringField(item, "call_id"), stringField(item, "id")), stringField(item, "id"), stringField(item, "name"), stringField(item, "arguments"))
		}
	case "response.function_call_arguments.delta":
		index := p.responseToolCallIndex(payload)
		delta := stringField(payload, "delta")
		if call := p.toolCall(index); call != nil && p.reserveBytes(len(delta)) {
			call.arguments.WriteString(delta)
		}
	case "response.function_call_arguments.done":
		index := p.responseToolCallIndex(payload)
		if arguments := stringField(payload, "arguments"); arguments != "" {
			if call := p.toolCall(index); call != nil && p.reserveBytes(len(arguments)) {
				call.arguments.Reset()
				call.arguments.WriteString(arguments)
			}
		}
	}
}

func (p *streamingAgentParser) responseToolCallIndex(payload map[string]interface{}) int {
	itemID := firstNonEmptyString(stringField(payload, "item_id"), stringField(payload, "call_id"))
	if index, ok := p.toolCallByID[itemID]; ok {
		return index
	}
	return intField(payload, "output_index", len(p.toolCalls))
}

// 万有引力的 DeepSeek 渠道把已重试的 502 放在首个 assistant delta 中，并在随后发出 usage。
// 使用上游完整的诊断头，避免把正常回答里对 502 的描述判成失败。
var deepSeekGateway502Banner = regexp.MustCompile(`^AI provider temporarily unavailable\n----\nRequest ID: req_[a-zA-Z0-9]+\nRef: [0-9.]+\nUpstreamResponseCode: 502\nModel: deepseek-v4\.1-flash-1017\n----\n`)

func (p *streamingAgentParser) consumeChatCompletionEvent(payload map[string]interface{}) {
	if usage, _ := payload["usage"].(map[string]interface{}); usage != nil {
		if tokens := intField(usage, "completion_tokens", -1); tokens >= 0 {
			p.diagnostic.CompletionTokens = &tokens
		}
	}
	choices, _ := payload["choices"].([]interface{})
	for _, value := range choices {
		choice, _ := value.(map[string]interface{})
		if reason := stringField(choice, "finish_reason"); reason != "" {
			p.terminal = true
			// Keep a controlled protocol value in task diagnostics. One length-limited
			// choice is enough to make the assembled batch incomplete.
			if p.diagnostic.FinishReason != "length" {
				switch reason {
				case "length", "tool_calls", "stop", "function_call", "content_filter":
					p.diagnostic.FinishReason = reason
				default:
					p.diagnostic.FinishReason = "other"
				}
			}
		}
		delta, _ := choice["delta"].(map[string]interface{})
		text := streamContentText(delta["content"])
		if p.text.Len() == 0 && stringField(payload, "model") == "deepseek-v4.1-flash-1017" && stringField(delta, "role") == "assistant" && deepSeekGateway502Banner.MatchString(text) && strings.Contains(text, "\n- This was retried automatically.") {
			p.err = errors.New("模型服务暂时不可用（HTTP 502），上游已重试")
			return
		}
		p.appendText(text)
		p.appendReasoning(firstRawString(stringField(delta, "reasoning_content"), stringField(delta, "reasoning"), stringField(delta, "reasoning_text")))
		for fallbackIndex, toolValue := range interfaceSlice(delta["tool_calls"]) {
			tool, _ := toolValue.(map[string]interface{})
			index := intField(tool, "index", fallbackIndex)
			function, _ := tool["function"].(map[string]interface{})
			current := p.toolCall(index)
			if current == nil {
				return
			}
			if id := stringField(tool, "id"); id != "" {
				current.id = id
				p.toolCallByID[id] = index
			}
			if name := stringField(function, "name"); name != "" {
				if !p.reserveBytes(len(name)) {
					return
				}
				current.name += name
			}
			args := stringField(function, "arguments")
			if !p.reserveBytes(len(args)) {
				return
			}
			current.arguments.WriteString(args)
		}
	}
}

func (p *streamingAgentParser) consumeClaudeEvent(payload map[string]interface{}) {
	switch stringField(payload, "type") {
	case "content_block_start":
		block, _ := payload["content_block"].(map[string]interface{})
		index := intField(payload, "index", len(p.toolCalls))
		switch stringField(block, "type") {
		case "text":
			p.appendText(stringField(block, "text"))
		case "thinking":
			thinking := firstRawString(stringField(block, "thinking"), stringField(block, "text"))
			p.appendReasoning(thinking)
			if p.err != nil {
				return
			}
			tb := p.claudeThinkingBlock(index, "thinking")
			if tb == nil {
				return
			}
			if !p.reserveBytes(len(thinking)) {
				return
			}
			tb.thinking.WriteString(thinking)
			if signature := stringField(block, "signature"); signature != "" {
				if !p.reserveBytes(len(signature)) {
					return
				}
				tb.signature.WriteString(signature)
			}
		case "redacted_thinking":
			tb := p.claudeThinkingBlock(index, "redacted_thinking")
			if tb == nil {
				return
			}
			data := stringField(block, "data")
			if !p.reserveBytes(len(data)) {
				return
			}
			tb.data = data
		case "tool_use":
			arguments := ""
			if input := block["input"]; input != nil {
				if encoded, err := json.Marshal(input); err == nil && string(encoded) != "{}" {
					arguments = string(encoded)
				}
			}
			p.setToolCall(index, stringField(block, "id"), "", stringField(block, "name"), arguments)
		}
	case "content_block_delta":
		delta, _ := payload["delta"].(map[string]interface{})
		index := intField(payload, "index", len(p.toolCalls)-1)
		if stringField(delta, "type") == "text_delta" {
			p.appendText(stringField(delta, "text"))
		}
		if stringField(delta, "type") == "thinking_delta" {
			thinking := firstRawString(stringField(delta, "thinking"), stringField(delta, "text"))
			p.appendReasoning(thinking)
			if p.err != nil {
				return
			}
			if tb := p.claudeThinkingBlock(index, "thinking"); tb != nil && p.reserveBytes(len(thinking)) {
				tb.thinking.WriteString(thinking)
			}
		}
		if stringField(delta, "type") == "signature_delta" {
			sig := stringField(delta, "signature")
			if tb := p.claudeThinkingBlock(index, "thinking"); tb != nil && p.reserveBytes(len(sig)) {
				tb.signature.WriteString(sig)
			}
		}
		if stringField(delta, "type") == "input_json_delta" {
			partial := stringField(delta, "partial_json")
			if call := p.toolCall(index); call != nil && p.reserveBytes(len(partial)) {
				call.arguments.WriteString(partial)
			}
		}
	case "message_delta":
		delta, _ := payload["delta"].(map[string]interface{})
		if stopReason := stringField(delta, "stop_reason"); stopReason != "" {
			p.terminal = true
			if stopReason == "max_tokens" {
				p.diagnostic.FinishReason = "length"
			}
		}
	case "message_stop":
		p.terminal = true
	case "error":
		errValue, _ := payload["error"].(map[string]interface{})
		p.err = errors.New(defaultString(stringField(errValue, "message"), "Claude 上游返回失败"))
	}
}

func resultString(value map[string]interface{}, key string) string {
	return stringField(value, key)
}

func (p *streamingAgentParser) claudeThinkingBlock(index int, kind string) *claudeThinkingBuilder {
	if p.claudeThinking == nil {
		p.claudeThinking = map[int]*claudeThinkingBuilder{}
	}
	block := p.claudeThinking[index]
	if block == nil {
		if len(p.claudeThinking) >= streamingAgentMaxThinkingBlocks {
			p.err = errors.New("上游思考块数量超过上限")
			return nil
		}
		block = &claudeThinkingBuilder{kind: kind}
		p.claudeThinking[index] = block
	}
	return block
}

func (p *streamingAgentParser) claudeThinkingBlocks() []interface{} {
	if len(p.claudeThinking) == 0 {
		return nil
	}
	indices := make([]int, 0, len(p.claudeThinking))
	for index := range p.claudeThinking {
		indices = append(indices, index)
	}
	sort.Ints(indices)
	blocks := make([]interface{}, 0, len(indices))
	for _, index := range indices {
		tb := p.claudeThinking[index]
		block := map[string]interface{}{"type": tb.kind}
		if tb.kind == "redacted_thinking" {
			block["data"] = tb.data
		} else {
			block["thinking"] = tb.thinking.String()
			if tb.signature.Len() > 0 {
				block["signature"] = tb.signature.String()
			}
		}
		blocks = append(blocks, block)
	}
	return blocks
}

func (p *streamingAgentParser) appendText(delta string) {
	if delta == "" {
		return
	}
	if !p.reserveBytes(len(delta)) {
		return
	}
	p.text.WriteString(delta)
	if p.emit != nil {
		p.emit(delta)
	}
}

func (p *streamingAgentParser) appendReasoning(delta string) {
	if delta == "" {
		return
	}
	if !p.reserveBytes(len(delta)) {
		return
	}
	p.reasoning.WriteString(delta)
	if p.emitReasoning != nil {
		p.emitReasoning(delta)
	}
}

func (p *streamingAgentParser) toolCall(index int) *streamingAgentToolCall {
	if index < 0 {
		index = 0
	}
	if p.toolCalls[index] == nil {
		if len(p.toolCalls) >= streamingAgentMaxToolCalls {
			p.err = errors.New("上游工具调用数量超过上限")
			return nil
		}
		p.toolCalls[index] = &streamingAgentToolCall{}
	}
	return p.toolCalls[index]
}

func (p *streamingAgentParser) setToolCall(index int, id string, itemID string, name string, arguments string) {
	call := p.toolCall(index)
	if call == nil {
		return
	}
	if !p.reserveBytes(len(name) + len(arguments)) {
		return
	}
	call.id, call.itemID, call.name = id, itemID, name
	call.arguments.Reset()
	call.arguments.WriteString(arguments)
	if id != "" {
		p.toolCallByID[id] = index
	}
	if itemID != "" {
		p.toolCallByID[itemID] = index
	}
}

func (p *streamingAgentParser) result() (map[string]interface{}, error) {
	if p.err != nil {
		return nil, p.err
	}
	if !p.terminal {
		return nil, p.streamFailure("stream_interrupted", errors.New("上游流式响应提前中断：未收到结束标记"))
	}
	if p.diagnostic.FinishReason == "length" && len(p.toolCalls) > 0 {
		return nil, p.streamFailure(agentToolStreamOutputLimit, agentModelFailure(agentModelFailureArguments, errors.New("上游达到输出长度上限，工具调用批次未完成")))
	}
	if p.completed != nil {
		result, err := parseAgentToolPayload(p.completed, p.protocol)
		if err != nil {
			return nil, err
		}
		if p.text.Len() > 0 {
			result["text"] = p.text.String()
		}
		if p.reasoning.Len() > 0 {
			result["reasoning"] = p.reasoning.String()
		}
		markAgentReasoningWire(result, p.protocol)
		return result, nil
	}
	result := map[string]interface{}{"mode": "text", "text": p.text.String(), "toolCalls": []interface{}{}}
	if p.reasoning.Len() > 0 {
		result["reasoning"] = p.reasoning.String()
	}
	if blocks := p.claudeThinkingBlocks(); len(blocks) > 0 {
		result["reasoningBlocks"] = blocks
	}
	markAgentReasoningWire(result, p.protocol)
	indices := make([]int, 0, len(p.toolCalls))
	for index := range p.toolCalls {
		indices = append(indices, index)
	}
	sort.Ints(indices)
	calls := make([]interface{}, 0, len(indices))
	for _, index := range indices {
		call := p.toolCalls[index]
		if call == nil || strings.TrimSpace(call.id) == "" || strings.TrimSpace(call.name) == "" {
			continue
		}
		arguments := call.arguments.String()
		if strings.TrimSpace(arguments) == "" {
			arguments = "{}"
		}
		var parsed interface{}
		if err := json.Unmarshal([]byte(arguments), &parsed); err != nil {
			return nil, p.streamFailure("invalid_tool_arguments", agentModelFailure(agentModelFailureArguments, fmt.Errorf("Agent 工具参数不是完整 JSON：%w", err)))
		}
		mapped := map[string]interface{}{"id": call.id, "type": "function", "function": map[string]interface{}{"name": call.name, "arguments": arguments}}
		if call.itemID != "" {
			mapped["item_id"] = call.itemID
		}
		calls = append(calls, mapped)
	}
	result["toolCalls"] = calls
	if p.text.Len() == 0 && len(calls) == 0 {
		return nil, agentModelFailure(agentModelFailureEmpty, errors.New("画布 Agent 接口没有返回内容"))
	}
	return result, nil
}

func intField(value map[string]interface{}, key string, fallback int) int {
	number, ok := value[key].(float64)
	if !ok || math.IsNaN(number) || math.IsInf(number, 0) {
		return fallback
	}
	return int(number)
}

func extractResponseReasoning(payload map[string]interface{}) string {
	var chunks []string
	for _, value := range interfaceSlice(payload["output"]) {
		item, _ := value.(map[string]interface{})
		if stringField(item, "type") != "reasoning" {
			continue
		}
		for _, key := range []string{"summary", "content"} {
			for _, part := range interfaceSlice(item[key]) {
				record, _ := part.(map[string]interface{})
				if text := strings.TrimSpace(stringField(record, "text")); text != "" {
					chunks = append(chunks, text)
				}
			}
		}
	}
	return strings.Join(chunks, "\n")
}

func interfaceSlice(value interface{}) []interface{} {
	items, _ := value.([]interface{})
	return items
}

func cloneStringAnyMap(value map[string]interface{}) map[string]interface{} {
	cloned := make(map[string]interface{}, len(value)+1)
	for key, item := range value {
		cloned[key] = item
	}
	return cloned
}
