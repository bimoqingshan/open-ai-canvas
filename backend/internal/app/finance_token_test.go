package app

import (
	"encoding/json"
	"strings"
	"testing"

	"yingce/backend/internal/model"
)

func TestSupportsTokenBillingForVolcengineArkVideo(t *testing.T) {
	if !supportsTokenBilling("text", model.ChannelInterfaceChatCompletion) {
		t.Fatal("text protocol should support Token billing")
	}
	if !supportsTokenBilling("video", model.ChannelInterfaceVolcengineArkVideo) {
		t.Fatal("Volcengine Ark video should support Token billing")
	}
	if !supportsTokenBilling("video", model.ChannelInterfaceNewAPIVideo) {
		t.Fatal("all video protocols must support formula-based Token billing")
	}
	if !supportsTokenBilling("audio", model.ChannelInterfaceEvoLinkQwenAudioTTS) || supportsTokenBilling("audio", model.ChannelInterfaceEvoLinkSeedAudio) {
		t.Fatal("only Qwen TTS audio may use provider token usage")
	}
}

func TestEstimateQwenAudioTokensFromSpokenText(t *testing.T) {
	estimate := estimateTaskBillingTokens(map[string]any{"prompt": "你好，今天的天气很好。"}, "audio")
	if estimate.InputTokens <= 0 || estimate.OutputTokens < estimate.InputTokens || estimate.OutputTokens == 4096 {
		t.Fatalf("audio token estimate = %#v", estimate)
	}
}

func TestEstimateArkVideoTokensUsesPixelFrameEstimate(t *testing.T) {
	estimate := estimateArkVideoTokens(map[string]any{
		"config": map[string]any{
			"model": "doubao-seedance-1-5-pro", "videoSeconds": "5", "vquality": "720", "size": "16:9",
		},
	})
	// 官方公式 1280*720*5*24/1024 = 108000；平台另预留 10%。
	if estimate.Err != nil || estimate.InputTokens != 0 || estimate.OutputTokens != 118800 {
		t.Fatalf("estimateArkVideoTokens() = %#v", estimate)
	}
}

func TestEstimateArkVideoTokensIncludesUnknownReferenceVideo(t *testing.T) {
	estimate := estimateArkVideoTokens(map[string]any{
		"config": map[string]any{
			"model": "doubao-seedance-2-0", "videoSeconds": "5", "vquality": "720p", "size": "16:9",
		},
		"referenceVideos": []any{map[string]any{"id": "video-1"}},
	})
	if estimate.Err != nil || estimate.OutputTokens != 475200 || !estimate.Video.ReferenceDurationEstimated {
		t.Fatalf("estimateArkVideoTokens() = %#v", estimate)
	}
}

func TestEstimateVideoTokensIncludesLongReferenceDuration(t *testing.T) {
	estimate := estimateArkVideoTokens(map[string]any{
		"config": map[string]any{
			"model": "doubao-seedance-2-0", "videoSeconds": "5", "vquality": "720p", "size": "16:9",
		},
		"referenceVideos": []any{map[string]any{"id": "video-1", "durationMs": int64(60_000)}},
	})
	if estimate.Err != nil || estimate.Video.ReferenceSeconds != 60 || estimate.Video.FormulaTokens != 1_404_000 {
		t.Fatalf("reference duration must be counted without silent capping: %#v", estimate)
	}
}

func TestTokenEstimateAmountAllowsVideoOutputOnly(t *testing.T) {
	amount, err := tokenEstimateAmount(&model.ChannelModel{OutputTokenPriceMicrocredits: 16_000_000}, tokenBillingEstimate{OutputTokens: 119790}, 10_000)
	if err != nil {
		t.Fatalf("tokenEstimateAmount() error = %v", err)
	}
	if amount != 1_916_640 {
		t.Fatalf("tokenEstimateAmount() = %d", amount)
	}
}

