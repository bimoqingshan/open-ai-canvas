package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"time"
)

const runDirectoryMarker = ".yingce-run.json"

var runDirectoryName = regexp.MustCompile(`^run-[A-Za-z0-9]+$`)
var activeRunDirectories sync.Map
var startedRunSweeps sync.Map
var runSweepMu sync.Mutex
var runtimeInstanceID = newRuntimeInstanceID()

func newRuntimeInstanceID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return hex.EncodeToString(buf)
}

type runDirectoryOwner struct {
	Version    int    `json:"version"`
	InstanceID string `json:"instanceId,omitempty"`
	ParentPID  int    `json:"parentPID"`
	ChildPID   int    `json:"childPID"`
	CreatedAt  int64  `json:"createdAt"`
}

type runDirectory struct {
	path  string
	owner runDirectoryOwner
}

func ensureRunDirectorySweeper(root string) {
	sweeperCtx, cancel := context.WithCancel(context.Background())
	if _, loaded := startedRunSweeps.LoadOrStore(root, cancel); loaded {
		cancel()
		return
	}
	go func() {
		defer cancel()
		trySweepRunDirectories(root, time.Now())
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-sweeperCtx.Done():
				return
			case now := <-ticker.C:
				trySweepRunDirectories(root, now)
			}
		}
	}()
}

// StopRunDirectorySweepers stops active orphan run-directory sweepers on shutdown.
func StopRunDirectorySweepers() {
	startedRunSweeps.Range(func(key, value any) bool {
		if cancel, ok := value.(context.CancelFunc); ok {
			cancel()
		}
		startedRunSweeps.Delete(key)
		return true
	})
}

func trySweepRunDirectories(root string, now time.Time) {
	if !runSweepMu.TryLock() {
		return
	}
	defer runSweepMu.Unlock()
	if err := sweepRunDirectoriesLocked(root, now); err != nil {
		slog.Warn("Agent orphan cleanup failed", "error", err)
	}
}

