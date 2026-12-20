package app

import (
	"testing"

	"yingce/backend/internal/model"
)

func TestClaudeAgentBodyCoalescesToolsAndKeepsAssistantText(t *testing.T) {
	req := map[string]interface{}{
		"parallel_tool_calls": false,
		"tool_choice":         "auto",
		"messages": []interface{}{
			map[string]interface{}{"role": "user", "content": "check both"},
			map[string]interface{}{
				"role":    "assistant",
				"content": "Let me inspect both resources.",
				"tool_calls": []interface{}{
					map[string]interface{}{"id": "call_1", "function": map[string]interface{}{"name": "read_a", "arguments": `{"id":"1"}`}},
					map[string]interface{}{"id": "call_2", "function": map[string]interface{}{"name": "read_b", "arguments": `{"id":"2"}`}},
				},
			},
			map[string]interface{}{"role": "tool", "tool_call_id": "call_1", "content": "ok-a"},
			map[string]interface{}{"role": "tool", "tool_call_id": "call_2", "content": "ok-b"},
		},
	}
	body := claudeAgentBody(req)
	msgs, ok := body["messages"].([]interface{})
	if !ok || len(msgs) != 3 {
		t.Fatalf("expected 3 coalesced messages (user, assistant, user), got %#v", body["messages"])
	}
	assistant := msgs[1].(map[string]interface{})
	blocks, ok := assistant["content"].([]interface{})
	if !ok || len(blocks) != 3 {
		t.Fatalf("expected assistant text + 2 tool_use blocks, got %#v", assistant["content"])
	}
	if blocks[0].(map[string]interface{})["type"] != "text" {
		t.Fatalf("expected assistant text block first, got %#v", blocks[0])
	}
	toolTurn := msgs[2].(map[string]interface{})
	toolBlocks, ok := toolTurn["content"].([]interface{})
	if !ok || len(toolBlocks) != 2 {
		t.Fatalf("expected 2 tool_result blocks merged into one user turn, got %#v", toolTurn["content"])
	}
	tc := body["tool_choice"].(map[string]interface{})
	if tc["disable_parallel_tool_use"] != true {
		t.Fatalf("expected disable_parallel_tool_use=true, got %#v", tc)
	}
}

func TestLookupAnalyticsFinanceLogMatchesTeamWorkspaceOrders(t *testing.T) {
	teamID := "team-123"
	actorID := "user-456"
	billable := map[analyticsFinanceLogKey]string{
		{orderID: "ord-1", userID: model.TeamContentKey(teamID), channelID: "ch-1"}: "log-1",
	}
	order := model.BillingOrder{ID: "ord-1", UserID: actorID, TeamID: teamID, ChannelID: "ch-1"}
	got, ok := lookupAnalyticsFinanceLog(billable, order)
	if !ok || got != "log-1" {
		t.Fatalf("expected team workspace order lookup to match log-1, got (%q, %v)", got, ok)
	}
}