func TestEnrichAPICallLogReadsArkVideoUsage(t *testing.T) {
	log := &model.ApiCallLog{Capability: "video", Path: "/api/v3/contents/generations/tasks/cgt-test"}
	(&Service{}).EnrichAPICallLog(log, []byte(`{"id":"cgt-test","status":"succeeded","usage":{"completion_tokens":108900,"total_tokens":108900}}`))
	if !log.UsageAvailable || log.InputTokens != 0 || log.OutputTokens != 108900 {
		t.Fatalf("EnrichAPICallLog() = %#v", log)
	}

	fallback := &model.ApiCallLog{Capability: "video", Path: "/api/v3/contents/generations/tasks/cgt-test"}
	(&Service{}).EnrichAPICallLog(fallback, []byte(`{"usage":{"total_tokens":35800}}`))
	if !fallback.UsageAvailable || fallback.OutputTokens != 35800 {
		t.Fatalf("EnrichAPICallLog() total_tokens fallback = %#v", fallback)
	}

	missing := &model.ApiCallLog{Capability: "video", Path: "/api/v3/contents/generations/tasks/cgt-test"}
	(&Service{}).EnrichAPICallLog(missing, []byte(`{"usage":{}}`))
	if missing.UsageAvailable {
		t.Fatalf("EnrichAPICallLog() accepted empty Ark usage: %#v", missing)
	}
}