func createRunDirectory() (*runDirectory, error) {
	root := os.Getenv("YINGCE_AGENT_TEMP_DIR")
	if root == "" {
		root = filepath.Join(os.TempDir(), "yingce-agent-runs")
	}
	if !filepath.IsAbs(root) {
		return nil, errors.New("YINGCE_AGENT_TEMP_DIR must be absolute")
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 || !directoryOwnedByCurrentUser(info) {
		return nil, errors.New("agent temporary root must be a private directory owned by the service")
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	ensureRunDirectorySweeper(root)
	path, err := os.MkdirTemp(root, "run-")
	if err != nil {
		return nil, err
	}
	activeRunDirectories.Store(path, struct{}{})
	directory := &runDirectory{path: path, owner: runDirectoryOwner{Version: 1, InstanceID: runtimeInstanceID, ParentPID: os.Getpid(), CreatedAt: time.Now().UnixMilli()}}
	if err := directory.writeOwner(); err != nil {
		activeRunDirectories.Delete(path)
		_ = os.RemoveAll(path)
		return nil, err
	}
	return directory, nil
}

func (d *runDirectory) writeOwner() error {
	value, err := json.Marshal(d.owner)
	if err != nil {
		return err
	}
	temporary := filepath.Join(d.path, runDirectoryMarker+".tmp")
	file, err := os.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(value)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	return os.Rename(temporary, filepath.Join(d.path, runDirectoryMarker))
}

func (d *runDirectory) childStarted(pid int) error {
	d.owner.ChildPID = pid
	return d.writeOwner()
}

func (d *runDirectory) cleanup() {
	if err := removeRunTree(d.path); err != nil {
		slog.Error("Agent run directory cleanup failed", "error", err)
	}
	activeRunDirectories.Delete(d.path)
}

func sweepRunDirectories(root string, now time.Time) error {
	runSweepMu.Lock()
	defer runSweepMu.Unlock()
	return sweepRunDirectoriesLocked(root, now)
}

func sweepRunDirectoriesLocked(root string, now time.Time) error {
	// macOS 的 /var 等祖先可能是别名；活跃登记与扫描必须使用同一规范路径。
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	root = canonicalRoot
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	ttl := 24 * time.Hour
	if seconds, err := strconv.Atoi(os.Getenv("YINGCE_AGENT_ORPHAN_TTL_SECONDS")); err == nil && seconds >= 1 && seconds <= 604800 {
		ttl = time.Duration(seconds) * time.Second
	}
	for _, entry := range entries {
		if !runDirectoryName.MatchString(entry.Name()) || !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		path := filepath.Join(root, entry.Name())
		if _, active := activeRunDirectories.Load(path); active {
			continue
		}
		if err := removeOrphanRunDirectory(path, now, ttl); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("Agent orphan directory retained after cleanup failure", "error", err)
		}
	}
	return nil
}

func removeOrphanRunDirectory(path string, now time.Time, ttl time.Duration) error {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !directoryOwnedByCurrentUser(info) {
		return err
	}
	markerPath := filepath.Join(path, runDirectoryMarker)
	markerInfo, err := os.Lstat(markerPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && now.Sub(info.ModTime()) >= ttl {
			return removeDirectoryIfInactive(path)
		}
		return err
	}
	if !markerInfo.Mode().IsRegular() || markerInfo.Mode().Perm()&0o077 != 0 || markerInfo.Size() > 1024 {
		if now.Sub(info.ModTime()) >= ttl {
			return removeDirectoryIfInactive(path)
		}
		return nil
	}
	raw, err := os.ReadFile(markerPath)
	if err != nil {
		return err
	}
	owner, ok := parseRunDirectoryOwner(raw)
	if !ok {
		// 残缺或损坏标记超过 TTL 后兜底回收，避免崩溃残留目录长期占用临时空间。
		if now.Sub(info.ModTime()) >= ttl {
			return removeDirectoryIfInactive(path)
		}
		return nil
	}
	if !orphanOwnerReadyForRemoval(owner, now, ttl) {
		return nil
	}
	return removeDirectoryIfInactive(path)
}

func parseRunDirectoryOwner(raw []byte) (runDirectoryOwner, bool) {
	var owner runDirectoryOwner
	if json.Unmarshal(raw, &owner) != nil || owner.Version != 1 || owner.CreatedAt <= 0 {
		return runDirectoryOwner{}, false
	}
	return owner, true
}

func orphanOwnerReadyForRemoval(owner runDirectoryOwner, now time.Time, ttl time.Duration) bool {
	fromPreviousInstance := owner.InstanceID != "" && owner.InstanceID != runtimeInstanceID
	sameInstanceInactive := owner.InstanceID != "" && owner.InstanceID == runtimeInstanceID
	age := now.Sub(time.UnixMilli(owner.CreatedAt))
	if !fromPreviousInstance && !sameInstanceInactive && age < ttl {
		return false
	}
	if age >= max(ttl, 2*maxAgentRunDuration()) {
		return true
	}
	if owner.ParentPID != os.Getpid() && runtimeProcessAlive(owner.ParentPID) {
		return false
	}
	return owner.ChildPID == 0 || !runtimeProcessAlive(owner.ChildPID)
}

func removeDirectoryIfInactive(path string) error {
	if _, active := activeRunDirectories.Load(path); active {
		return nil
	}
	if err := removeRunTree(path); err != nil {
		return fmt.Errorf("remove orphan runtime directory: %w", err)
	}
	return nil
}

func removeRunTree(path string) error {
	err := os.RemoveAll(path)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if errors.Is(err, os.ErrPermission) {
		_ = filepath.WalkDir(path, func(entry string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			if d.IsDir() {
				_ = os.Chmod(entry, 0o700)
			} else {
				_ = os.Chmod(entry, 0o600)
			}
			return nil
		})
		if retryErr := os.RemoveAll(path); retryErr == nil || errors.Is(retryErr, os.ErrNotExist) {
			return nil
		} else {
			return retryErr
		}
	}
	return err
}
