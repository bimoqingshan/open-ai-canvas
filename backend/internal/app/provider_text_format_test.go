package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"yingce/backend/internal/model"
	"yingce/backend/internal/protocol"
)

func TestDramaTextOutputFormatByProtocol(t *testing.T) {
	allowLoopbackProviderTest(t)
	ctx := withProtocolRegistry(t.Context(), loadOfficialFallbackRegistry())
	run := dramaRun{project: &model.Project{ID: "project"}}
	for _, tc := range []struct {
		name, id, step, want string
		send                 func(context.Context, canvasGenerationInput) (map[string]any, error)
	}{
		{"builtin-chat", "chat-completion", DramaStepBible, "chat", runChatCompletionsTextTask},
		{"builtin-responses", "openai-response", DramaStepPlan, "responses", runResponsesTextTask},
		{"legacy-responses", "", DramaStepScript, "responses", runLegacyTextTask},
		{"plugin-chat", "kimi-chat", DramaStepBible, "chat", runTextTask},
		{"plugin-responses", "openai-response", DramaStepScript, "responses", runTextTask},
		{"plugin-claude", "claude-api", DramaStepPlan, "", runTextTask},
		{"plugin-custom", "cohere-chat-v2", DramaStepScript, "", runTextTask},
		{"free-text", "chat-completion", DramaStepPrompt, "", runTextTask},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				calls.Add(1)
				var body map[string]any
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				chat, _ := body["response_format"].(map[string]any)
				text, _ := body["text"].(map[string]any)
				responses, _ := text["format"].(map[string]any)
				if (chat["type"] == "json_object") != (tc.want == "chat") || (responses["type"] == "json_object") != (tc.want == "responses") {
					t.Errorf("unexpected response format: %#v", body)
				}
				http.Error(w, "unsupported response_format: json_object", http.StatusBadRequest)
			}))
			defer server.Close()

			raw, err := json.Marshal(run.textInput(&model.DramaJob{ID: "job"}, "写作要求", tc.step))
			if err != nil {
				t.Fatal(err)
			}
			var input canvasGenerationInput
			if err := json.Unmarshal(raw, &input); err != nil {
				t.Fatal(err)
			}
			input.Mode, input.Prompt, input.StreamText = "text", "分镜 JSON", true
			input.Config = providerConfig{BaseURL: server.URL, APIKey: "test-key", Model: "test-model", InterfaceType: tc.id}
			if _, err := tc.send(ctx, input); err == nil || calls.Load() != 1 {
				t.Fatalf("format rejection must not resend: %v, requests=%d", err, calls.Load())
			}
		})
	}
}

func TestDramaTextOutputFormatPreservesPluginOptions(t *testing.T) {
	input := canvasGenerationInput{TextOptions: canvasTextOptions{ResponseFormat: "json_object"}}
	chat := map[string]any{"response_format": map[string]any{"type": "json_schema"}}
	applyTextResponseFormat(chat, input, protocol.TextWireChatCompletion)
	if chat["response_format"].(map[string]any)["type"] != "json_schema" {
		t.Fatalf("plugin chat schema replaced: %#v", chat)
	}
	text := map[string]any{"verbosity": "low", "format": map[string]any{"type": "json_schema"}}
	body := map[string]any{"text": text}
	applyTextResponseFormat(body, input, protocol.TextWireResponses)
	if text["format"].(map[string]any)["type"] != "json_schema" {
		t.Fatalf("plugin responses schema replaced: %#v", body)
	}
	delete(text, "format")
	applyTextResponseFormat(body, input, protocol.TextWireResponses)
	if text["verbosity"] != "low" || text["format"].(map[string]any)["type"] != "json_object" {
		t.Fatalf("plugin text options lost: %#v", body)
	}
}
