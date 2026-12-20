package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
var runMetaFileName = regexp.MustCompile(`^(run-[A-Za-z0-9]+)\.json(\.tmp)?$`)

const orphanMetaTmpGrace = time.Minute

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
		_ = os.Remove(runMarkerPath(path))
		_ = os.Remove(runMarkerPath(path) + ".tmp")
		_ = os.RemoveAll(path)
		return nil, err
	}
	return directory, nil
}

func runMarkerPath(runPath string) string {
	return filepath.Join(filepath.Dir(runPath), ".meta", filepath.Base(runPath)+".json")
}

func (d *runDirectory) writeOwner() error {
	value, err := json.Marshal(d.owner)
	if err != nil {
		return err
	}
	markerPath := runMarkerPath(d.path)
	if err := os.MkdirAll(filepath.Dir(markerPath), 0o700); err != nil {
		return err
	}
	temporary := markerPath + ".tmp"
	file, err := os.OpenFile(temporary, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(value)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	if err := os.Rename(temporary, markerPath); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return nil
}

func (d *runDirectory) childStarted(pid int) error {
	d.owner.ChildPID = pid
	return d.writeOwner()
}

func (d *runDirectory) cleanup() {
	markerPath := runMarkerPath(d.path)
	_ = os.Remove(markerPath + ".tmp")
	if err := removeRunTree(d.path); err != nil {
		slog.Error("Agent run directory cleanup failed", "error", err)
	} else {
		_ = os.Remove(markerPath)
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
	sweepOrphanMetaMarkers(root, now)
	return nil
}

func sweepOrphanMetaMarkers(root string, now time.Time) {
	metaDir := filepath.Join(root, ".meta")
	entries, err := os.ReadDir(metaDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("Agent orphan metadata scan failed", "error", err)
		}
		return
	}
	for _, entry := range entries {
		matches := runMetaFileName.FindStringSubmatch(entry.Name())
		if matches == nil || entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		runName := matches[1]
		isTmp := matches[2] != ""
		runPath := filepath.Join(root, runName)
		if _, active := activeRunDirectories.Load(runPath); active {
			continue
		}
		metaPath := filepath.Join(metaDir, entry.Name())
		metaInfo, err := os.Lstat(metaPath)
		if err != nil || !metaInfo.Mode().IsRegular() || metaInfo.Mode()&os.ModeSymlink != 0 || !directoryOwnedByCurrentUser(metaInfo) {
			continue
		}
		runExists := true
		if _, statErr := os.Lstat(runPath); statErr != nil {
			if !errors.Is(statErr, os.ErrNotExist) {
				continue
			}
			runExists = false
		}
		if runExists {
			if !isTmp || now.Sub(metaInfo.ModTime()) < orphanMetaTmpGrace {
				continue
			}
		}
		if _, active := activeRunDirectories.Load(runPath); active {
			continue
		}
		if err := os.Remove(metaPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("Agent orphan metadata file retained after cleanup failure", "error", err)
		}
	}
}

func readOrphanMarker(path, markerPath string) (runDirectoryOwner, bool, bool, error) {
	file, err := openMarkerNoFollow(markerPath)
	if err != nil && errors.Is(err, os.ErrNotExist) {
		// Legacy fallback for run dirs created before .meta/ marker isolation.
		file, err = openMarkerNoFollow(filepath.Join(path, runDirectoryMarker))
	}
	if err != nil {
		return runDirectoryOwner{}, false, errors.Is(err, os.ErrNotExist), err
	}
	defer file.Close()
	markerInfo, err := file.Stat()
	if err != nil {
		return runDirectoryOwner{}, false, false, err
	}
	if !markerInfo.Mode().IsRegular() || markerInfo.Mode().Perm()&0o077 != 0 || markerInfo.Size() > 1024 {
		return runDirectoryOwner{}, false, true, nil
	}
	raw, err := io.ReadAll(io.LimitReader(file, 1025))
	if err != nil {
		return runDirectoryOwner{}, false, false, err
	}
	if len(raw) > 1024 {
		return runDirectoryOwner{}, false, true, nil
	}
	owner, ok := parseRunDirectoryOwner(raw)
	if !ok {
		return runDirectoryOwner{}, false, true, nil
	}
	return owner, true, false, nil
}

func removeOrphanRunDirectory(path string, now time.Time, ttl time.Duration) error {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !directoryOwnedByCurrentUser(info) {
		return err
	}
	markerPath := runMarkerPath(path)
	cleanupMeta := func() {
		_ = os.Remove(markerPath)
		_ = os.Remove(markerPath + ".tmp")
	}
	removeAndClean := func() error {
		if err := removeDirectoryIfInactive(path); err != nil {
			return err
		}
		cleanupMeta()
		return nil
	}
	owner, valid, allowTTLReclaim, err := readOrphanMarker(path, markerPath)
	if err != nil {
		if allowTTLReclaim && now.Sub(info.ModTime()) >= ttl {
			return removeAndClean()
		}
		return err
	}
	if !valid {
		if allowTTLReclaim && now.Sub(info.ModTime()) >= ttl {
			return removeAndClean()
		}
		return nil
	}
	if owner.CreatedAt > now.UnixMilli()+60_000 {
		owner.CreatedAt = info.ModTime().UnixMilli()
	}
	if !orphanOwnerReadyForRemoval(owner, now, ttl) {
		return nil
	}
	return removeAndClean()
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
