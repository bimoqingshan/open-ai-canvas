package handler

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yingce/backend/internal/auth"
	"yingce/backend/internal/database"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
)

func externalCLICommand(t *testing.T, home, token string, args ...string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, "node", append([]string{filepath.Join(home, "linghua.mjs")}, args...)...)
	cmd.Env = append(os.Environ(), "HOME="+home, "USERPROFILE="+home, "LINGHUA_URL=", "LINGHUA_TOKEN="+token)
	return cmd
}

func externalCLIProcess(t *testing.T, origin, token string) (string, func(...string) string) {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed; skipping live CLI execution check")
	}
	home := t.TempDir()
	script := filepath.Join(home, "linghua.mjs")
	if err := os.WriteFile(script, renderExternalCLIScript(origin), 0o600); err != nil {
		t.Fatal(err)
	}
	return home, func(args ...string) string {
		t.Helper()
		out, err := externalCLICommand(t, home, token, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("cli %s failed: %v\noutput:\n%s", args[0], err, out)
		}
		return string(out)
	}
}

func TestExternalCLITokensAuthScopesAndDownloads(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	db, err := database.Open(database.Config{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := database.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}

	const owner, other = "cli-owner", "cli-other"
	for _, value := range []any{
		&model.User{ID: owner, Username: owner, DisplayName: "灵画创作者", Role: model.UserRoleUser, Status: model.UserStatusActive},
		&model.User{ID: other, Username: other, DisplayName: "其他用户", Role: model.UserRoleUser, Status: model.UserStatusActive},
		&model.AuthSession{ID: owner, UserID: owner, TokenHash: auth.HashToken(owner), ExpiresAt: time.Now().Add(time.Hour)},
		&model.AuthSession{ID: other, UserID: other, TokenHash: auth.HashToken(other), ExpiresAt: time.Now().Add(time.Hour)},
		&model.CreditAccount{ID: "credit-" + owner, Kind: "personal", UserID: owner, AvailableMicrocredits: 12_500_000},
		&model.CanvasProject{ID: "canvas-1", UserID: owner, Title: "短剧分镜板", PayloadJSON: `{"id":"canvas-1","name":"短剧分镜板","nodes":[{"id":"n1"}],"edges":[]}`},
	} {
		if err := db.Create(value).Error; err != nil {
			t.Fatal(err)
		}
	}

	svc := service.New(repository.New(db), dir)
	t.Cleanup(func() { _ = svc.Close() })
	previousRuntime := runtimeService
	ConfigureRuntime(svc)
	t.Cleanup(func() { ConfigureRuntime(previousRuntime) })

	router := gin.New()
	RegisterExternalCLIRoutes(router.Group("/api"), svc)
	RegisterExternalMCPRoutes(router.Group("/api"), svc)

	doJSON := func(method, path, sessionActor, bearerToken, body string) (*httptest.ResponseRecorder, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:1234"
		req.Host = "linghua.example.com"
		req.Header.Set("X-Forwarded-Proto", "https")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if sessionActor != "" {
			req.AddCookie(&http.Cookie{Name: service.SessionCookieName, Value: sessionActor + "." + sessionActor})
		}
		if bearerToken != "" {
			req.Header.Set("Authorization", "Bearer "+bearerToken)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		var envelope map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &envelope)
		return rec, envelope
	}

	// 1. Create a read-only token via session cookie.
	rec, env := doJSON(http.MethodPost, "/api/linghua/cli/tokens", owner, "", `{"name":"ReadOnly Agent","scopes":["read"],"expiresInDays":30}`)
	if rec.Code != http.StatusOK || env["code"] != float64(0) {
		t.Fatalf("create token failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	data := env["data"].(map[string]any)
	readToken := data["plainToken"].(string)
	tokenObj := data["token"].(map[string]any)
	readTokenID := tokenObj["id"].(string)
	if !strings.HasPrefix(readToken, "lhtv_") {
		t.Fatalf("expected lhtv_ prefix, got %q", readToken)
	}

	// 2. PAT cannot manage tokens (session-only security boundary).
	rec, _ = doJSON(http.MethodGet, "/api/linghua/cli/tokens", "", readToken, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when listing tokens with PAT only, got %d", rec.Code)
	}

	// 3. PAT works on /whoami and returns user + credits + token info.
	rec, env = doJSON(http.MethodGet, "/api/linghua/cli/whoami", "", readToken, "")
	if rec.Code != http.StatusOK || env["code"] != float64(0) {
		t.Fatalf("whoami failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	whoamiData := env["data"].(map[string]any)
	if whoamiData["authMode"] != "token" {
		t.Fatalf("expected authMode=token, got %v", whoamiData["authMode"])
	}
	userSummary := whoamiData["user"].(map[string]any)
	if userSummary["username"] != owner {
		t.Fatalf("expected username=%s, got %v", owner, userSummary["username"])
	}

	// 4. Scope enforcement: read-only token cannot access canvas or generate.
	rec, _ = doJSON(http.MethodGet, "/api/linghua/cli/canvases", "", readToken, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for missing canvas scope, got %d body=%s", rec.Code, rec.Body.String())
	}
	rec, _ = doJSON(http.MethodPost, "/api/linghua/cli/canvases/canvas-1/batch", "", readToken, `{}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("batch must require canvas scope, got %d", rec.Code)
	}
	rec, _ = doJSON(http.MethodPost, "/api/linghua/cli/generate", "", readToken, `{"type":"image","prompt":"hello"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for missing generate scope, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 5. Full-scope token can read canvases.
	rec, env = doJSON(http.MethodPost, "/api/linghua/cli/tokens", owner, "", `{"name":"Full Agent","scopes":["read","generate","assets","canvas","skills"],"expiresInDays":0}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("create full token failed: %d %s", rec.Code, rec.Body.String())
	}
	fullToken := env["data"].(map[string]any)["plainToken"].(string)
	rec, env = doJSON(http.MethodGet, "/api/linghua/cli/canvases", "", fullToken, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list canvases with full token failed: %d %s", rec.Code, rec.Body.String())
	}
	items := env["data"].(map[string]any)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("expected 1 canvas, got %d", len(items))
	}

	t.Run("resource discovery", func(t *testing.T) {
		srv := httptest.NewServer(router)
		defer srv.Close()
		home, run := externalCLIProcess(t, srv.URL, readToken)
		var pngData bytes.Buffer
		if err := png.Encode(&pngData, image.NewRGBA(image.Rect(0, 0, 16, 9))); err != nil {
			t.Fatal(err)
		}
		filename := filepath.Join(home, "reference.png")
		if err := os.WriteFile(filename, pngData.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		upload, err := externalCLICommand(t, home, fullToken, "asset", "upload", filename, "--json").Output()
		if err != nil {
			t.Fatalf("CLI upload failed: %v", err)
		}
		var uploaded struct{ Resource model.Resource }
		if err := json.Unmarshal(upload, &uploaded); err != nil || uploaded.Resource.ID == "" {
			t.Fatalf("missing uploaded resource: %v", err)
		}
		id := uploaded.Resource.ID
		if err := db.Create(&[]model.Resource{
			{ID: "older", UserID: owner, Kind: "image", Status: model.ResourceStatusReady, CreatedAt: time.Now().Add(-time.Hour)},
			{ID: "newer", UserID: owner, Kind: "video", MimeType: "video/mp4", DurationMs: 1200, Status: model.ResourceStatusReady},
			{ID: "private", UserID: other, Kind: "image", Status: model.ResourceStatusReady},
			{ID: "deleted", UserID: owner, Kind: "image", Status: model.ResourceStatusDeleted},
		}).Error; err != nil {
			t.Fatal(err)
		}
		var page struct {
			Items   []model.Resource
			Total   int
			HasMore bool
		}
		out := run("resource", "list", "--kind", "image", "--limit", "1", "--json")
		if err := json.Unmarshal([]byte(out), &page); err != nil || len(page.Items) != 1 || page.Items[0].ID != id || page.Total != 2 || !page.HasMore || strings.Contains(out, "objectKey") {
			t.Fatalf("unexpected filtered resource page: %v %s", err, out)
		}
		if detail := run("resource", "get", id); !strings.Contains(detail, "16×9") || !strings.Contains(detail, "image/png") {
			t.Fatalf("missing uploaded image metadata: %s", detail)
		}
		download := filepath.Join(home, "download.png")
		run("asset", "download", page.Items[0].ID, "--out", download, "--json")
		if got, err := os.ReadFile(download); err != nil || !bytes.Equal(got, pngData.Bytes()) {
			t.Fatalf("download by discovered resource ID differs from upload: %v", err)
		}
		node, err := externalCLICommand(t, home, fullToken, "canvas", "add-node", "canvas-1", "--type", "image", "--ref", page.Items[0].ID, "--json").Output()
		var added struct {
			Node struct{ Metadata struct{ AssetID string } }
		}
		if err != nil || json.Unmarshal(node, &added) != nil || added.Node.Metadata.AssetID == "" {
			t.Fatalf("canvas could not use discovered image: %v %s", err, node)
		}
		const base = "/api/linghua/cli/resources"
		for path, want := range map[string]int{
			"/private": 404, "/deleted": 404, "?kind=other": 400, "?pageSize=51": 400, "?page=0": 400,
		} {
			rec, _ := doJSON(http.MethodGet, base+path, "", readToken, "")
			if rec.Code != want {
				t.Errorf("%s: got %d, want %d", path, rec.Code, want)
			}
		}
		call := func(tool, args string) map[string]any {
			t.Helper()
			body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, tool, args)
			rec, rpc := doJSON(http.MethodPost, "/api/linghua/mcp", "", readToken, body)
			result, ok := rpc["result"].(map[string]any)
			if rec.Code != http.StatusOK || !ok || result["isError"] != false {
				t.Fatalf("%s failed: %s", tool, rec.Body.String())
			}
			return result["structuredContent"].(map[string]any)
		}
		second := call("linghua_list_resources", `{"kind":"image","page":2,"pageSize":1}`)
		rows := second["items"].([]any)
		if len(rows) != 1 || rows[0].(map[string]any)["id"] != "older" || second["hasMore"] != false {
			t.Fatalf("unexpected MCP resource page: %+v", second)
		}
		resource := call("linghua_get_resource", `{"resourceId":"newer"}`)["resource"].(map[string]any)
		if resource["durationMs"] != float64(1200) || resource["status"] != "ready" || resource["userId"] != nil || resource["endpoint"] != nil {
			t.Fatalf("unexpected MCP resource metadata: %+v", resource)
		}
	})

	// 6. Another user cannot revoke or delete owner's token.
	rec, _ = doJSON(http.MethodPost, "/api/linghua/cli/tokens/"+readTokenID+"/revoke", other, "", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when other user revokes owner's token, got %d", rec.Code)
	}
	rec, _ = doJSON(http.MethodDelete, "/api/linghua/cli/tokens/"+readTokenID, other, "", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when other user deletes owner's token, got %d", rec.Code)
	}

	// 7. Revoking a token immediately invalidates Bearer auth.
	rec, _ = doJSON(http.MethodPost, "/api/linghua/cli/tokens/"+readTokenID+"/revoke", owner, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke failed: %d %s", rec.Code, rec.Body.String())
	}
	rec, _ = doJSON(http.MethodGet, "/api/linghua/cli/whoami", "", readToken, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for revoked token, got %d", rec.Code)
	}

	// 8. Delete token succeeds.
	rec, _ = doJSON(http.MethodDelete, "/api/linghua/cli/tokens/"+readTokenID, owner, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("delete token failed: %d %s", rec.Code, rec.Body.String())
	}

	// 9. Public downloads inject origin and return valid assets / zip archive.
	for _, tc := range []struct {
		path     string
		contains string
	}{
		{"/api/linghua/cli/download/cli.mjs", "https://linghua.example.com"},
		{"/api/linghua/cli/download/install.sh", "https://linghua.example.com"},
		{"/api/linghua/cli/download/install.ps1", "https://linghua.example.com"},
		{"/api/linghua/cli/download/skill.md", "name: linghua-tv"},
		{"/api/linghua/cli/download/api.md", "/api/linghua/cli/whoami"},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.RemoteAddr = "127.0.0.1:1234"
		req.Host = "linghua.example.com"
		req.Header.Set("X-Forwarded-Proto", "https")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("download %s failed: status=%d", tc.path, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), tc.contains) {
			t.Fatalf("download %s missing expected %q", tc.path, tc.contains)
		}
	}

	zipReq := httptest.NewRequest(http.MethodGet, "/api/linghua/cli/download/skill-bundle.zip", nil)
	zipReq.RemoteAddr = "127.0.0.1:1234"
	zipReq.Host = "linghua.example.com"
	zipReq.Header.Set("X-Forwarded-Proto", "https")
	zipRec := httptest.NewRecorder()
	router.ServeHTTP(zipRec, zipReq)
	if zipRec.Code != http.StatusOK {
		t.Fatalf("zip download failed: %d", zipRec.Code)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipRec.Body.Bytes()), int64(zipRec.Body.Len()))
	if err != nil {
		t.Fatalf("invalid skill zip archive: %v", err)
	}
	seen := map[string]bool{}
	for _, f := range zr.File {
		seen[f.Name] = true
	}
	for _, expected := range []string{"linghua-tv/SKILL.md", "linghua-tv/scripts/linghua.mjs", "linghua-tv/references/api.md"} {
		if !seen[expected] {
			t.Fatalf("zip missing %s (got %#v)", expected, seen)
		}
	}

	// 10. End-to-end Node.js CLI execution against a live HTTP test server.
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)
	t.Run("builtin skill package", func(t *testing.T) { checkExternalBuiltinSkill(t, srv.URL) })
	t.Run("install scripts", func(t *testing.T) { checkExternalInstallScripts(t, srv.URL) })
	fakeHome, runCLI := externalCLIProcess(t, srv.URL, "")

	loginOut := runCLI("auth", "login", "--url", srv.URL, "--token", fullToken, "--json")
	var loginJSON map[string]any
	if err := json.Unmarshal([]byte(loginOut), &loginJSON); err != nil {
		t.Fatalf("invalid login json: %v\n%s", err, loginOut)
	}
	if loginJSON["saved"] != true {
		t.Fatalf("expected saved=true, got %#v", loginJSON)
	}

	whoamiOut := runCLI("whoami", "--json")
	var whoamiJSON map[string]any
	if err := json.Unmarshal([]byte(whoamiOut), &whoamiJSON); err != nil {
		t.Fatalf("invalid whoami json: %v\n%s", err, whoamiOut)
	}
	if whoamiJSON["authMode"] != "token" {
		t.Fatalf("expected authMode=token, got %#v", whoamiJSON)
	}

	canvasOut := runCLI("canvas", "list", "--json")
	var canvasJSON map[string]any
	if err := json.Unmarshal([]byte(canvasOut), &canvasJSON); err != nil {
		t.Fatalf("invalid canvas list json: %v\n%s", err, canvasOut)
	}
	if list, ok := canvasJSON["items"].([]any); !ok || len(list) != 1 || len(canvasJSON) != 1 {
		t.Fatalf("expected 1 canvas from CLI, got %#v", canvasJSON)
	}

	installSkillOut := runCLI("skill", "install-self", "--target", "agents", "--json")
	if !strings.Contains(installSkillOut, "linghua-tv") {
		t.Fatalf("unexpected skill install-self output: %s", installSkillOut)
	}
	installedSkillPath := filepath.Join(fakeHome, ".agents", "skills", "linghua-tv", "SKILL.md")
	skillBytes, err := os.ReadFile(installedSkillPath)
	if err != nil || !strings.Contains(string(skillBytes), "name: linghua-tv") {
		t.Fatalf("installed SKILL.md invalid: err=%v content=%q", err, string(skillBytes))
	}
	checkSkill := func(want string, flags ...string) {
		t.Helper()
		out := runCLI(append([]string{"skill", "status", "--target", "agents", "--json"}, flags...)...)
		var report struct {
			SiteVersion string `json:"siteVersion"`
			Targets     []struct {
				Target string `json:"target"`
				Status string `json:"status"`
			} `json:"targets"`
		}
		if err := json.Unmarshal([]byte(out), &report); err != nil || len(report.Targets) != 1 || report.Targets[0].Target != "agents" || report.Targets[0].Status != want {
			t.Fatalf("skill status: want %s, got %s (err=%v)", want, out, err)
		}
		if (report.SiteVersion == "") != (want == "unchecked") {
			t.Fatalf("unexpected site version: %s", out)
		}
	}
	checkSkill("current")
	checkSkill("unchecked", "--offline", "--url", "http://127.0.0.1:1")
	for status, content := range map[string]string{
		"unversioned": "---\nname: linghua-tv\n---\n",
		"outdated":    "---\nmetadata:\n  version: \"0.1.0\"\n---\n",
		"newer":       "---\nmetadata:\n  version: \"100.0.0\"\n---\n",
		"modified":    string(skillBytes) + "\nLocal edit\n",
	} {
		if err := os.WriteFile(installedSkillPath, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		checkSkill(status)
		if got, err := os.ReadFile(installedSkillPath); err != nil || string(got) != content {
			t.Fatalf("status modified the local skill: %v", err)
		}
	}
	if err := os.Remove(installedSkillPath); err != nil {
		t.Fatal(err)
	}
	checkSkill("missing")
	runCLI("skill", "install-self", "--target", "all", "--json")
	if out := runCLI("skill", "status", "--json"); strings.Count(out, `"status": "current"`) != 4 {
		t.Fatalf("all should cover four installation targets: %s", out)
	}

	// 11. Canvas create / add-node / edit-node / connect / delete-node via real Node.js CLI.
	createdCanvasOut := runCLI("canvas", "create", "MCP自动化画布", "--json")
	var createdCanvas map[string]any
	if err := json.Unmarshal([]byte(createdCanvasOut), &createdCanvas); err != nil {
		t.Fatalf("canvas create json invalid: %v\n%s", err, createdCanvasOut)
	}
	newCanvasID := createdCanvas["canvasId"].(string)
	if newCanvasID == "" {
		t.Fatalf("missing canvasId: %#v", createdCanvas)
	}

	node1Out := runCLI("canvas", "add-node", newCanvasID, "--type", "text", "--title", "开场分镜", "--content", "赛博雨夜", "--json")
	var node1Resp map[string]any
	if err := json.Unmarshal([]byte(node1Out), &node1Resp); err != nil {
		t.Fatalf("add-node 1 json invalid: %v\n%s", err, node1Out)
	}
	node1ID := node1Resp["node"].(map[string]any)["id"].(string)

	image := model.Resource{ID: "cli-scene", UserID: owner, Status: model.ResourceStatusReady, Kind: "image", MimeType: "image/png", Provider: "local", ObjectKey: "scene.png", Width: 1024, Height: 576}
	if err := db.Create(&image).Error; err != nil {
		t.Fatal(err)
	}
	node2Out := runCLI("canvas", "add-node", newCanvasID, "--type", "image", "--title", "画面01", "--prompt", "霓虹雨夜特写", "--from", node1ID, "--ref", image.ID, "--json")
	var node2Resp map[string]any
	if err := json.Unmarshal([]byte(node2Out), &node2Resp); err != nil {
		t.Fatalf("add-node 2 json invalid: %v\n%s", err, node2Out)
	}
	node2ID := node2Resp["node"].(map[string]any)["id"].(string)
	assetID, _ := node2Resp["node"].(map[string]any)["metadata"].(map[string]any)["assetId"].(string)
	if assetID == "" {
		t.Fatal("CLI image reference was not bound to an asset")
	}
	if node2Resp["connection"] == nil {
		t.Fatalf("expected auto connection from --from flag, got %#v", node2Resp)
	}

	editNodeOut := runCLI("canvas", "edit-node", newCanvasID, node2ID, "--title", "画面01-精修", "--prompt", "霓虹雨夜远景", "--x", "600", "--y", "240", "--json")
	var editNodeResp map[string]any
	if err := json.Unmarshal([]byte(editNodeOut), &editNodeResp); err != nil {
		t.Fatalf("edit-node json invalid: %v\n%s", err, editNodeOut)
	}
	if editNodeResp["node"].(map[string]any)["title"] != "画面01-精修" {
		t.Fatalf("expected updated node title, got %#v", editNodeResp["node"])
	}

	if meta := editNodeResp["node"].(map[string]any)["metadata"].(map[string]any); meta["prompt"] != "霓虹雨夜远景" || meta["composerContent"] != meta["prompt"] {
		t.Fatalf("CLI prompt mismatch: %+v", meta)
	}

	summaryOut := runCLI("canvas", "get", newCanvasID, "--mode", "summary", "--json")
	var overview struct {
		Canvas service.ExternalCLICanvasDetail `json:"canvas"`
	}
	if err := json.Unmarshal([]byte(summaryOut), &overview); err != nil || overview.Canvas.Mode != "summary" || len(overview.Canvas.Payload) != 0 || len(overview.Canvas.Nodes) != 2 {
		t.Fatalf("unexpected CLI summary: %v %s", err, summaryOut)
	}
	revision := overview.Canvas.Revision
	batchJSON := fmt.Sprintf(`{"expectedRevision":%d,"operations":[
		{"type":"create_node","node":{"type":"text","id":"next-shot","title":"下一镜"}},
		{"type":"create_connection","connection":{"fromNodeId":%q,"toNodeId":"next-shot"}}
	]}`, revision, node2ID)
	batchPath := filepath.Join(fakeHome, "batch.json")
	if err := os.WriteFile(batchPath, []byte(batchJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	batchOut := runCLI("canvas", "batch", newCanvasID, "--file", batchPath, "--json")
	var batch struct {
		Revision  int64 `json:"revision"`
		NodeCount int   `json:"nodeCount"`
		EdgeCount int   `json:"edgeCount"`
	}
	if err := json.Unmarshal([]byte(batchOut), &batch); err != nil || batch.Revision != revision+1 || batch.NodeCount != 3 || batch.EdgeCount != 2 {
		t.Fatalf("unexpected CLI batch: %v %s", err, batchOut)
	}
	batchURL := "/api/linghua/cli/canvases/" + newCanvasID + "/batch"
	rec, env = doJSON(http.MethodPost, batchURL, "", fullToken, batchJSON)
	if rec.Code != http.StatusConflict || env["reason"] != "canvas_field_conflict" {
		t.Fatalf("stale batch should conflict: %d %s", rec.Code, rec.Body.String())
	}
	rec, _ = doJSON(http.MethodPost, batchURL, "", fullToken, strings.Replace(batchJSON, "title", "titel", 1))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown nested field should fail at entry: %d", rec.Code)
	}

	// 12. Short drama project creation, listing, and cast operations via real Node.js CLI + full token with drama scope.
	rec, env = doJSON(http.MethodPost, "/api/linghua/cli/tokens", owner, "", `{"name":"All Scopes Agent","scopes":["read","generate","assets","canvas","drama","skills"],"expiresInDays":0}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("create all-scopes token failed: %d %s", rec.Code, rec.Body.String())
	}
	allScopesToken := env["data"].(map[string]any)["plainToken"].(string)
	_ = runCLI("auth", "login", "--url", srv.URL, "--token", allScopesToken, "--json")

	dramaCreateOut := runCLI("drama", "create", "霓虹迷城", "--text", "第1章 雨夜追击。林夜冲进雨幕。", "--format", "novel", "--json")
	var dramaCreateResp map[string]any
	if err := json.Unmarshal([]byte(dramaCreateOut), &dramaCreateResp); err != nil {
		t.Fatalf("drama create json invalid: %v\n%s", err, dramaCreateOut)
	}
	dramaProject := dramaCreateResp["project"].(map[string]any)
	dramaID := dramaProject["id"].(string)
	if dramaID == "" {
		t.Fatalf("expected drama project id, got %#v", dramaCreateResp)
	}

	dramaListOut := runCLI("drama", "list", "--json")
	if !strings.Contains(dramaListOut, dramaID) {
		t.Fatalf("drama list missing created drama %s: %s", dramaID, dramaListOut)
	}

	castAddOut := runCLI("drama", "cast", "add", dramaID, "--kind", "character", "--name", "林夜", "--appearance", "黑衣短发", "--json")
	if !strings.Contains(castAddOut, "林夜") {
		t.Fatalf("drama cast add output unexpected: %s", castAddOut)
	}

	// 13. Streamable HTTP MCP Server (/api/linghua/mcp) end-to-end verification.
	callMCP := func(bearer string, rpcBody string) (*httptest.ResponseRecorder, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/linghua/mcp", strings.NewReader(rpcBody))
		req.RemoteAddr = "127.0.0.1:1234"
		req.Host = "linghua.example.com"
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+bearer)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		var parsed map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &parsed)
		return rec, parsed
	}

	// initialize
	mcpRec, mcpRes := callMCP(allScopesToken, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`)
	if mcpRec.Code != http.StatusOK || mcpRes["error"] != nil {
		t.Fatalf("mcp initialize failed: status=%d body=%s", mcpRec.Code, mcpRec.Body.String())
	}
	if mcpRec.Header().Get("Mcp-Session-Id") == "" {
		t.Fatalf("expected Mcp-Session-Id header")
	}

	// notification returns 202 Accepted
	notifRec, _ := callMCP(allScopesToken, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if notifRec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for notification, got %d", notifRec.Code)
	}

	// tools/list reflects all scopes.
	listRec, listRes := callMCP(allScopesToken, `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	if listRec.Code != http.StatusOK || listRes["error"] != nil {
		t.Fatalf("mcp tools/list failed: %d %s", listRec.Code, listRec.Body.String())
	}
	mcpTools := listRes["result"].(map[string]any)["tools"].([]any)
	if len(mcpTools) != 32 {
		t.Fatalf("expected 32 MCP tools for all-scopes token, got %d", len(mcpTools))
	}

	// tools/list filters out unauthorized tools for narrower token (fullToken has no drama scope!)
	narrowRec, narrowRes := callMCP(fullToken, `{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{}}`)
	if narrowRec.Code != http.StatusOK {
		t.Fatalf("narrow tools/list failed: %d", narrowRec.Code)
	}
	narrowTools := narrowRes["result"].(map[string]any)["tools"].([]any)
	if len(narrowTools) >= len(mcpTools) {
		t.Fatalf("expected narrower token without drama scope to see fewer tools: narrow=%d all=%d", len(narrowTools), len(mcpTools))
	}

	getRec, getRes := callMCP(allScopesToken, fmt.Sprintf(`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"linghua_get_canvas","arguments":{"canvasId":%q,"nodeId":%q}}}`, newCanvasID, node2ID))
	if getRec.Code != http.StatusOK || getRes["error"] != nil || getRes["result"].(map[string]any)["isError"] != false {
		t.Fatalf("MCP single node failed: %s", getRec.Body.String())
	}
	single := getRes["result"].(map[string]any)["structuredContent"].(map[string]any)["canvas"].(map[string]any)
	if single["mode"] != "node" || single["payload"] != nil || single["node"].(map[string]any)["metadata"].(map[string]any)["assetId"] != assetID {
		t.Fatalf("unexpected MCP node projection: %+v", single)
	}
	batchRec, batchRes := callMCP(allScopesToken, fmt.Sprintf(`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"linghua_batch_canvas","arguments":{"canvasId":%q,"expectedRevision":%v,"operations":[{"type":"update_node","nodeId":"next-shot","patch":{"title":"定稿"}}]}}}`, newCanvasID, single["revision"]))
	if batchRec.Code != http.StatusOK || batchRes["error"] != nil || batchRes["result"].(map[string]any)["isError"] != false {
		t.Fatalf("MCP batch failed: %s", batchRec.Body.String())
	}
	singleOut := runCLI("canvas", "get", newCanvasID, "--node", "next-shot", "--json")
	var readback struct {
		Canvas struct {
			Node map[string]any `json:"node"`
		} `json:"canvas"`
	}
	if err := json.Unmarshal([]byte(singleOut), &readback); err != nil || readback.Canvas.Node["title"] != "定稿" {
		t.Fatalf("CLI could not read MCP change: %v %s", err, singleOut)
	}

	updateRec, updateRes := callMCP(allScopesToken, fmt.Sprintf(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"linghua_update_canvas_node","arguments":{"canvasId":%q,"nodeId":%q,"prompt":"雨后清晨"}}}`, newCanvasID, node2ID))
	if updateRec.Code != http.StatusOK || updateRes["error"] != nil || updateRes["result"].(map[string]any)["isError"] != false {
		t.Fatalf("MCP update failed: %s", updateRec.Body.String())
	}
	updated := updateRes["result"].(map[string]any)["structuredContent"].(map[string]any)["node"].(map[string]any)
	if meta := updated["metadata"].(map[string]any); meta["prompt"] != "雨后清晨" || meta["composerContent"] != meta["prompt"] {
		t.Fatalf("MCP prompt mismatch: %+v", meta)
	}
	delNodeOut := runCLI("canvas", "delete-node", newCanvasID, node2ID, "--json")
	if !strings.Contains(delNodeOut, node2ID) {
		t.Fatalf("delete-node output unexpected: %s", delNodeOut)
	}

	// tools/call: linghua_create_canvas & linghua_list_dramas
	callRec, callRes := callMCP(allScopesToken, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"linghua_create_canvas","arguments":{"title":"MCP新建画布","nodes":[{"type":"text","title":"脚本","content":"第一幕"}]}}}`)
	if callRec.Code != http.StatusOK || callRes["error"] != nil {
		t.Fatalf("mcp create_canvas failed: %d %s", callRec.Code, callRec.Body.String())
	}
	callResult := callRes["result"].(map[string]any)
	if callResult["isError"] != false {
		t.Fatalf("mcp create_canvas returned isError=true: %s", callRec.Body.String())
	}

	dramaCallRec, dramaCallRes := callMCP(allScopesToken, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"linghua_list_dramas","arguments":{"page":1,"pageSize":10}}}`)
	if dramaCallRec.Code != http.StatusOK || dramaCallRes["result"].(map[string]any)["isError"] != false {
		t.Fatalf("mcp list_dramas failed: %d %s", dramaCallRec.Code, dramaCallRec.Body.String())
	}

	// resources/read: linghua://whoami
	resRec, resBody := callMCP(allScopesToken, `{"jsonrpc":"2.0","id":6,"method":"resources/read","params":{"uri":"linghua://whoami"}}`)
	if resRec.Code != http.StatusOK || resBody["error"] != nil {
		t.Fatalf("mcp resources/read failed: %d %s", resRec.Code, resRec.Body.String())
	}

	readTool := func(name, args string) map[string]any {
		t.Helper()
		rec, response := callMCP(allScopesToken, fmt.Sprintf(`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args))
		result, ok := response["result"].(map[string]any)
		if rec.Code != http.StatusOK || !ok || result["isError"] != false {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
		return result["structuredContent"].(map[string]any)
	}

	t.Run("canvas title search and pagination", func(t *testing.T) {
		now := time.Now()
		for _, project := range []model.CanvasProject{
			{ID: "match-a", UserID: owner, Title: "Scene_分镜 1", UpdatedAt: now},
			{ID: "match-b", UserID: owner, Title: "Scene_分镜 2", UpdatedAt: now, PayloadJSON: `{"nodes":[{"id":"n1"},{"id":"n2"}],"connections":[{"id":"edge1"}]}`},
			{ID: "unrelated", UserID: owner, Title: "SceneX分镜", UpdatedAt: now},
			{ID: "private", UserID: other, Title: "Scene_分镜", UpdatedAt: now},
		} {
			if err := db.Create(&project).Error; err != nil {
				t.Fatal(err)
			}
		}
		const tool = "linghua_list_canvases"
		if original := readTool(tool, `{}`); len(original) != 1 || original["items"] == nil {
			t.Fatalf("no arguments must preserve the original response: %v", original)
		}
		first := readTool(tool, `{"q":"scene_分镜","pageSize":1}`)
		items := first["items"].([]any)
		if first["page"] != float64(1) || first["total"] != float64(2) || first["hasMore"] != true || len(items) != 1 || items[0].(map[string]any)["id"] != "match-a" {
			t.Fatalf("MCP first page: %v", first)
		}
		out := runCLI("canvas", "list", "--q", "scene_分镜", "--page", "2", "--limit", "1", "--json")
		var page struct {
			Items                 []service.ExternalCLICanvasSummary
			Page, PageSize, Total int
			HasMore               bool
		}
		if err := json.Unmarshal([]byte(out), &page); err != nil || page.Page != 2 || page.PageSize != 1 || page.Total != 2 || page.HasMore || len(page.Items) != 1 {
			t.Fatalf("CLI second page: %v %s", err, out)
		}
		if item := page.Items[0]; item.ID != "match-b" || item.NodeCount != 2 || item.EdgeCount != 1 || item.Name != "Scene_分镜 2" {
			t.Fatalf("CLI canvas summary: %+v", item)
		}
		if empty := readTool(tool, `{"q":"no-match"}`); empty["pageSize"] != float64(20) || len(empty["items"].([]any)) != 0 {
			t.Fatalf("MCP empty search: %v", empty)
		}
		for _, query := range []string{"page=0", "pageSize=-1", "page=invalid"} {
			if rec, _ := doJSON(http.MethodGet, "/api/linghua/cli/canvases?"+query, "", allScopesToken, ""); rec.Code != http.StatusBadRequest {
				t.Fatalf("invalid %s: %d", query, rec.Code)
			}
		}
	})

	t.Run("read episode by number and filter cast", func(t *testing.T) {
		for _, value := range []any{
			&model.DramaEpisode{ID: "by-number", ProjectID: dramaID, Number: 42, Title: "旧站台"},
			&model.DramaEpisode{ID: "42-id", ProjectID: dramaID, Number: 43, Title: "新站台"},
			&model.DramaEpisode{ID: "43", ProjectID: dramaID, Number: 44, Title: "数字 ID"},
			&model.DramaCast{ID: "station", ProjectID: dramaID, Kind: "scene", Name: "站台"},
			&model.DramaCast{ID: "ticket", ProjectID: dramaID, Kind: "prop", Name: "车票"},
		} {
			if err := db.Create(value).Error; err != nil {
				t.Fatal(err)
			}
		}
		base := "/api/linghua/cli/dramas/" + dramaID
		out := runCLI("drama", "episode", "get", dramaID, "42", "--json")
		var detail struct{ Episode model.DramaEpisode }
		if err := json.Unmarshal([]byte(out), &detail); err != nil || detail.Episode.ID != "by-number" || detail.Episode.Title != "旧站台" {
			t.Fatalf("CLI episode: %v %s", err, out)
		}
		for ref, id := range map[string]string{"42": "by-number", "42-id": "42-id", "43": "43"} {
			data := readTool("linghua_get_drama_episode", fmt.Sprintf(`{"dramaId":%q,"episodeId":%q}`, dramaID, ref))
			if data["episode"].(map[string]any)["id"] != id {
				t.Fatalf("MCP episode %s resolved incorrectly: %v", ref, data)
			}
		}
		if rec, _ := doJSON(http.MethodPatch, base+"/episodes/42", "", allScopesToken, `{"title":"禁止按集号修改"}`); rec.Code < 400 {
			t.Fatal("episode writes must still require an exact ID")
		}
		cast := runCLI("drama", "cast", "list", dramaID, "--kind", "scene", "--json")
		var settings struct{ Cast []model.DramaCast }
		if err := json.Unmarshal([]byte(cast), &settings); err != nil || len(settings.Cast) != 1 || settings.Cast[0].ID != "station" {
			t.Fatalf("CLI scene filter: %v %s", err, cast)
		}
		for _, kind := range []string{"character", "scene", "prop"} {
			data := readTool("linghua_list_drama_cast", fmt.Sprintf(`{"dramaId":%q,"kind":%q}`, dramaID, kind))
			items := data["cast"].([]any)
			if len(items) != 1 || items[0].(map[string]any)["kind"] != kind {
				t.Fatalf("MCP %s filter: %v", kind, items)
			}
		}
		if data := readTool("linghua_list_drama_cast", fmt.Sprintf(`{"dramaId":%q}`, dramaID)); len(data["cast"].([]any)) != 3 {
			t.Fatalf("unfiltered cast: %v", data)
		}
		for path, status := range map[string]int{"/episodes/0": 400, "/episodes/99": 404, "/cast?kind=invalid": 400} {
			if rec, _ := doJSON(http.MethodGet, base+path, "", allScopesToken, ""); rec.Code != status {
				t.Fatalf("%s: expected %d, got %d", path, status, rec.Code)
			}
		}
		for _, path := range []string{"/episodes/42", "/cast?kind=scene"} {
			if rec, _ := doJSON(http.MethodGet, base+path, other, "", ""); rec.Code != http.StatusNotFound {
				t.Fatalf("another account must not read %s: %d", path, rec.Code)
			}
		}
	})
}

func TestExternalCLIAndMCPModelPricing(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	db, err := database.Open(database.Config{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := database.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}

	const owner = "pricing-owner"
	imgCap := service.DefaultModelCapabilityConfigForModel(string(model.ChannelInterfaceGeminiImage), "gemini-nano-banana-2.1")
	imgCap.Image.Resolution.Supported = true
	imgCap.Image.Resolution.Values = []string{"1k", "2k"}
	imgCap.Image.Resolution.Default = "1k"
	imgCapJSON, err := json.Marshal(imgCap)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []any{
		&model.User{ID: owner, Username: owner, DisplayName: "创作者", Role: model.UserRoleUser, Status: model.UserStatusActive},
		&model.AuthSession{ID: owner, UserID: owner, TokenHash: auth.HashToken(owner), ExpiresAt: time.Now().Add(time.Hour)},
		&model.ModelChannel{ID: "ch-1", Scope: "system", Name: "系统渠道", Enabled: true},
		&model.ChannelModel{
			ID:                    "cm-img-1",
			ChannelID:             "ch-1",
			ModelKey:              "seedream-4",
			DisplayName:           "Seedream 4",
			Capability:            "image",
			Protocol:              model.ChannelInterfaceGeminiImage,
			CapabilityConfigJSON:  string(imgCapJSON),
			PriceCurrency:         model.PriceCurrencyCredits,
			BillingMode:           "fixed_request",
			UnitPriceMicrocredits: 200_000,
			PriceConfigured:       true,
			Enabled:               true,
		},
		&model.ChannelModelPriceTier{
			ID:                    "tier-1k",
			ChannelModelID:        "cm-img-1",
			SelectorKey:           `{"imageResolution":"1k"}`,
			SelectorJSON:          `{"imageResolution":"1k"}`,
			Resolution:            "1K",
			BillingMode:           "fixed_request",
			UnitPriceMicrocredits: 200_000,
			PriceConfigured:       true,
			Enabled:               true,
		},
		&model.ChannelModelPriceTier{
			ID:                    "tier-2k",
			ChannelModelID:        "cm-img-1",
			SelectorKey:           `{"imageResolution":"2k"}`,
			SelectorJSON:          `{"imageResolution":"2k"}`,
			Resolution:            "2K",
			BillingMode:           "fixed_request",
			UnitPriceMicrocredits: 500_000,
			PriceConfigured:       true,
			Enabled:               true,
		},
	} {
		if err := db.Create(value).Error; err != nil {
			t.Fatal(err)
		}
	}

	svc := service.New(repository.New(db), dir)
	t.Cleanup(func() { _ = svc.Close() })
	previousRuntime := runtimeService
	ConfigureRuntime(svc)
	t.Cleanup(func() { ConfigureRuntime(previousRuntime) })

	router := gin.New()
	RegisterExternalCLIRoutes(router.Group("/api"), svc)
	RegisterExternalMCPRoutes(router.Group("/api"), svc)

	// Create a read token.
	tokenReq := httptest.NewRequest(http.MethodPost, "/api/linghua/cli/tokens", strings.NewReader(`{"name":"Pricing Agent","scopes":["read"],"expiresInDays":7}`))
	tokenReq.Header.Set("Content-Type", "application/json")
	tokenReq.AddCookie(&http.Cookie{Name: service.SessionCookieName, Value: owner + "." + owner})
	tokenRec := httptest.NewRecorder()
	router.ServeHTTP(tokenRec, tokenReq)
	if tokenRec.Code != http.StatusOK {
		t.Fatalf("create token failed: %d %s", tokenRec.Code, tokenRec.Body.String())
	}
	var tokenEnv map[string]any
	_ = json.Unmarshal(tokenRec.Body.Bytes(), &tokenEnv)
	plainToken := tokenEnv["data"].(map[string]any)["plainToken"].(string)

	assertPricingPayload := func(source string, payload map[string]any) {
		t.Helper()
		if payload["pricingUnit"] != "credits" {
			t.Fatalf("%s: expected pricingUnit=credits, got %#v", source, payload["pricingUnit"])
		}
		if payload["pricingScale"] != float64(1_000_000) {
			t.Fatalf("%s: expected pricingScale=1000000, got %#v", source, payload["pricingScale"])
		}
		models, ok := payload["models"].([]any)
		if !ok || len(models) != 1 {
			t.Fatalf("%s: expected 1 model, got %#v", source, payload["models"])
		}
		m := models[0].(map[string]any)
		if m["priceLabel"] != "0.2-0.5 积分/次" {
			t.Fatalf("%s: expected priceLabel=0.2-0.5 积分/次, got %#v", source, m["priceLabel"])
		}
		tiers, ok := m["priceTiers"].([]any)
		if !ok || len(tiers) != 2 {
			t.Fatalf("%s: expected 2 priceTiers, got %#v", source, m["priceTiers"])
		}
		firstTier := tiers[0].(map[string]any)
		if firstTier["priceCredits"] != "0.2" && firstTier["priceCredits"] != "0.5" {
			t.Fatalf("%s: unexpected tier priceCredits: %#v", source, firstTier)
		}
	}

	// 1. CLI REST endpoint: GET /api/linghua/cli/models
	cliReq := httptest.NewRequest(http.MethodGet, "/api/linghua/cli/models?type=image", nil)
	cliReq.Header.Set("Authorization", "Bearer "+plainToken)
	cliRec := httptest.NewRecorder()
	router.ServeHTTP(cliRec, cliReq)
	if cliRec.Code != http.StatusOK {
		t.Fatalf("cli models failed: %d %s", cliRec.Code, cliRec.Body.String())
	}
	var cliEnv map[string]any
	_ = json.Unmarshal(cliRec.Body.Bytes(), &cliEnv)
	assertPricingPayload("CLI /models", cliEnv["data"].(map[string]any))

	// 2. MCP tools/call: linghua_list_models
	mcpCallReq := httptest.NewRequest(http.MethodPost, "/api/linghua/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"linghua_list_models","arguments":{"type":"image"}}}`))
	mcpCallReq.Header.Set("Content-Type", "application/json")
	mcpCallReq.Header.Set("Authorization", "Bearer "+plainToken)
	mcpCallRec := httptest.NewRecorder()
	router.ServeHTTP(mcpCallRec, mcpCallReq)
	if mcpCallRec.Code != http.StatusOK {
		t.Fatalf("mcp linghua_list_models failed: %d %s", mcpCallRec.Code, mcpCallRec.Body.String())
	}
	var mcpCallResp map[string]any
	_ = json.Unmarshal(mcpCallRec.Body.Bytes(), &mcpCallResp)
	resultObj := mcpCallResp["result"].(map[string]any)
	if resultObj["isError"] != false {
		t.Fatalf("mcp linghua_list_models returned error: %s", mcpCallRec.Body.String())
	}
	assertPricingPayload("MCP linghua_list_models", resultObj["structuredContent"].(map[string]any))

	// 3. MCP resources/read: linghua://models
	mcpResReq := httptest.NewRequest(http.MethodPost, "/api/linghua/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"resources/read","params":{"uri":"linghua://models"}}`))
	mcpResReq.Header.Set("Content-Type", "application/json")
	mcpResReq.Header.Set("Authorization", "Bearer "+plainToken)
	mcpResRec := httptest.NewRecorder()
	router.ServeHTTP(mcpResRec, mcpResReq)
	if mcpResRec.Code != http.StatusOK {
		t.Fatalf("mcp resources/read linghua://models failed: %d %s", mcpResRec.Code, mcpResRec.Body.String())
	}
	var mcpResResp map[string]any
	_ = json.Unmarshal(mcpResRec.Body.Bytes(), &mcpResResp)
	contents := mcpResResp["result"].(map[string]any)["contents"].([]any)
	var resourcePayload map[string]any
	if err := json.Unmarshal([]byte(contents[0].(map[string]any)["text"].(string)), &resourcePayload); err != nil {
		t.Fatalf("parse linghua://models resource json failed: %v", err)
	}
	assertPricingPayload("MCP linghua://models", resourcePayload)

	t.Run("search and detail", func(t *testing.T) {
		assertDetail := func(data map[string]any) {
			t.Helper()
			item := data["model"].(map[string]any)
			if item["id"] != "cm-img-1" || item["channelId"] != "ch-1" || item["modelKey"] != "seedream-4" || item["capabilityConfig"] == nil || item["priceLabel"] != "0.2-0.5 积分/次" || len(item["priceTiers"].([]any)) != 2 {
				t.Fatalf("model detail lost catalog information: %#v", item)
			}
		}
		for _, route := range []string{"cm-img-1?channelId=wrong", "seedream-4", "cm-img"} {
			req := httptest.NewRequest(http.MethodGet, "/api/linghua/cli/models/"+route, nil)
			req.Header.Set("Authorization", "Bearer "+plainToken)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("unexpected model match for %s: HTTP %d", route, rec.Code)
			}
		}
		mcp := func(name, arguments string) map[string]any {
			t.Helper()
			body := fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, arguments)
			req := httptest.NewRequest(http.MethodPost, "/api/linghua/mcp", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+plainToken)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			var response map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || rec.Code != http.StatusOK {
				t.Fatalf("MCP %s failed: %v, HTTP %d", name, err, rec.Code)
			}
			return response["result"].(map[string]any)["structuredContent"].(map[string]any)
		}
		assertPricingPayload("MCP model search", mcp("linghua_list_models", `{"q":"DREAM 4","channelId":"ch-1"}`))
		if response := mcp("linghua_list_models", `{"q":"seedream","channelId":"wrong"}`); response["total"] != float64(0) {
			t.Fatalf("unexpected results for another channel: %#v", response)
		}
		assertDetail(mcp("linghua_get_model", `{"modelId":"cm-img-1","channelId":"ch-1"}`))

		srv := httptest.NewServer(router)
		defer srv.Close()
		_, runCLI := externalCLIProcess(t, srv.URL, plainToken)
		runModels := func(args ...string) map[string]any {
			t.Helper()
			output := runCLI(append(append([]string{"models"}, args...), "--json")...)
			var result map[string]any
			if err := json.Unmarshal([]byte(output), &result); err != nil {
				t.Fatalf("models %v failed: %v, %s", args, err, output)
			}
			return result
		}
		assertPricingPayload("CLI model search", runModels("--q", "DREAM-4", "--type", "image", "--channel", "ch-1"))
		if result := runModels("--q", "absent"); result["total"] != float64(0) {
			t.Fatalf("unexpected search results: %#v", result)
		}
		assertDetail(runModels("get", "cm-img-1", "--channel", "ch-1"))
	})

	// 4. GET /api/linghua/cli/whoami defaults to including modelCounts, while includeModelCounts=0 skips catalog evaluation.
	whoamiDefaultReq := httptest.NewRequest(http.MethodGet, "/api/linghua/cli/whoami", nil)
	whoamiDefaultReq.Header.Set("Authorization", "Bearer "+plainToken)
	whoamiDefaultRec := httptest.NewRecorder()
	router.ServeHTTP(whoamiDefaultRec, whoamiDefaultReq)
	if whoamiDefaultRec.Code != http.StatusOK {
		t.Fatalf("default whoami failed: %d %s", whoamiDefaultRec.Code, whoamiDefaultRec.Body.String())
	}
	var whoamiDefaultEnv map[string]any
	_ = json.Unmarshal(whoamiDefaultRec.Body.Bytes(), &whoamiDefaultEnv)
	defaultCounts := whoamiDefaultEnv["data"].(map[string]any)["modelCounts"].(map[string]any)
	if defaultCounts["image"] != float64(1) {
		t.Fatalf("expected default whoami modelCounts.image=1, got %#v", defaultCounts)
	}

	whoamiSkipReq := httptest.NewRequest(http.MethodGet, "/api/linghua/cli/whoami?includeModelCounts=0", nil)
	whoamiSkipReq.Header.Set("Authorization", "Bearer "+plainToken)
	whoamiSkipRec := httptest.NewRecorder()
	router.ServeHTTP(whoamiSkipRec, whoamiSkipReq)
	if whoamiSkipRec.Code != http.StatusOK {
		t.Fatalf("whoami includeModelCounts=0 failed: %d %s", whoamiSkipRec.Code, whoamiSkipRec.Body.String())
	}
	var whoamiSkipEnv map[string]any
	_ = json.Unmarshal(whoamiSkipRec.Body.Bytes(), &whoamiSkipEnv)
	skipCounts := whoamiSkipEnv["data"].(map[string]any)["modelCounts"].(map[string]any)
	if skipCounts["image"] != float64(0) {
		t.Fatalf("expected includeModelCounts=0 whoami modelCounts.image=0, got %#v", skipCounts)
	}
}

func TestExternalCLIDownloadRateLimitAndBoundedBundleCache(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("CANVAS_PUBLIC_BASE_URL", "")

	// Reset cache before and after test.
	resetCache := func() {
		externalBundleCache.mu.Lock()
		externalBundleCache.entries = make(map[string][]byte)
		externalBundleCache.order = nil
		externalBundleCache.mu.Unlock()
	}
	resetCache()
	t.Cleanup(resetCache)

	// 1. Even with CANVAS_PUBLIC_BASE_URL unset, skill-bundle.zip is cached and bounded to externalBundleCacheMaxEntries (32).
	first, err := cachedExternalSkillBundleZip("https://host-0.example.com", "LingHuaTV")
	if err != nil {
		t.Fatal(err)
	}
	second, err := cachedExternalSkillBundleZip("https://host-0.example.com", "LingHuaTV")
	if err != nil {
		t.Fatal(err)
	}
	if &first[0] != &second[0] {
		t.Fatal("expected cached skill-bundle.zip payload slice to be reused when CANVAS_PUBLIC_BASE_URL is unset")
	}
	for i := 1; i < externalBundleCacheMaxEntries+10; i++ {
		if _, err := cachedExternalSkillBundleZip("https://host-"+string(rune('a'+(i%26)))+strings.Repeat("x", i%5)+".example.com/"+time.Duration(i).String(), "LingHuaTV"); err != nil {
			t.Fatal(err)
		}
	}
	externalBundleCache.mu.Lock()
	entryCount := len(externalBundleCache.entries)
	orderCount := len(externalBundleCache.order)
	externalBundleCache.mu.Unlock()
	if entryCount > externalBundleCacheMaxEntries || orderCount > externalBundleCacheMaxEntries {
		t.Fatalf("bundle cache exceeded max entries %d: entries=%d order=%d", externalBundleCacheMaxEntries, entryCount, orderCount)
	}

	// 2. /linghua/cli/download/* enforces IP-based rate limit.
	dir := t.TempDir()
	db, err := database.Open(database.Config{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := database.MigrateSchema(db); err != nil {
		t.Fatal(err)
	}
	svc := service.New(repository.New(db), dir)
	t.Cleanup(func() { _ = svc.Close() })
	router := gin.New()
	RegisterExternalCLIRoutes(router.Group("/api"), svc)

	for i := 0; i < 120; i++ {
		req := httptest.NewRequest(http.MethodGet, "/api/linghua/cli/download/skill.md", nil)
		req.RemoteAddr = "10.9.8.7:4321"
		req.Host = "linghua.example.com"
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("download request %d status=%d, want 200", i+1, rec.Code)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/api/linghua/cli/download/skill-bundle.zip", nil)
	req.RemoteAddr = "10.9.8.7:4321"
	req.Host = "linghua.example.com"
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("121st download request status=%d, want 429", rec.Code)
	}
}
