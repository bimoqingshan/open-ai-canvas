package runtime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRunParentRemovesDirectoryAfterExitCancellationAndKill(t *testing.T) {
	for _, mode := range []string{"normal", "cancel", "kill"} {
		t.Run(mode, func(t *testing.T) {
			script := `
import { writeFileSync } from "node:fs";
import { join } from "node:path";
for await (const chunk of process.stdin) {}
writeFileSync(join(process.env.YINGCE_AGENT_RUN_DIR, "ready"), "private session");
`
			if mode == "normal" {
				script += `process.stdout.write('{"event":"settled"}\n');`
			} else {
				script += `setInterval(() => {}, 1000);`
			}
			fakeRuntime(t, script)
			root := os.Getenv("YINGCE_AGENT_TEMP_DIR")
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			finished := make(chan struct{})
			result := make(chan error, 1)
			go func() {
				defer close(finished)
				result <- Run(ctx, ProcessRequest{Model: map[string]any{"id": "m"}}, noopBridge())
			}()
			t.Cleanup(func() { cancel(); <-finished })
			if mode != "normal" {
				var directory string
				deadline := time.Now().Add(5 * time.Second)
				for time.Now().Before(deadline) {
					entries, _ := os.ReadDir(root)
					for _, entry := range entries {
						candidate := filepath.Join(root, entry.Name())
						if _, err := os.Stat(filepath.Join(candidate, "ready")); err == nil {
							directory = candidate
						}
					}
					if directory != "" {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				if directory == "" {
					t.Fatal("runtime never became ready")
				}
				if mode == "cancel" {
					cancel()
				} else {
					raw, err := os.ReadFile(runMarkerPath(directory))
					if err != nil {
						t.Fatal(err)
					}
					var owner runDirectoryOwner
					if err := json.Unmarshal(raw, &owner); err != nil {
						t.Fatal(err)
					}
					process, err := os.FindProcess(owner.ChildPID)
					if err != nil {
						t.Fatal(err)
					}
					if err := process.Kill(); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := <-result; (err == nil) != (mode == "normal") {
				t.Fatalf("mode %s runtime result: %v", mode, err)
			}
			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatalf("read runtime root after %s: %v", mode, err)
			}
			for _, entry := range entries {
				if entry.Name() == ".meta" {
					metaEntries, metaErr := os.ReadDir(filepath.Join(root, ".meta"))
					if metaErr != nil || len(metaEntries) != 0 {
						t.Fatalf("parent left marker files in .meta after %s: %v %v", mode, metaEntries, metaErr)
					}
					continue
				}
				t.Fatalf("parent left runtime files after %s: %v", mode, entries)
			}
		})
	}
}

func TestOrphanCleanupPreservesActiveOwnersAndSymlinks(t *testing.T) {
	root := filepath.Join(t.TempDir(), "runs")
	t.Setenv("YINGCE_AGENT_TEMP_DIR", root)
	directory, err := createRunDirectory()
	if err != nil {
		t.Fatal(err)
	}
	defer directory.cleanup()
	old := time.Now().Add(-48 * time.Hour).UnixMilli()
	fresh := time.Now().Add(-5 * time.Minute).UnixMilli()
	writeOwner := func(path string, owner runDirectoryOwner) {
		t.Helper()
		raw, err := json.Marshal(owner)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, runDirectoryMarker), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	makeDirectory := func(name string, childPID int, createdAt int64) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		writeOwner(path, runDirectoryOwner{Version: 1, ParentPID: os.Getpid(), ChildPID: childPID, CreatedAt: createdAt})
		return path
	}
	orphan := makeDirectory("run-orphan", 0, old)
	stalePIDReuse := makeDirectory("run-stalepidreuse", os.Getpid(), old)
	liveChild := makeDirectory("run-live", os.Getpid(), fresh)
	writeOwner(directory.path, runDirectoryOwner{Version: 1, ParentPID: os.Getpid(), CreatedAt: old})
	unknown := filepath.Join(root, "run-unknown")
	if err := os.Mkdir(unknown, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	writeOwner(outside, runDirectoryOwner{Version: 1, ParentPID: os.Getpid(), CreatedAt: old})
	if err := os.Symlink(outside, filepath.Join(root, "run-symlink")); err != nil {
		t.Fatal(err)
	}
	if err := sweepRunDirectories(root, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, removed := range []string{orphan, stalePIDReuse} {
		if _, err := os.Stat(removed); !os.IsNotExist(err) {
			t.Fatalf("stale directory was retained (%s): %v", removed, err)
		}
	}
	for _, path := range []string{directory.path, liveChild, unknown, outside} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("protected directory was removed: %s %v", path, err)
		}
	}
}

func TestOrphanMetaMarkerCleanup(t *testing.T) {
	root := filepath.Join(t.TempDir(), "runs")
	t.Setenv("YINGCE_AGENT_TEMP_DIR", root)
	active, err := createRunDirectory()
	if err != nil {
		t.Fatal(err)
	}
	metaDir := filepath.Join(filepath.Dir(active.path), ".meta")
	activeMarker := runMarkerPath(active.path)
	activeTmp := activeMarker + ".tmp"
	if err := os.WriteFile(activeTmp, []byte(`{"partial":true}`), 0o600); err != nil {
		t.Fatal(err)
	}

	orphanJSON := filepath.Join(metaDir, "run-orphanjson.json")
	orphanTmp := filepath.Join(metaDir, "run-orphantmp.json.tmp")
	if err := os.WriteFile(orphanJSON, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orphanTmp, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}

	liveOwner, err := json.Marshal(runDirectoryOwner{
		Version:   1,
		ParentPID: os.Getpid(),
		ChildPID:  os.Getpid(),
		CreatedAt: time.Now().UnixMilli(),
	})
	if err != nil {
		t.Fatal(err)
	}

	liveFreshDir := filepath.Join(filepath.Dir(active.path), "run-livefresh")
	if err := os.Mkdir(liveFreshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	liveFreshMarker := filepath.Join(metaDir, "run-livefresh.json")
	liveFreshTmp := liveFreshMarker + ".tmp"
	if err := os.WriteFile(liveFreshMarker, liveOwner, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(liveFreshTmp, []byte(`{"writing":true}`), 0o600); err != nil {
		t.Fatal(err)
	}

	liveStaleDir := filepath.Join(filepath.Dir(active.path), "run-livestale")
	if err := os.Mkdir(liveStaleDir, 0o700); err != nil {
		t.Fatal(err)
	}
	liveStaleMarker := filepath.Join(metaDir, "run-livestale.json")
	liveStaleTmp := liveStaleMarker + ".tmp"
	if err := os.WriteFile(liveStaleMarker, liveOwner, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(liveStaleTmp, []byte(`{"stale":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(liveStaleTmp, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	outsideFile := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outsideFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkMeta := filepath.Join(metaDir, "run-symlinked.json")
	if err := os.Symlink(outsideFile, symlinkMeta); err != nil {
		t.Fatal(err)
	}

	if err := sweepRunDirectories(root, time.Now()); err != nil {
		t.Fatal(err)
	}

	for _, removed := range []string{orphanJSON, orphanTmp, liveStaleTmp} {
		if _, err := os.Lstat(removed); !os.IsNotExist(err) {
			t.Fatalf("expected orphan metadata file to be removed (%s): %v", removed, err)
		}
	}
	for _, kept := range []string{activeMarker, activeTmp, liveFreshMarker, liveFreshTmp, liveStaleMarker, symlinkMeta, outsideFile} {
		if _, err := os.Lstat(kept); err != nil {
			t.Fatalf("expected protected metadata file to remain (%s): %v", kept, err)
		}
	}

	active.cleanup()
	for _, cleaned := range []string{activeMarker, activeTmp} {
		if _, err := os.Lstat(cleaned); !os.IsNotExist(err) {
			t.Fatalf("expected cleanup() to remove %s: %v", cleaned, err)
		}
	}
}
