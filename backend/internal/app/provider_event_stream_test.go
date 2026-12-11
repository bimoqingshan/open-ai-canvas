package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/platform"
	"yingce/backend/internal/protocol"
)

func TestProviderSSEFraming(t *testing.T) {
	for _, end := range []string{"\n", "\r\n", "\r"} {
		parser := newStreamingAgentParser("chat-completion", nil)
		input := strings.Join([]string{"\uFEFF: heartbeat", "data: {", `data: "choices":[{"delta":{"content":"分镜"}}]}`, "", "data: [DONE]", "", ""}, end)
		for _, b := range []byte(input) {
			parser.consume("text/event-stream", []byte{b})
		}
		result, err := parser.result()
		if err != nil || result["text"] != "分镜" {
			t.Errorf("%q complete stream: %v, %v", end, result, err)
		}
		parser = newStreamingAgentParser("chat-completion", nil)
		parser.consume("text/event-stream", []byte(`data: {"choices":[{"delta":{"content":"ok"}}]}`+end+end+"data: [DONE]"+end))
		parser.flush()
		if _, err := parser.result(); err == nil {
			t.Errorf("%q incomplete terminal accepted", end)
		}
		payloads := providerResponsePayloads([]byte("data: {" + end + `data: "usage":{"input_tokens":7}}` + end + end + `data: {"id":"partial"}`))
		if len(payloads) != 1 || payloads[0]["usage"] == nil {
			t.Errorf("%q logged frames = %+v", end, payloads)
		}
	}
}

func TestProviderChatGateway502FailsTaskAndReleasesReservation(t *testing.T) {
	allowLoopbackProviderTest(t)
	const frames = `data: {"object":"chat.completion.chunk","model":"deepseek-v4.1-flash-1017","choices":[{"index":0,"delta":{"role":"assistant","content":"AI provider temporarily unavailable\n----\nRequest ID: req_fixture\nRef: 7.1796805375652\nUpstreamResponseCode: 502\nModel: deepseek-v4.1-flash-1017\n----\n- This was retried automatically."},"finish_reason":null}]}

data: {"object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":99319,"completion_tokens":1000}}

data: [DONE]

`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, frames)
	}))
	defer upstream.Close()
	svc, db := newMediaRecoveryTestService(t)
	svc.coordinator = platform.NewCoordinatorWithRedis(nil, "wrapped-gateway-error")
	svc.platform = platform.New(svc.repo, svc.coordinator, platformHost{svc: svc})
	expires := time.Now().Add(time.Hour)
	task := model.Task{ID: newID(), UserID: "billing-user", Type: "canvas_text", Operation: cloudAgentStepOperation, Status: model.TaskStatusRunning, LeaseOwner: "worker-a", LeaseExpiresAt: &expires}
	order := model.BillingOrder{ID: newID(), UserID: task.UserID, TaskID: task.ID, IdempotencyKey: newID(), Status: model.BillingStatusRunning, AmountMicrocredits: 100, ReservedAmountMicrocredits: 100}
	task.BillingOrderID = order.ID
	for _, row := range []any{&task, &order, &model.CreditAccount{UserID: task.UserID, AvailableMicrocredits: 900, ReservedMicrocredits: 100}} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	adapter := loadOfficialProtocolAdapterForTest(t, "newapi-chat.yingce-plugin")
	registry, err := protocol.NewRegistry(adapter)
	if err != nil {
		t.Fatal(err)
	}
	ctx := withProtocolRegistry(withProviderAnalytics(t.Context(), svc, task), registry)
	var emitted strings.Builder
	_, runErr := runAgentToolTask(ctx, canvasGenerationInput{
		Config:     providerConfig{BaseURL: upstream.URL, InterfaceType: "newapi-chat", Model: "deepseek-v4.1-flash-1017"},
		StreamText: true,
		OnTextDelta: func(delta string) {
			emitted.WriteString(delta)
		},
		AgentRequests: &agentToolRequests{ChatCompletion: map[string]any{
			"messages": []any{map[string]any{"role": "user", "content": "test"}},
		}},
	})
	if runErr == nil {
		t.Fatalf("HTTP 200 stream delivered gateway failure as assistant text: %q", emitted.String())
	}
	if emitted.Len() != 0 {
		t.Fatal("gateway failure leaked into assistant output")
	}
	if err := svc.terminalCoordinator().handleExecutionFailure(&task, runErr, false, false); err == nil {
		t.Fatal("worker did not receive model failure")
	}
	var call model.ApiCallLog
	if err := db.First(&call, "task_id = ? AND method = ?", task.ID, http.MethodPost).Error; err != nil {
		t.Fatal(err)
	}
	if call.Status != model.ApiCallStatusFailed || call.StatusCode != http.StatusOK || !call.UsageAvailable {
		t.Fatalf("call status=%s, HTTP=%d, usage available=%t", call.Status, call.StatusCode, call.UsageAvailable)
	}
	if svc.cloudAgentModelTaskRetryable(task.ID) {
		t.Fatal("upstream already retried the billable request")
	}
	stored, err := svc.repo.Task(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	settlement, err := svc.repo.BillingOrder(order.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != model.TaskStatusFailed || settlement.Status != model.BillingStatusRefunded {
		t.Fatalf("task=%s, order=%s, want failed and refunded", stored.Status, settlement.Status)
	}
}
