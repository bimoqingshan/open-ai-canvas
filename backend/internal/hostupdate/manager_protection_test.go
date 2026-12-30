package hostupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCheckPreservesManualInterventionLog(t *testing.T) {
	m := sourceManager(t)
	m.state.Operation = Operation{Phase: PhaseManualIntervention, Error: "update failed", RollbackError: "rollback failed"}
	m.httpClient.Transport = sourceTransport(func(*http.Request) (*http.Response, error) {
		return sourceResponse(200, `[{"tag_name":"v2.0.0"}]`), nil
	})
	status, err := m.Check(context.Background())
	if err != nil || !status.UpdateAvailable || !slices.ContainsFunc(status.Operation.Logs, func(entry LogEntry) bool {
		return entry.Phase == PhaseManualIntervention && strings.Contains(entry.Message, "update failed") && strings.Contains(entry.Message, "rollback failed")
	}) {
		t.Fatalf("version check lost failure details: %+v, %v", status.Operation, err)
	}
}

func TestRollbackRequiresPersistedState(t *testing.T) {
	m := sourceManager(t)
	old := Backup{ID: "old", Version: "v0.9.0"}
	if err := m.recordBackupForRollback(old); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.envPath(), []byte("CANVAS_IMAGE_TAG=2.0.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 只阻止 state.json 原子改名，模拟两份新配置都已写入后状态保存失败。
	if err := os.Remove(m.statePath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(m.statePath(), 0o700); err != nil {
		t.Fatal(err)
	}
	next := Backup{ID: "new", Version: "v2.0.0"}
	if err := m.recordBackupForRollback(next); err == nil {
		t.Fatal("allowed migration without a persisted backup record")
	}
	if m.state.LastBackup == nil || m.state.LastBackup.ID != old.ID || m.state.RollbackVersion != old.Version {
		t.Fatal("previous backup record was lost")
	}
	_, env := m.rollbackConfigPaths(m.state.AlternateConfig)
	if data, err := os.ReadFile(env); err != nil || string(data) != "CANVAS_IMAGE_TAG=1.0.0\n" {
		t.Fatalf("new deployment settings overwrote old rollback configuration: %v", err)
	}
	m.state.Operation = Operation{Phase: PhaseManualIntervention, Error: "original failure"}
	status, err := m.StartRollback("test")
	if err == nil || !strings.Contains(err.Error(), "保存回退任务") || status.Operation.Phase != PhaseManualIntervention || status.Operation.Error != "original failure" {
		t.Fatalf("failed save changed rollback state: %+v, %v", status.Operation, err)
	}
	if err := os.Remove(m.statePath()); err != nil {
		t.Fatal(err)
	}
	if err := m.recordBackupForRollback(next); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewManager(m.config)
	if err != nil || restarted.state.LastBackup == nil || restarted.state.LastBackup.ID != next.ID {
		t.Fatalf("missing new backup record after restart: %v", err)
	}
	_, env = restarted.rollbackConfigPaths(restarted.state.AlternateConfig)
	if data, err := os.ReadFile(env); err != nil || string(data) != "CANVAS_IMAGE_TAG=2.0.0\n" {
		t.Fatalf("rollback configuration does not match the new backup: %v", err)
	}
}

func TestCreateBackupDoesNotPublishInvalidArchive(t *testing.T) {
	m := sourceManager(t)
	m.runner = sourceRunner(func(context.Context, string, []string, []string, io.Writer, io.Writer) error { return nil })
	if _, err := m.createBackup("v1.0.0"); err == nil || !strings.Contains(err.Error(), "缺少有效文件") {
		t.Fatalf("empty backup result: %v", err)
	}
	files, err := os.ReadDir(m.config.BackupDir)
	if err != nil || len(files) != 0 {
		t.Fatalf("invalid archive left behind: %v, %v", files, err)
	}
}

func TestCreateBackupRejectsInvalidDumpBeforeMigration(t *testing.T) {
	for _, tc := range []struct{ name, dump, want string }{
		{"truncated", "PG", "过小"},
		{"wrong-header", "not a custom archive", "自定义格式"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := sourceManager(t)
			m.runner = sourceRunner(func(_ context.Context, _ string, args, _ []string, out, _ io.Writer) error {
				data := "backend data"
				if slices.Contains(args, "pg_dump") {
					data = tc.dump
				}
				_, err := io.WriteString(out, data)
				return err
			})
			if _, err := m.createBackup("v1.0.0"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("invalid dump must be rejected before migration: %v", err)
			}
		})
	}
}

func TestRestoreDatabaseChecksDumpBeforeDrop(t *testing.T) {
	m := sourceManager(t)
	m.runner = &recordingRunner{}
	backup, err := m.createBackup("v1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(backup.Path)
	if err != nil {
		t.Fatal(err)
	}
	offset := bytes.Index(data, []byte(rollbackFixtureDump))
	if offset < 0 {
		t.Fatal("dump not found in fixture")
	}
	data[offset+len(rollbackFixtureDump)-1] ^= 1
	if err := os.WriteFile(backup.Path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	backup.Checksum = fmt.Sprintf("sha256:%x", sha256.Sum256(data))
	runner := &recordingRunner{}
	m.runner = runner
	if err := m.restoreDatabase(backup); err == nil || !strings.Contains(err.Error(), "无法完整读取") || len(runner.calls) != 0 {
		t.Fatalf("invalid dump reached database commands: calls=%v, err=%v", runner.calls, err)
	}
}

func TestFinishUpdateProtectsUpdaterBinary(t *testing.T) {
	for _, scenario := range []string{"snapshot-failure", "schedule-failure", "scheduled"} {
		t.Run(scenario, func(t *testing.T) {
			m := sourceManager(t)
			m.state.Operation.Phase = PhaseVerifying
			m.config.BinaryPath = filepath.Join(m.config.InstallDir, "updater")
			m.config.ServiceName = "test-updater.service"
			next := filepath.Join(m.config.InstallDir, "updater.next")
			for path, content := range map[string]string{m.config.BinaryPath: "old", next: "new"} {
				if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			previous := filepath.Join(m.config.StateDir, "host-updater.previous")
			if scenario == "snapshot-failure" {
				if err := os.Mkdir(previous, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			called := false
			m.runner = sourceRunner(func(_ context.Context, name string, args, _ []string, _, _ io.Writer) error {
				called = true
				if name != "systemd-run" || !slices.Contains(args, "--on-active=1s") || !strings.HasSuffix(strings.Join(args, " "), "systemctl restart "+m.config.ServiceName) {
					t.Fatalf("unexpected restart command: %s %v", name, args)
				}
				if scenario == "schedule-failure" {
					return errors.New("scheduler unavailable")
				}
				return nil
			})
			m.finishUpdate("v2.0.0", next)
			if called != (scenario != "snapshot-failure") {
				t.Fatalf("restart called=%v", called)
			}
			reloaded, err := NewManager(m.config)
			if err != nil {
				t.Fatal(err)
			}
			op := reloaded.Snapshot().Operation
			data, err := os.ReadFile(m.config.BinaryPath)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "scheduled" {
				if _, err := m.StartRollback("test"); !errors.Is(err, ErrDraining) || op.Phase != PhaseSucceeded || string(data) != "new" {
					t.Fatalf("scheduled restart: op=%+v, binary=%q, err=%v", op, data, err)
				}
				return
			}
			if m.draining || op.Phase != PhaseManualIntervention || op.Error == "" || string(data) != "old" {
				t.Fatalf("failed self-update: draining=%v, op=%+v, binary=%q", m.draining, op, data)
			}
			if scenario == "schedule-failure" && !strings.Contains(op.Error, "scheduler unavailable") {
				t.Fatalf("restart error was lost: %s", op.Error)
			}
		})
	}
}

func TestCheckHealthRejectsMalformedURL(t *testing.T) {
	if err := sourceManager(t).checkHealthOnce("http://[", "v1.0.0"); err == nil || !strings.Contains(err.Error(), "构造健康检查请求") {
		t.Fatalf("malformed URL result: %v", err)
	}
}
