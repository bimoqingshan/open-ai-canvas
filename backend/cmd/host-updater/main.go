package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"yingce/backend/internal/hostupdate"
)

const (
	defaultSocketMode os.FileMode = 0o660
	defaultSocketGID              = 65500
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context) error {
	socketPath := env("CANVAS_UPDATER_SOCKET", "/run/open-ai-canvas-updater/updater.sock")
	token := strings.TrimSpace(os.Getenv("CANVAS_UPDATER_TOKEN"))
	manager, err := hostupdate.NewManager(hostupdate.Config{
		Repository:          env("CANVAS_UPDATER_REPOSITORY", "ddcat-ai/open-ai-canvas"),
		InstallDir:          env("CANVAS_UPDATER_INSTALL_DIR", "/opt/open-ai-canvas"),
		ComposeFile:         env("CANVAS_UPDATER_COMPOSE_FILE", "docker-compose.deploy.yml"),
		EnvFile:             env("CANVAS_UPDATER_ENV_FILE", ".env"),
		StateDir:            env("CANVAS_UPDATER_STATE_DIR", "/var/lib/open-ai-canvas-updater"),
		BackupDir:           env("CANVAS_UPDATER_BACKUP_DIR", "/opt/open-ai-canvas/backups"),
		HealthURL:           strings.TrimSpace(os.Getenv("CANVAS_UPDATER_HEALTH_URL")),
		GitHubToken:         strings.TrimSpace(os.Getenv("CANVAS_UPDATER_GITHUB_TOKEN")),
		StableWindow:        envDuration("CANVAS_UPDATER_STABLE_WINDOW", 30*time.Second),
		StepTimeout:         envDuration("CANVAS_UPDATER_STEP_TIMEOUT", 20*time.Minute),
		BinaryPath:          env("CANVAS_UPDATER_BINARY_PATH", "/usr/local/bin/open-ai-canvas-host-updater"),
		ServiceName:         env("CANVAS_UPDATER_SERVICE_NAME", "open-ai-canvas-updater.service"),
		SelfUpdate:          envBool("CANVAS_UPDATER_SELF_UPDATE", true),
		ReleasePublicKey:    strings.TrimSpace(os.Getenv("CANVAS_UPDATER_RELEASE_PUBLIC_KEY")),
		RequireSignedMirror: !envBool("CANVAS_UPDATER_ALLOW_UNSIGNED_MIRROR", true),
	})
	if err != nil {
		return err
	}
	server, err := hostupdate.NewServer(manager, token)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o750); err != nil {
		return err
	}
	socketMode, err := parseSocketMode(firstEnv("HOST_UPDATER_SOCKET_MODE", "CANVAS_UPDATER_SOCKET_MODE"), defaultSocketMode)
	if err != nil {
		return err
	}
	socketGID, applyGID, err := resolveSocketGID(firstEnv("HOST_UPDATER_SOCKET_GID", "CANVAS_UPDATER_SOCKET_GID"), os.Geteuid() == 0)
	if err != nil {
		return err
	}
	if err := removeStaleSocket(socketPath); err != nil {
		return err
	}
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		return err
	}
	defer listener.Close()
	defer os.Remove(socketPath)
	if err := configureSocketPermissions(socketPath, socketMode, socketGID, applyGID); err != nil {
		return err
	}
	httpServer := &http.Server{Handler: server.Handler(), ReadHeaderTimeout: 5 * time.Second}
	serveErr := make(chan error, 1)
	go func() { serveErr <- httpServer.Serve(listener) }()
	log.Printf("host updater listening on unix://%s", socketPath)
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		httpErr := httpServer.Shutdown(shutdownCtx)
		cancel()
		drainCtx, drainCancel := context.WithTimeout(context.Background(), manager.StepTimeout())
		drainErr := manager.Shutdown(drainCtx)
		drainCancel()
		return errors.Join(httpErr, drainErr)
	case err := <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("拒绝删除非 Socket 路径 %s", path)
	}
	return os.Remove(path)
}

func env(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func firstEnv(keys ...string) string {
	for _, key := range keys {
		if value := strings.TrimSpace(os.Getenv(key)); value != "" {
			return value
		}
	}
	return ""
}

func parseSocketMode(raw string, fallback os.FileMode) (os.FileMode, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseUint(raw, 8, 32)
	if err != nil || parsed == 0 || parsed > 0o777 {
		return 0, fmt.Errorf("HOST_UPDATER_SOCKET_MODE 无效：%q（应为 0660 这类八进制权限）", raw)
	}
	return os.FileMode(parsed), nil
}

func resolveSocketGID(raw string, isRoot bool) (int, bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		if isRoot {
			return defaultSocketGID, true, nil
		}
		return -1, false, nil
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil || parsed < 0 {
		return -1, false, fmt.Errorf("HOST_UPDATER_SOCKET_GID 无效：%q（必须是非负整数）", raw)
	}
	return parsed, true, nil
}

func isSharedSystemDir(dir string) bool {
	cleaned := filepath.Clean(dir)
	if cleaned == filepath.Clean(os.TempDir()) {
		return true
	}
	switch cleaned {
	case "/", "/tmp", "/var/tmp", "/run", "/var/run":
		return true
	default:
		return false
	}
}

func configureSocketPermissions(socketPath string, mode os.FileMode, gid int, applyGID bool) error {
	socketDir := filepath.Dir(socketPath)
	if applyGID {
		if !isSharedSystemDir(socketDir) {
			if err := os.Chown(socketDir, -1, gid); err != nil {
				return fmt.Errorf("设置 Socket 目录属组：%w", err)
			}
			if err := os.Chmod(socketDir, 0o750); err != nil {
				return fmt.Errorf("设置 Socket 目录权限：%w", err)
			}
		}
		if err := os.Chown(socketPath, -1, gid); err != nil {
			return fmt.Errorf("设置 Socket 属组：%w", err)
		}
	}
	if err := os.Chmod(socketPath, mode); err != nil {
		return fmt.Errorf("设置 Socket 权限：%w", err)
	}
	return nil
}

func envDuration(key string, fallback time.Duration) time.Duration {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(value)
	if err != nil || parsed <= 0 {
		log.Fatalf("%s 必须是正数时长", key)
	}
	return parsed
}

func envBool(key string, fallback bool) bool {
	value := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	if value == "" {
		return fallback
	}
	if value == "true" || value == "1" || value == "yes" {
		return true
	}
	if value == "false" || value == "0" || value == "no" {
		return false
	}
	log.Fatalf("%s 必须是 true 或 false", key)
	return fallback
}
