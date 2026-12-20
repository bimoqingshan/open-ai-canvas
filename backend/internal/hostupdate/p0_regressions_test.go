package hostupdate

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeInspectRunner struct {
	digest string
}

func (f *fakeInspectRunner) Run(_ context.Context, _ string, _ []string, _ []string, stdout, _ io.Writer) error {
	raw, _ := json.Marshal([]string{f.digest})
	_, err := stdout.Write(raw)
	return err
}

func TestHealthURLRespectsBindHost(t *testing.T) {
	cases := []struct {
		name string
		env  string
		want string
	}{
		{"default empty", "CANVAS_HTTP_PORT=4000\n", "http://127.0.0.1:4000/api/health/ready"},
		{"wildcard ipv4", "CANVAS_BIND_HOST=0.0.0.0\nCANVAS_HTTP_PORT=3001\n", "http://127.0.0.1:3001/api/health/ready"},
		{"wildcard ipv6", "CANVAS_BIND_HOST=::\nCANVAS_HTTP_PORT=3002\n", "http://127.0.0.1:3002/api/health/ready"},
		{"specific ipv4", "CANVAS_BIND_HOST=10.0.1.5\nCANVAS_HTTP_PORT=3003\n", "http://10.0.1.5:3003/api/health/ready"},
		{"specific ipv6", "CANVAS_BIND_HOST=fd00::1\nCANVAS_HTTP_PORT=3004\n", "http://[fd00::1]:3004/api/health/ready"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(tc.env), 0o600); err != nil {
				t.Fatal(err)
			}
			m := &Manager{config: Config{InstallDir: dir, EnvFile: ".env"}}
			if got := m.healthURL(); got != tc.want {
				t.Fatalf("healthURL() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestVerifyImagesWithChecksumsFailsClosedWhenDigestMissing(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	runner := &fakeInspectRunner{digest: "ghcr.io/ddcat-ai/open-ai-canvas-backend@sha256:" + strings.Repeat("a", 64)}
	m := &Manager{
		config: Config{ReleasePublicKey: base64.StdEncoding.EncodeToString(pub)},
		runner: runner,
	}
	images := deploymentImages{
		backend: "ghcr.io/ddcat-ai/open-ai-canvas-backend:v1.0.0",
		web:     "ghcr.io/ddcat-ai/open-ai-canvas-web:v1.0.0",
		agent:   "ghcr.io/ddcat-ai/open-ai-canvas-agent:v1.0.0",
	}
	_, err = m.verifyImagesWithChecksums(images, []byte(strings.Repeat("b", 64)+"  docker-compose.deploy.yml\n"))
	if err == nil || !strings.Contains(err.Error(), "缺少") {
		t.Fatalf("expected missing digest error, got %v", err)
	}
}

type envRecordingRunner struct {
	args []string
	env  []string
}

func (r *envRecordingRunner) Run(_ context.Context, _ string, args, env []string, _, _ io.Writer) error {
	r.args = append([]string(nil), args...)
	r.env = append([]string(nil), env...)
	return nil
}

func TestFlushRedisStatePassesRedisCLIAuthIntoContainer(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	if err := os.WriteFile(envPath, []byte("CANVAS_REDIS_PASSWORD=super-secret-pass\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := &envRecordingRunner{}
	m := &Manager{
		config: Config{InstallDir: dir, EnvFile: ".env", ComposeFile: "docker-compose.deploy.yml"},
		runner: runner,
	}
	if err := m.flushRedisState("v1.2.3"); err != nil {
		t.Fatalf("flushRedisState failed: %v", err)
	}
	joined := strings.Join(runner.args, " ")
	if !strings.Contains(joined, "exec -T -e REDISCLI_AUTH redis redis-cli --no-auth-warning FLUSHDB") {
		t.Fatalf("unexpected docker exec args: %q", joined)
	}
	if strings.Contains(joined, "super-secret-pass") {
		t.Fatalf("redis password must not appear in argv: %q", joined)
	}
	foundEnv := false
	for _, entry := range runner.env {
		if entry == "REDISCLI_AUTH=super-secret-pass" {
			foundEnv = true
		}
	}
	if !foundEnv {
		t.Fatalf("expected REDISCLI_AUTH in host env, got %#v", runner.env)
	}
}

func TestEnsureRedisPasswordBackfillsBuiltInAndSkipsExternal(t *testing.T) {
	dir := t.TempDir()

	// Built-in unauthenticated Redis should be backfilled atomically with REDIS_URL.
	builtinPath := filepath.Join(dir, "builtin.env")
	if err := os.WriteFile(builtinPath, []byte("REDIS_URL=redis://redis:6379/2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensureRedisPassword(builtinPath); err != nil {
		t.Fatalf("ensureRedisPassword(builtin) failed: %v", err)
	}
	values, err := readEnvFile(builtinPath)
	if err != nil {
		t.Fatal(err)
	}
	pass := values["CANVAS_REDIS_PASSWORD"]
	if len(pass) != 48 {
		t.Fatalf("expected 48-char hex password, got %q", pass)
	}
	if values["REDIS_URL"] != "redis://:"+pass+"@redis:6379/2" {
		t.Fatalf("unexpected REDIS_URL: %q", values["REDIS_URL"])
	}

	// External Redis must remain untouched.
	extPath := filepath.Join(dir, "external.env")
	if err := os.WriteFile(extPath, []byte("REDIS_URL=redis://redis.internal:6379/0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensureRedisPassword(extPath); err != nil {
		t.Fatalf("ensureRedisPassword(external) failed: %v", err)
	}
	extValues, err := readEnvFile(extPath)
	if err != nil {
		t.Fatal(err)
	}
	if extValues["CANVAS_REDIS_PASSWORD"] != "" || extValues["REDIS_URL"] != "redis://redis.internal:6379/0" {
		t.Fatalf("external redis config was modified: %#v", extValues)
	}
}

func TestWriteComposeEnvOverrideBackfillsAgentTokenForPreflight(t *testing.T) {
	dir := t.TempDir()
	stateDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("CANVAS_IMAGE_TAG=1.0.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := &Manager{config: Config{InstallDir: dir, EnvFile: ".env", StateDir: stateDir}}
	overridePath, err := m.writeComposeEnvOverride(deploymentImages{backend: "b", web: "w", agent: "a"})
	if err != nil {
		t.Fatalf("writeComposeEnvOverride failed: %v", err)
	}
	defer os.Remove(overridePath)
	values, err := readEnvFile(overridePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(values["YINGCE_AGENT_TOKEN"]) < 32 {
		t.Fatalf("expected backfilled YINGCE_AGENT_TOKEN in override, got %q", values["YINGCE_AGENT_TOKEN"])
	}
}