func TestEnrichAPICallLogPrefersNewAPIChannel2NestedTaskID(t *testing.T) {
	tests := []struct {
		name    string
		payload string
	}{
		{name: "snake case", payload: `{"id":"wrapper-id","data":{"task_id":"task-snake"}}`},
		{name: "camel case", payload: `{"id":"wrapper-id","data":{"taskId":"task-camel"}}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			log := &model.ApiCallLog{Capability: "video", Path: "/v1/video/generations"}
			(&Service{}).EnrichAPICallLog(log, []byte(test.payload))
			if !strings.HasPrefix(log.ProviderRequestID, "task-") {
				t.Fatalf("ProviderRequestID = %q, want nested upstream task ID", log.ProviderRequestID)
			}
		})
	}
}

func TestEnrichAPICallLogKeepsUserFacingAndUpstreamFailureDetails(t *testing.T) {
	log := &model.ApiCallLog{
		Status:     model.ApiCallStatusFailed,
		StatusCode: 400,
		Error:      "上游 HTTP 400",
	}
	(&Service{}).EnrichAPICallLog(log, []byte(`{"error":{"code":"invalid_request","message":"invalid parameter: size"}}`))
	if !strings.Contains(log.Error, "模型服务拒绝了请求，请检查模型和参数") {
		t.Fatalf("EnrichAPICallLog() missing user-facing category: %q", log.Error)
	}
	if !strings.Contains(log.Error, "invalid parameter: size") {
		t.Fatalf("EnrichAPICallLog() missing upstream detail: %q", log.Error)
	}
	if log.ErrorCode != "invalid_request" {
		t.Fatalf("EnrichAPICallLog() error code = %q", log.ErrorCode)
	}
}

func TestEnrichAPICallLogReadsChatCompletionStreamUsage(t *testing.T) {
	log := &model.ApiCallLog{Capability: "text", Path: "/v1/chat/completions"}
	stream := []byte("data: {\"id\":\"chatcmpl-test\",\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n" +
		"data: {\"id\":\"chatcmpl-test\",\"choices\":[],\"usage\":{\"prompt_tokens\":23,\"completion_tokens\":7,\"prompt_tokens_details\":{\"cached_tokens\":5}}}\n\n" +
		"data: [DONE]\n\n")
	(&Service{}).EnrichAPICallLog(log, stream)
	if !log.UsageAvailable || log.InputTokens != 23 || log.OutputTokens != 7 || log.CachedTokens != 5 {
		t.Fatalf("EnrichAPICallLog() = %#v", log)
	}
}

func TestEnrichAPICallLogReadsResponsesStreamUsage(t *testing.T) {
	log := &model.ApiCallLog{Capability: "text", Path: "/v1/responses"}
	stream := []byte("event: response.output_text.delta\n" +
		"data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n" +
		"event: response.completed\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp-test\",\"status\":\"completed\",\"usage\":{\"input_tokens\":31,\"output_tokens\":11,\"input_tokens_details\":{\"cached_tokens\":9}}}}\n\n")
	(&Service{}).EnrichAPICallLog(log, stream)
	if !log.UsageAvailable || log.InputTokens != 31 || log.OutputTokens != 11 || log.CachedTokens != 9 || log.ProviderRequestID != "resp-test" {
		t.Fatalf("EnrichAPICallLog() = %#v", log)
	}
}

func TestEnrichAPICallLogNormalizesCacheWriteUsage(t *testing.T) {
	// 归一口径：InputTokens 含缓存命中与缓存写入。
	for _, test := range []struct {
		name                              string
		body                              string
		input, output, cached, cacheWrite int64
	}{
		{
			// Anthropic 原生 input_tokens 不含缓存命中和缓存写入。
			name:  "anthropic message",
			body:  `{"id":"msg-1","type":"message","usage":{"input_tokens":20,"cache_creation_input_tokens":1000,"cache_read_input_tokens":300,"output_tokens":40}}`,
			input: 1320, output: 40, cached: 300, cacheWrite: 1000,
		},
		{
			name: "anthropic stream",
			body: "event: message_start\n" +
				"data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg-2\",\"usage\":{\"input_tokens\":12,\"cache_creation_input_tokens\":500,\"cache_read_input_tokens\":0,\"output_tokens\":1}}}\n\n" +
				"event: message_delta\n" +
				"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":30}}\n\n",
			input: 512, output: 30, cached: 0, cacheWrite: 500,
		},
		{
			// 百炼显式缓存：prompt_tokens 已含创建和命中的缓存。
			name:  "dashscope explicit cache",
			body:  `{"usage":{"prompt_tokens":2174,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":0,"cache_creation_input_tokens":2156,"cache_type":"ephemeral"}}}`,
			input: 2174, output: 20, cached: 0, cacheWrite: 2156,
		},
		{
			name:  "openrouter cache write",
			body:  `{"usage":{"prompt_tokens":900,"completion_tokens":10,"prompt_tokens_details":{"cached_tokens":100,"cache_write_tokens":700}}}`,
			input: 900, output: 10, cached: 100, cacheWrite: 700,
		},
		{
			name:  "openai cached only",
			body:  `{"usage":{"prompt_tokens":64,"completion_tokens":8,"prompt_tokens_details":{"cached_tokens":32}}}`,
			input: 64, output: 8, cached: 32,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			log := &model.ApiCallLog{Capability: "text"}
			(&Service{}).EnrichAPICallLog(log, []byte(test.body))
			if !log.UsageAvailable || log.InputTokens != test.input || log.OutputTokens != test.output || log.CachedTokens != test.cached || log.CacheWriteTokens != test.cacheWrite {
				t.Fatalf("usage = input %d output %d cached %d write %d, want %d %d %d %d", log.InputTokens, log.OutputTokens, log.CachedTokens, log.CacheWriteTokens, test.input, test.output, test.cached, test.cacheWrite)
			}
		})
	}
}

func TestEnrichAPICallLogRejectsEmptyTextUsage(t *testing.T) {
	log := &model.ApiCallLog{Capability: "text", Path: "/v1/chat/completions"}
	(&Service{}).EnrichAPICallLog(log, []byte(`{"usage":{}}`))
	if log.UsageAvailable {
		t.Fatalf("EnrichAPICallLog() accepted empty text usage: %#v", log)
	}
}

func TestEnsureChatCompletionStreamUsageRequest(t *testing.T) {
	data, err := EnsureChatCompletionStreamUsageRequest([]byte(`{"model":"gpt-test","stream":true,"stream_options":{"custom":true}}`))
	if err != nil {
		t.Fatalf("EnsureChatCompletionStreamUsageRequest() error = %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	options, _ := payload["stream_options"].(map[string]any)
	if options["include_usage"] != true || options["custom"] != true {
		t.Fatalf("stream_options = %#v", options)
	}

	nullData, err := EnsureChatCompletionStreamUsageRequest([]byte(`{"model":"gpt-test","stream":true,"stream_options":null}`))
	if err != nil {
		t.Fatalf("EnsureChatCompletionStreamUsageRequest(stream_options:null) error = %v", err)
	}
	var nullPayload map[string]any
	if err := json.Unmarshal(nullData, &nullPayload); err != nil {
		t.Fatalf("json.Unmarshal(nullData) error = %v", err)
	}
	nullOptions, _ := nullPayload["stream_options"].(map[string]any)
	if nullOptions["include_usage"] != true {
		t.Fatalf("null stream_options = %#v", nullOptions)
	}
}

func TestSSEAuditCollectorRetainsUsageBeyondFourMiB(t *testing.T) {
	fillerText := strings.Repeat("token ", 64)
	chunkFrame := `data: {"id":"chatcmpl-big","choices":[{"delta":{"content":"` + fillerText + ` usage mention"}}]}` + "\n\n"
	repeatCount := (5 << 20) / len(chunkFrame)

	t.Run("openai chat stream over 5MB", func(t *testing.T) {
		collector := NewSSEAuditCollector()
		for range repeatCount {
			collector.Feed([]byte(chunkFrame))
		}
		collector.Feed([]byte(`data: {"id":"chatcmpl-big","choices":[],"usage":{"prompt_tokens":123,"completion_tokens":456}}` + "\n\ndata: [DONE]\n\n"))

		audit := collector.AuditBody()
		if len(audit) >= maxProviderPayloadDecodeBytes {
			t.Fatalf("audit body len = %d, want compact < %d", len(audit), maxProviderPayloadDecodeBytes)
		}
		log := &model.ApiCallLog{Capability: "text", Path: "/v1/chat/completions"}
		(&Service{}).EnrichAPICallLog(log, audit)
		if !log.UsageAvailable || log.InputTokens != 123 || log.OutputTokens != 456 || log.ProviderRequestID != "chatcmpl-big" {
			t.Fatalf("EnrichAPICallLog() = %#v", log)
		}
	})

	t.Run("anthropic stream over 5MB", func(t *testing.T) {
		collector := NewSSEAuditCollector()
		collector.Feed([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg-big\",\"usage\":{\"input_tokens\":100,\"cache_creation_input_tokens\":200,\"cache_read_input_tokens\":50,\"output_tokens\":1}}}\n\n"))
		anthropicDelta := `event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"` + fillerText + `"}}` + "\n\n"
		for range (5 << 20) / len(anthropicDelta) {
			collector.Feed([]byte(anthropicDelta))
		}
		collector.Feed([]byte("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":77}}\n\n"))

		log := &model.ApiCallLog{Capability: "text", Path: "/v1/messages"}
		(&Service{}).EnrichAPICallLog(log, collector.AuditBody())
		if !log.UsageAvailable || log.InputTokens != 350 || log.OutputTokens != 77 || log.CachedTokens != 50 || log.CacheWriteTokens != 200 {
			t.Fatalf("EnrichAPICallLog() = %#v", log)
		}
	})

	t.Run("oversized responses.completed frame over 256KiB retains usage", func(t *testing.T) {
		collector := NewSSEAuditCollector()
		hugeOutput := strings.Repeat("a", 320<<10)
		collector.Feed([]byte(`event: response.created` + "\n" + `data: {"type":"response.created","response":{"id":"resp-big","status":"in_progress"}}` + "\n\n"))
		collector.Feed([]byte(`event: response.completed` + "\n" + `data: {"type":"response.completed","response":{"id":"resp-big","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"` + hugeOutput + `"}]}],"usage":{"input_tokens":512,"output_tokens":1024,"input_tokens_details":{"cached_tokens":128}}}}` + "\n\n"))

		audit := collector.AuditBody()
		if len(audit) >= maxProviderPayloadDecodeBytes {
			t.Fatalf("audit body len = %d, want compact < %d", len(audit), maxProviderPayloadDecodeBytes)
		}
		log := &model.ApiCallLog{Capability: "text", Path: "/v1/responses"}
		(&Service{}).EnrichAPICallLog(log, audit)
		if !log.UsageAvailable || log.InputTokens != 512 || log.OutputTokens != 1024 || log.CachedTokens != 128 || log.ProviderRequestID != "resp-big" {
			t.Fatalf("EnrichAPICallLog() = %#v", log)
		}
	})

	t.Run("multiline SSE data frame re-encodes cleanly", func(t *testing.T) {
		collector := NewSSEAuditCollector()
		collector.Feed([]byte("data: {\ndata: \"id\":\"chatcmpl-multi\",\ndata: \"choices\":[],\ndata: \"usage\":{\"prompt_tokens\":21,\"completion_tokens\":34}\ndata: }\n\ndata: [DONE]\n\n"))

		log := &model.ApiCallLog{Capability: "text", Path: "/v1/chat/completions"}
		(&Service{}).EnrichAPICallLog(log, collector.AuditBody())
		if !log.UsageAvailable || log.InputTokens != 21 || log.OutputTokens != 34 || log.ProviderRequestID != "chatcmpl-multi" {
			t.Fatalf("EnrichAPICallLog() = %#v", log)
		}
	})
}
