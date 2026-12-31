package handler

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestUserAppearanceAcrossAuthenticatedSessions(t *testing.T) {
	router, _, cookie := profileHandlerFixture(t)
	RegisterUserDataRoutes(router.Group("/api"), runtimeService)
	const endpoint = "/api/user-data/appearance"
	const patch = `{"assistantAvatar":{"choice":"preset:robot"}}`
	if rec := profileRequest(router, http.MethodPatch, endpoint, patch, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous patch: %d", rec.Code)
	}
	for _, invalid := range []string{`{}`, `{"backgroundPresetId":"2"}`, `{"assistantAvatar":{"choice":"preset:unregistered"}}`, `{"assistantAvatar":{"choice":"custom"}}`, patch + "{}"} {
		if rec := profileRequest(router, http.MethodPatch, endpoint, invalid, cookie); rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid patch %s: %d", invalid, rec.Code)
		}
	}
	if rec := profileRequest(router, http.MethodPatch, endpoint, patch+strings.Repeat(" ", 8<<10), cookie); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized patch: %d", rec.Code)
	}
	if rec := profileRequest(router, http.MethodPatch, endpoint, patch, cookie); rec.Code != http.StatusOK {
		t.Fatalf("patch: %d %s", rec.Code, rec.Body.String())
	}
	rec := profileRequest(router, http.MethodGet, endpoint, "", "profile-other-session.other-token")
	var body struct {
		Code int
		Data struct {
			AssistantAvatar struct{ Choice string }
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || body.Code != 0 || body.Data.AssistantAvatar.Choice != "preset:robot" {
		t.Fatalf("fresh session: %d %+v", rec.Code, body)
	}
}
