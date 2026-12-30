package handler

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func externalCLIFailure(t *testing.T, home, token string, args ...string) string {
	t.Helper()
	cmd := externalCLICommand(t, home, token, args...)
	out, err := cmd.CombinedOutput()
	if err == nil || cmd.ProcessState.ExitCode() != 1 {
		t.Fatalf("expected CLI exit 1, got %v: %s", err, out)
	}
	return string(out)
}

func TestExternalCLIWait(t *testing.T) {
	// Control remote task progress, including a stalled GET, without starting a paid job.
	var submitted, polled atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var status string
		switch r.Method + " " + r.URL.Path {
		case "POST /api/linghua/cli/generate":
			submitted.Add(1)
			status = "queued"
		case "GET /api/linghua/cli/tasks/task-1":
			status = "running"
			if polled.Add(1) >= 3 {
				status = "completed"
			}
		case "GET /api/linghua/cli/tasks/stalled":
			<-r.Context().Done()
			return
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, `{"code":0,"data":{"task":{"id":"task-1","status":%q}}}`, status)
	}))
	t.Cleanup(server.Close)
	home, run := externalCLIProcess(t, server.URL, "test")
	for _, args := range [][]string{
		{"image", "scene", "--timeout", "0s"},
		{"audio", "voice", "--interval", "999ms"},
		{"text", "write", "--timeout", "10"},
		{"video", "story", "--no-wait", "--timeout", "1h"},
		{"task", "get", "task-1", "--interval", "1s"},
	} {
		if out := externalCLIFailure(t, home, "test", args...); !strings.Contains(out, "--") {
			t.Fatalf("missing option error: %s", out)
		}
	}
	if submitted.Load() != 0 || polled.Load() != 0 {
		t.Fatal("invalid wait options reached the server")
	}

	out := externalCLIFailure(t, home, "test", "video", "story", "--timeout", "400ms", "--interval", "1m", "--json")
	var timeout struct{ Error, Reason, TaskID, Status, ResumeCommand string }
	if err := json.Unmarshal([]byte(out), &timeout); err != nil || timeout.Error == "" || timeout.Reason != "wait_timeout" ||
		timeout.TaskID != "task-1" || timeout.Status != "running" || timeout.ResumeCommand != "linghua task get task-1 --wait" {
		t.Fatalf("timeout receipt: %s, %v", out, err)
	}
	start := time.Now()
	out = run("task", "get", "task-1", "--wait", "--interval", "1.001s", "--timeout", "2.2s", "--json")
	if !strings.Contains(out, "completed") || time.Since(start) < time.Second || polled.Load() != 3 || submitted.Load() != 1 {
		t.Fatalf("unexpected polling or retry: %s, submitted=%d polled=%d", out, submitted.Load(), polled.Load())
	}
	if out := externalCLIFailure(t, home, "test", "task", "get", "stalled", "--wait", "--timeout", "250ms"); !strings.Contains(out, "linghua task get stalled --wait") {
		t.Fatalf("timeout during GET: %s", out)
	}
	if out := run("image", "scene", "--no-wait", "--json"); !strings.Contains(out, "queued") || polled.Load() != 3 {
		t.Fatalf("unexpected --no-wait behavior: %s", out)
	}
	if out := run("text", "write", "--json"); !strings.Contains(out, "completed") || polled.Load() != 4 {
		t.Fatalf("unexpected default wait behavior: %s", out)
	}
}

