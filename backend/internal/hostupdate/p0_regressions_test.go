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