func checkExternalBuiltinSkill(t *testing.T, origin string) {
	home, run := externalCLIProcess(t, origin, "")
	var installed struct {
		Version string
	}
	out := run("skill", "install-self", "--target", "claude", "--json")
	if err := json.Unmarshal([]byte(out), &installed); err != nil || installed.Version != strings.TrimSpace(run("--version")) {
		t.Fatalf("installed skill and CLI versions differ: %v %s", err, out)
	}
	root := filepath.Join(home, ".claude", "skills", "linghua-tv")
	res, err := http.Get(origin + "/api/linghua/cli/download/skill-bundle.zip")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range zr.File {
		content, err := fs.ReadFile(zr, entry.Name)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(filepath.Dir(root), entry.Name))
		if err != nil || !bytes.Equal(got, content) {
			t.Fatalf("installed %s differs from zip: %v", entry.Name, err)
		}
	}
	api := filepath.Join(root, "references", "api.md")
	if err := os.Remove(api); err != nil {
		t.Fatal(err)
	}
	for _, flags := range [][]string{nil, {"--offline", "--url", "http://127.0.0.1:1"}} {
		out := run(append([]string{"skill", "status", "--target", "claude", "--json"}, flags...)...)
		if !strings.Contains(out, `"status": "incomplete"`) || !strings.Contains(out, `"references/api.md"`) {
			t.Fatalf("missing companion undetected: %s", out)
		}
	}
	run("skill", "install-self", "--target", "claude")
	script := filepath.Join(root, "scripts", "linghua.mjs")
	custom := filepath.Join(root, "notes.md")
	for _, name := range []string{script, custom} {
		if err := os.WriteFile(name, []byte("local edit"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	upgrade := "linghua skill install-self --target claude --force"
	if out := run("skill", "status", "--target", "claude"); !strings.Contains(out, "scripts/linghua.mjs") || !strings.Contains(out, upgrade) {
		t.Fatalf("missing upgrade guidance: %s", out)
	}
	if out := externalCLIFailure(t, home, "", "skill", "install-self"); !strings.Contains(out, upgrade) {
		t.Fatalf("missing conflict guidance: %s", out)
	}
	if _, err := os.Stat(filepath.Join(home, ".agents")); !os.IsNotExist(err) {
		t.Fatalf("wrote another target before conflict: %v", err)
	}
	externalCLIFailure(t, home, "", "skill", "install-self", "--target", "claude", "--force=false")
	if got, err := os.ReadFile(script); err != nil || string(got) != "local edit" {
		t.Fatal("overwrote a local edit without --force")
	}
	run("skill", "install-self", "--target", "claude", "--force")
	if out := run("skill", "status", "--target", "claude", "--json"); !strings.Contains(out, `"status": "current"`) {
		t.Fatalf("failed to restore package: %s", out)
	}
	if got, err := os.ReadFile(custom); err != nil || string(got) != "local edit" {
		t.Fatal("--force changed a file outside the package")
	}

	// Older installers wrote SKILL.md alone. Updating it needs explicit consent.
	if err := os.Remove(script); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(api); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(root, "SKILL.md")
	if err := os.WriteFile(legacy, []byte("---\nmetadata:\n  version: \"1.2.0\"\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out = run("skill", "status", "--target", "claude")
	if !strings.Contains(out, "安装不完整 1.2.0") || !strings.Contains(out, upgrade) {
		t.Fatalf("legacy skill needs upgrade: %s", out)
	}
	run("skill", "install-self", "--target", "claude", "--force")
	if out := run("skill", "status", "--target", "claude", "--json"); !strings.Contains(out, `"status": "current"`) {
		t.Fatalf("legacy package upgrade failed: %s", out)
	}
}

func checkExternalInstallScripts(t *testing.T, origin string) {
	for _, tc := range []struct {
		shell  string
		script string
		args   []string
	}{
		{"bash", renderExternalInstallSh(origin, "LingHua"), nil},
		{"pwsh", renderExternalInstallPs1(origin, "LingHua"), []string{"-NoProfile", "-NonInteractive", "-Command", "Invoke-Expression ([Console]::In.ReadToEnd())"}},
	} {
		t.Run(tc.shell, func(t *testing.T) {
			if !strings.Contains(tc.script, "skill install-self --url") || !strings.Contains(tc.script, "LINGHUA_INSTALL_SKILL") ||
				strings.Contains(tc.script, "--force") || strings.Contains(tc.script, "%!") {
				t.Fatalf("invalid %s installer", tc.shell)
			}
			if _, err := exec.LookPath(tc.shell); err != nil {
				t.Skipf("%s not installed", tc.shell)
			}
			if _, err := exec.LookPath("node"); err != nil {
				t.Skip("node not installed")
			}
			home := t.TempDir()
			bin := filepath.Join(home, "local bin")
			if err := os.Mkdir(filepath.Join(home, ".claude"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("LINGHUA_URL", origin+"/")
			t.Setenv("LINGHUA_TOKEN", "")
			t.Setenv("LINGHUA_BIN_DIR", bin)
			for _, enabled := range []string{"0", "1"} {
				t.Setenv("LINGHUA_INSTALL_SKILL", enabled)
				cmd := exec.Command(tc.shell, tc.args...)
				cmd.Stdin = strings.NewReader(tc.script)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("installer: %v %s", err, out)
				}
				if enabled == "0" {
					if _, err := os.Stat(filepath.Join(home, ".agents")); !os.IsNotExist(err) {
						t.Fatalf("ignored install opt-out: %v", err)
					}
				}
			}
			check := exec.Command("node", filepath.Join(bin, "linghua.mjs"), "skill", "status", "--json")
			expected := 1
			if tc.shell == "bash" {
				expected = 2
				check = exec.Command(filepath.Join(bin, "linghua"), "skill", "status", "--json")
			}
			if out, err := check.CombinedOutput(); err != nil || strings.Count(string(out), `"status": "current"`) != expected {
				t.Fatalf("installer result: %v %s", err, out)
			}
		})
	}
}
