package handler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"yingce/backend/internal/model"
	"yingce/backend/internal/service"
)

// 分片上传会话：把“导入本地媒体 / 社区作品视频”拆成 开始→上传→合并 三段。
// 对象存储支持浏览器直传时优先签发直传地址（direct-s3），客户端直接向对象存储上传分片，
// 避免大文件经服务端二次跨洋中转；不支持或降级时回落到服务端分片落盘（server-chunks）。
// 收片前在数据库预留日额度和存储容量，社区作品视频另有独立单文件、日次数和日总量防刷限制。
const (
	chunkUploadChunkSize                = 8 << 20
	chunkUploadSlackBytes               = 64 << 10 // MaxBytesReader 允许的超片余量
	chunkUploadTTL                      = 90 * time.Minute
	chunkUploadMaxPerUser               = 32
	chunkUploadMaxConcurrentPutsPerUser = 8
	chunkUploadBodyCapJSON              = 16 << 10
	chunkUploadCompleteBodyCapJSON      = 1 << 20
	chunkUploadModeServerChunks         = "server-chunks"
	chunkUploadModeDirectS3             = "direct-s3"
	communityWorkUploadBurstPerMin      = 3
)

type chunkedUploadSession struct {
	mu               sync.Mutex
	closed           bool
	completing       bool
	deleting         bool
	aborted          bool
	cleanupOnce      sync.Once
	cancelComplete   context.CancelFunc
	shared           bool
	release          func() error
	abortRemote      func() error
	ID               string
	UserID           string
	Mode             string
	Purpose          string
	CanvasProjectID  string
	FileName         string
	Kind             string
	MimeType         string
	Size             int64
	Width            int
	Height           int
	DurationMs       int64
	IdempotencyKey   string
	ChunkCount       int
	Dir              string
	StorageSettingID string
	Provider         string
	Endpoint         string
	Bucket           string
	ObjectKey        string
	DirectMultipart  bool
	S3UploadID       string
	CreatedAt        time.Time
}

type persistedChunkUploadSession struct {
	ID              string    `json:"id"`
	UserID          string    `json:"userId"`
	Mode            string    `json:"mode"`
	Purpose         string    `json:"purpose"`
	CanvasProjectID string    `json:"canvasProjectId,omitempty"`
	FileName        string    `json:"fileName"`
	Kind            string    `json:"kind"`
	MimeType        string    `json:"mimeType"`
	Size            int64     `json:"size"`
	Width           int       `json:"width"`
	Height          int       `json:"height"`
	DurationMs      int64     `json:"durationMs"`
	IdempotencyKey  string    `json:"idempotencyKey,omitempty"`
	ChunkCount      int       `json:"chunkCount"`
	CreatedAt       time.Time `json:"createdAt"`
}

var chunkUploadPutInFlight = struct {
	sync.Mutex
	m map[string]int
}{m: map[string]int{}}

func acquireChunkPutSlot(ownerKey string) (func(), bool) {
	chunkUploadPutInFlight.Lock()
	if chunkUploadPutInFlight.m[ownerKey] >= chunkUploadMaxConcurrentPutsPerUser {
		chunkUploadPutInFlight.Unlock()
		return nil, false
	}
	chunkUploadPutInFlight.m[ownerKey]++
	chunkUploadPutInFlight.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			chunkUploadPutInFlight.Lock()
			if next := chunkUploadPutInFlight.m[ownerKey] - 1; next <= 0 {
				delete(chunkUploadPutInFlight.m, ownerKey)
			} else {
				chunkUploadPutInFlight.m[ownerKey] = next
			}
			chunkUploadPutInFlight.Unlock()
		})
	}, true
}

func isValidChunkUploadSessionID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func chunkUploadSharedRoot(svc *service.Service) string {
	if svc == nil {
		return ""
	}
	dataDir := strings.TrimSpace(svc.DataDir())
	if dataDir == "" {
		return ""
	}
	return filepath.Join(dataDir, "chunk-uploads")
}

func writeChunkUploadSessionMetadata(sess *chunkedUploadSession) error {
	if sess == nil || sess.Dir == "" {
		return errors.New("upload session directory is empty")
	}
	meta := persistedChunkUploadSession{
		ID:              sess.ID,
		UserID:          sess.UserID,
		Mode:            sess.Mode,
		Purpose:         sess.Purpose,
		CanvasProjectID: sess.CanvasProjectID,
		FileName:        sess.FileName,
		Kind:            sess.Kind,
		MimeType:        sess.MimeType,
		Size:            sess.Size,
		Width:           sess.Width,
		Height:          sess.Height,
		DurationMs:      sess.DurationMs,
		IdempotencyKey:  sess.IdempotencyKey,
		ChunkCount:      sess.ChunkCount,
		CreatedAt:       sess.CreatedAt,
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	tmpPath := filepath.Join(sess.Dir, fmt.Sprintf("session.json.%d.tmp", time.Now().UnixNano()))
	if err := os.WriteFile(tmpPath, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmpPath, filepath.Join(sess.Dir, "session.json"))
}

func loadPersistedChunkUploadSession(svc *service.Service, id string, expectedOwnerKey string) *chunkedUploadSession {
	if !isValidChunkUploadSessionID(id) {
		return nil
	}
	root := chunkUploadSharedRoot(svc)
	if root == "" {
		return nil
	}
	sessionDir := filepath.Join(root, id)
	raw, err := os.ReadFile(filepath.Join(sessionDir, "session.json"))
	if err != nil {
		return nil
	}
	var meta persistedChunkUploadSession
	if err := json.Unmarshal(raw, &meta); err != nil || meta.ID != id || meta.UserID == "" || meta.Size <= 0 || meta.ChunkCount <= 0 {
		return nil
	}
	if expectedOwnerKey != "" && meta.UserID != expectedOwnerKey {
		return nil
	}
	if time.Since(meta.CreatedAt) > chunkUploadTTL {
		if svc != nil {
			lockCtx, cancelLock := context.WithTimeout(context.Background(), 150*time.Millisecond)
			unlock, err := svc.AcquireChunkUploadCompleteLock(lockCtx, id)
			cancelLock()
			if err != nil {
				return nil
			}
			defer unlock()
			_ = svc.ReleaseChunkUploadSession(meta.UserID, meta.ID)
		}
		_ = os.RemoveAll(sessionDir)
		return nil
	}
	return &chunkedUploadSession{
		ID:     meta.ID,
		shared: true,
		release: func() error {
			if svc == nil {
				return nil
			}
			return svc.ReleaseChunkUploadSession(meta.UserID, meta.ID)
		},
		UserID:          meta.UserID,
		Mode:            meta.Mode,
		Purpose:         meta.Purpose,
		CanvasProjectID: meta.CanvasProjectID,
		FileName:        meta.FileName,
		Kind:            meta.Kind,
		MimeType:        meta.MimeType,
		Size:            meta.Size,
		Width:           meta.Width,
		Height:          meta.Height,
		DurationMs:      meta.DurationMs,
		IdempotencyKey:  meta.IdempotencyKey,
		ChunkCount:      meta.ChunkCount,
		Dir:             sessionDir,
		CreatedAt:       meta.CreatedAt,
	}
}

var chunkUploadSessions = struct {
	sync.Mutex
	m map[string]*chunkedUploadSession
}{m: make(map[string]*chunkedUploadSession)}

type chunkSessionReaper struct {
	stopCh chan struct{}
	wg     sync.WaitGroup
}

var chunkSessionLifecycle = struct {
	mu       sync.Mutex
	active   *chunkSessionReaper
	services []*service.Service
}{}

func registerChunkSessionService(svc *service.Service) {
	if svc == nil || svc.DataDir() == "" {
		return
	}
	chunkSessionLifecycle.mu.Lock()
	defer chunkSessionLifecycle.mu.Unlock()
	for _, existing := range chunkSessionLifecycle.services {
		if existing == svc {
			return
		}
	}
	chunkSessionLifecycle.services = append(chunkSessionLifecycle.services, svc)
}

func snapshotChunkSessionServices() []*service.Service {
	chunkSessionLifecycle.mu.Lock()
	defer chunkSessionLifecycle.mu.Unlock()
	out := make([]*service.Service, len(chunkSessionLifecycle.services))
	copy(out, chunkSessionLifecycle.services)
	return out
}

func ensureChunkSessionReaper(services ...*service.Service) {
	for _, svc := range services {
		registerChunkSessionService(svc)
	}
	chunkSessionLifecycle.mu.Lock()
	if chunkSessionLifecycle.active != nil {
		chunkSessionLifecycle.mu.Unlock()
		return
	}
	reaper := &chunkSessionReaper{stopCh: make(chan struct{})}
	reaper.wg.Add(1)
	chunkSessionLifecycle.active = reaper
	chunkSessionLifecycle.mu.Unlock()

	go func(r *chunkSessionReaper) {
		defer r.wg.Done()
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-r.stopCh:
				return
			case <-ticker.C:
				removeExpiredChunkSessions()
			}
		}
	}(reaper)
}

func runDetachedChunkCleanup(sess *chunkedUploadSession, abortRemote bool) {
	if sess == nil {
		return
	}
	chunkSessionLifecycle.mu.Lock()
	reaper := chunkSessionLifecycle.active
	if reaper == nil {
		chunkSessionLifecycle.mu.Unlock()
		cleanupDetachedChunkSession(sess, abortRemote)
		return
	}
	reaper.wg.Add(1)
	chunkSessionLifecycle.mu.Unlock()
	go func(r *chunkSessionReaper) {
		defer r.wg.Done()
		cleanupDetachedChunkSession(sess, abortRemote)
	}(reaper)
}

// ShutdownChunkUploadSessions stops the background chunk upload reaper, waits
// for any in-flight detached cleanups to finish, and removes local-only /tmp
// sessions while keeping shared dataDir sessions intact for other replicas.
func ShutdownChunkUploadSessions() {
	chunkSessionLifecycle.mu.Lock()
	reaper := chunkSessionLifecycle.active
	chunkSessionLifecycle.active = nil
	chunkSessionLifecycle.services = nil
	if reaper != nil {
		close(reaper.stopCh)
	}
	chunkSessionLifecycle.mu.Unlock()
	if reaper != nil {
		reaper.wg.Wait()
	}
	var localOnly []*chunkedUploadSession
	chunkUploadSessions.Lock()
	for id, sess := range chunkUploadSessions.m {
		if !sess.shared && sess.mu.TryLock() {
			sess.closed = true
			delete(chunkUploadSessions.m, id)
			sess.mu.Unlock()
			localOnly = append(localOnly, sess)
		}
	}
	chunkUploadSessions.Unlock()
	for _, sess := range localOnly {
		cleanupDetachedChunkSession(sess, false)
	}
}

func newUploadSessionID() string {
	raw := make([]byte, 12)
	if _, err := rand.Read(raw); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(raw)
}

func (s *chunkedUploadSession) chunkPath(index int) string {
	return filepath.Join(s.Dir, fmt.Sprintf("chunk-%d", index))
}

const maxCachedChunkFDs = 16

type chunkFDEntry struct {
	file    *os.File
	refs    int
	evicted bool
}

type chunkReader struct {
	mu      sync.Mutex
	ctx     context.Context
	session *chunkedUploadSession
	entries map[int]*chunkFDEntry
	order   []int
	closed  bool
}

func (r *chunkReader) acquireFile(index int) (*chunkFDEntry, error) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, os.ErrClosed
	}
	if r.entries == nil {
		r.entries = make(map[int]*chunkFDEntry)
	}
	if entry, ok := r.entries[index]; ok && !entry.evicted {
		entry.refs++
		for i, id := range r.order {
			if id == index {
				copy(r.order[i:], r.order[i+1:])
				r.order[len(r.order)-1] = index
				break
			}
		}
		r.mu.Unlock()
		return entry, nil
	}
	r.mu.Unlock()

	file, err := os.Open(r.session.chunkPath(index))
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		_ = file.Close()
		return nil, os.ErrClosed
	}
	if existing, ok := r.entries[index]; ok && !existing.evicted {
		existing.refs++
		r.mu.Unlock()
		_ = file.Close()
		return existing, nil
	}
	entry := &chunkFDEntry{file: file, refs: 1}
	r.entries[index] = entry
	r.order = append(r.order, index)
	var toClose []*os.File
	for len(r.order) > maxCachedChunkFDs {
		oldestID := r.order[0]
		r.order = r.order[1:]
		if oldest, ok := r.entries[oldestID]; ok {
			oldest.evicted = true
			delete(r.entries, oldestID)
			if oldest.refs == 0 && oldest.file != nil {
				toClose = append(toClose, oldest.file)
				oldest.file = nil
			}
		}
	}
	r.mu.Unlock()
	for _, f := range toClose {
		_ = f.Close()
	}
	return entry, nil
}

func (r *chunkReader) releaseFile(entry *chunkFDEntry) {
	if entry == nil {
		return
	}
	var closeMe *os.File
	r.mu.Lock()
	entry.refs--
	if entry.evicted && entry.refs == 0 && entry.file != nil {
		closeMe = entry.file
		entry.file = nil
	}
	r.mu.Unlock()
	if closeMe != nil {
		_ = closeMe.Close()
	}
}

func (r *chunkReader) close() {
	var toClose []*os.File
	r.mu.Lock()
	r.closed = true
	for id, entry := range r.entries {
		entry.evicted = true
		delete(r.entries, id)
		if entry.refs == 0 && entry.file != nil {
			toClose = append(toClose, entry.file)
			entry.file = nil
		}
	}
	r.order = nil
	r.mu.Unlock()
	for _, f := range toClose {
		_ = f.Close()
	}
}

func (r *chunkReader) ReadAt(p []byte, off int64) (int, error) {
	n := 0
	for len(p) > 0 {
		if err := r.ctx.Err(); err != nil {
			return n, err
		}
		if off >= r.session.Size {
			return n, io.EOF
		}
		index := int(off / chunkUploadChunkSize)
		entry, err := r.acquireFile(index)
		if err != nil {
			return n, err
		}
		start := off % chunkUploadChunkSize
		count := min(int64(len(p)), r.session.chunkSizeAt(index)-start)
		// os.File.ReadAt uses pread and is safe concurrently without holding r.mu.
		copied, err := entry.file.ReadAt(p[:count], start)
		r.releaseFile(entry)
		n += copied
		if err != nil {
			return n, err
		}
		off += int64(copied)
		p = p[copied:]
	}
	return n, nil
}

func (s *chunkedUploadSession) hasAllChunks() bool {
	for i := 0; i < s.ChunkCount; i++ {
		info, err := os.Stat(s.chunkPath(i))
		if err != nil || info.Size() != s.chunkSizeAt(i) {
			return false
		}
	}
	return true
}

// chunkSizeAt 返回第 index 片的期望字节数（末片按文件余量，其余固定 chunkSize）。
func (s *chunkedUploadSession) chunkSizeAt(index int) int64 {
	if index == s.ChunkCount-1 {
		rest := s.Size - int64(index)*chunkUploadChunkSize
		if rest < 0 {
			return 0
		}
		return rest
	}
	return chunkUploadChunkSize
}

func cleanupDetachedChunkSession(sess *chunkedUploadSession, abortRemote bool) {
	if sess == nil {
		return
	}
	sess.cleanupOnce.Do(func() {
		if abortRemote && sess.abortRemote != nil {
			if err := sess.abortRemote(); err != nil {
				log.Printf("abort direct upload session failed: %v", err)
			}
		}
		if sess.release != nil {
			if err := sess.release(); err != nil {
				log.Printf("release upload session failed: %v", err)
			}
		}
		if sess.Dir != "" {
			_ = os.RemoveAll(sess.Dir)
		}
	})
}

func removeExpiredChunkSessions() {
	now := time.Now()
	var expired []*chunkedUploadSession
	chunkUploadSessions.Lock()
	for id, sess := range chunkUploadSessions.m {
		if now.Sub(sess.CreatedAt) > chunkUploadTTL && sess.mu.TryLock() {
			if sess.completing {
				sess.mu.Unlock()
				continue
			}
			sess.closed = true
			delete(chunkUploadSessions.m, id)
			sess.mu.Unlock()
			expired = append(expired, sess)
		}
	}
	chunkUploadSessions.Unlock()
	// 在全局锁之外执行远程 S3 Abort 与 DB 释放，避免对象存储慢响应阻塞全站所有用户上传。
	for _, sess := range expired {
		cleanupDetachedChunkSession(sess, true)
	}
	for _, svc := range snapshotChunkSessionServices() {
		sweepExpiredSharedChunkDirs(svc)
	}
}

func sweepExpiredSharedChunkDirs(svc *service.Service) {
	root := chunkUploadSharedRoot(svc)
	if root == "" {
		return
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		id := entry.Name()
		if !isValidChunkUploadSessionID(id) {
			_ = os.RemoveAll(filepath.Join(root, id))
			continue
		}
		dirPath := filepath.Join(root, id)
		raw, readErr := os.ReadFile(filepath.Join(dirPath, "session.json"))
		if readErr != nil {
			if info, statErr := entry.Info(); statErr == nil && time.Since(info.ModTime()) > chunkUploadTTL {
				_ = os.RemoveAll(dirPath)
			}
			continue
		}
		var meta persistedChunkUploadSession
		if json.Unmarshal(raw, &meta) != nil {
			_ = os.RemoveAll(dirPath)
			continue
		}
		if time.Since(meta.CreatedAt) > chunkUploadTTL {
			func() {
				chunkUploadSessions.Lock()
				sess := chunkUploadSessions.m[id]
				chunkUploadSessions.Unlock()
				if sess != nil {
					if !sess.mu.TryLock() {
						return
					}
					defer sess.mu.Unlock()
					if sess.closed || sess.completing {
						return
					}
				}
				if svc != nil {
					lockCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
					unlockDist, lockErr := svc.AcquireChunkUploadCompleteLock(lockCtx, id)
					cancel()
					if lockErr != nil {
						return
					}
					defer unlockDist()
				}
				if sess != nil {
					sess.closed = true
					chunkUploadSessions.Lock()
					delete(chunkUploadSessions.m, id)
					chunkUploadSessions.Unlock()
				}
				if meta.UserID != "" && svc != nil {
					_ = svc.ReleaseChunkUploadSession(meta.UserID, meta.ID)
				}
				_ = os.RemoveAll(dirPath)
			}()
		}
	}
}

func takeChunkSession(id string) *chunkedUploadSession {
	return loadChunkSession(nil, id, "")
}

func loadChunkSession(svc *service.Service, id string, expectedOwnerKey string) *chunkedUploadSession {
	chunkUploadSessions.Lock()
	sess := chunkUploadSessions.m[id]
	if sess != nil && time.Since(sess.CreatedAt) > chunkUploadTTL {
		if expectedOwnerKey != "" && sess.UserID != expectedOwnerKey {
			chunkUploadSessions.Unlock()
			return nil
		}
		if sess.mu.TryLock() {
			if sess.completing {
				sess.mu.Unlock()
				chunkUploadSessions.Unlock()
				return sess
			}
			if sess.shared && svc != nil {
				sess.mu.Unlock()
				chunkUploadSessions.Unlock()
				lockCtx, cancelLock := context.WithTimeout(context.Background(), 150*time.Millisecond)
				unlock, lockErr := svc.AcquireChunkUploadCompleteLock(lockCtx, id)
				cancelLock()
				if lockErr != nil {
					return nil
				}
				chunkUploadSessions.Lock()
				current := chunkUploadSessions.m[id]
				if current == sess && time.Since(sess.CreatedAt) > chunkUploadTTL && sess.mu.TryLock() {
					if sess.completing {
						sess.mu.Unlock()
						chunkUploadSessions.Unlock()
						unlock()
						return sess
					}
					sess.closed = true
					delete(chunkUploadSessions.m, id)
					sess.mu.Unlock()
					chunkUploadSessions.Unlock()
					runDetachedChunkCleanupWithUnlock(sess, true, unlock)
					return nil
				}
				chunkUploadSessions.Unlock()
				unlock()
				if current != nil && current != sess {
					return current
				}
				return nil
			}
			sess.closed = true
			delete(chunkUploadSessions.m, id)
			sess.mu.Unlock()
			chunkUploadSessions.Unlock()
			runDetachedChunkCleanup(sess, true)
			return nil
		}
	}
	chunkUploadSessions.Unlock()
	if sess != nil {
		return sess
	}
	hydrated := loadPersistedChunkUploadSession(svc, id, expectedOwnerKey)
	if hydrated == nil {
		return nil
	}
	chunkUploadSessions.Lock()
	if existing := chunkUploadSessions.m[id]; existing != nil {
		chunkUploadSessions.Unlock()
		return existing
	}
	chunkUploadSessions.m[id] = hydrated
	chunkUploadSessions.Unlock()
	return hydrated
}

func runDetachedChunkCleanupWithUnlock(sess *chunkedUploadSession, release bool, unlock func()) {
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	if release && sess.release != nil {
		if err := sess.release(); err != nil {
			log.Printf("release chunk upload session failed: id=%s err=%v", sess.ID, err)
		}
	}
	if sess.Dir != "" {
		_ = os.RemoveAll(sess.Dir)
	}
}

func dropChunkSession(id string) {
	dropChunkSessionWithAbort(id, false)
}

func finishDropChunkSession(session *chunkedUploadSession, id string) {
	if session != nil {
		session.mu.Lock()
		session.closed = true
		session.mu.Unlock()
	}
	chunkUploadSessions.Lock()
	sess := chunkUploadSessions.m[id]
	if sess != nil {
		delete(chunkUploadSessions.m, id)
	}
	chunkUploadSessions.Unlock()
	if sess == nil {
		sess = session
	}
	cleanupDetachedChunkSession(sess, false)
}

func dropChunkSessionWithAbort(id string, abortRemote bool) {
	chunkUploadSessions.Lock()
	sess := chunkUploadSessions.m[id]
	if sess != nil {
		// Caller holds sess.mu. Expiry uses TryLock to avoid lock inversion.
		sess.closed = true
		delete(chunkUploadSessions.m, id)
	}
	chunkUploadSessions.Unlock()
	cleanupDetachedChunkSession(sess, abortRemote)
}

// detachChunkSession 仅将已完成或交由服务端持久化状态接管的直传会话从本机内存摘除，
// 不触发 sess.release()，避免覆盖 CompleteDirectS3ResourceUpload 故意保留的延迟清理与配额预留。
func detachChunkSession(id string) {
	chunkUploadSessions.Lock()
	if sess := chunkUploadSessions.m[id]; sess != nil {
		sess.closed = true
		delete(chunkUploadSessions.m, id)
	}
	chunkUploadSessions.Unlock()
}

// detachDirectChunkSessionForUser 仅在会话归属当前用户、模式为直传且用途匹配时移除内存引用，
// 防止伪造或跨用户的 fallbackFromUploadId 影响其他活跃上传会话。
func detachDirectChunkSessionForUser(ownerKey, id, expectedPurpose string) {
	chunkUploadSessions.Lock()
	if sess := chunkUploadSessions.m[id]; sess != nil && sess.UserID == ownerKey && sess.Mode == chunkUploadModeDirectS3 && (expectedPurpose == "" || sess.Purpose == expectedPurpose) {
		sess.closed = true
		delete(chunkUploadSessions.m, id)
	}
	chunkUploadSessions.Unlock()
}

func normalizeUploadSessionKind(rawKind, mimeType string) string {
	switch strings.ToLower(strings.TrimSpace(rawKind)) {
	case "image", "video", "audio", "file":
		return strings.ToLower(strings.TrimSpace(rawKind))
	}
	lowerMime := strings.ToLower(strings.TrimSpace(mimeType))
	switch {
	case strings.HasPrefix(lowerMime, "image/"):
		return "image"
	case strings.HasPrefix(lowerMime, "video/"):
		return "video"
	case strings.HasPrefix(lowerMime, "audio/"):
		return "audio"
	default:
		return "file"
	}
}

// RegisterChunkedUploadRoutes 注册本地媒体分片/直传上传接口（POST 开始 / PUT 上传片 / POST 合并 / DELETE 取消）。
func RegisterChunkedUploadRoutes(r *gin.RouterGroup, svc *service.Service) {
	ensureChunkSessionReaper(svc)
	r.POST("/resources/uploads", func(c *gin.Context) {
		ownerKey, err := currentContentKey(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		policy, available := loadRuntimePolicy(c, svc)
		if !available || !enforceRateLimit(c, "resources-upload:"+ownerKey, policy.Request.ResourceUploadPerMinute, time.Minute) {
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, chunkUploadBodyCapJSON)
		var req struct {
			FileName             string `json:"fileName"`
			Kind                 string `json:"kind"`
			MimeType             string `json:"mimeType"`
			Size                 int64  `json:"size"`
			Width                int    `json:"width"`
			Height               int    `json:"height"`
			DurationMs           int64  `json:"durationMs"`
			IdempotencyKey       string `json:"idempotencyKey"`
			Purpose              string `json:"purpose"`
			CanvasProjectID      string `json:"canvasProjectId"`
			DirectPreferred      bool   `json:"directPreferred"`
			FallbackFromUploadID string `json:"fallbackFromUploadId"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, err)
			return
		}
		if req.FileName == "" || len(req.FileName) > 255 {
			fail(c, http.StatusBadRequest, fmt.Errorf("文件名不能为空且不能超过 255 个字符"))
			return
		}
		if req.Size <= 0 {
			fail(c, http.StatusBadRequest, fmt.Errorf("文件大小必须大于 0"))
			return
		}
		purpose, purposeErr := service.NormalizeUploadPurpose(req.Purpose)
		if purposeErr != nil {
			failService(c, purposeErr)
			return
		}
		idempotencyKey := strings.TrimSpace(req.IdempotencyKey)
		if idempotencyKey == "" {
			idempotencyKey = strings.TrimSpace(c.GetHeader("X-Idempotency-Key"))
		}
		if len(idempotencyKey) > 128 {
			fail(c, http.StatusBadRequest, fmt.Errorf("幂等键不能超过 128 个字符"))
			return
		}
		fallbackExempt := false
		if fallbackID := strings.TrimSpace(req.FallbackFromUploadID); !req.DirectPreferred && fallbackID != "" {
			fallbackExempt = svc.ConsumeDirectUploadFallback(c.Request.Context(), ownerKey, fallbackID, purpose)
			if persisted, lookupErr := svc.DirectS3UploadSession(ownerKey, fallbackID); lookupErr != nil || persisted == nil {
				detachDirectChunkSessionForUser(ownerKey, fallbackID, purpose)
			}
		}
		normalizedKind := normalizeUploadSessionKind(req.Kind, req.MimeType)
		spec := service.UploadSessionSpec{
			Purpose:         purpose,
			IdempotencyKey:  idempotencyKey,
			CanvasProjectID: strings.TrimSpace(req.CanvasProjectID),
			IsTeamWorkspace: strings.TrimSpace(c.Param("teamId")) != "",
			Kind:            normalizedKind,
			FileName:        req.FileName,
			MimeType:        strings.TrimSpace(req.MimeType),
			Size:            req.Size,
			DurationMs:      req.DurationMs,
		}

		ensureChunkSessionReaper(svc)
		id, createdAt := newUploadSessionID(), time.Now()
		if err := svc.ReserveUploadSessionWithSpec(ownerKey, id, spec, createdAt.Add(chunkUploadTTL), chunkUploadMaxPerUser); err != nil {
			failService(c, err)
			return
		}
		release := func() error { return svc.ReleaseChunkUploadSession(ownerKey, id) }

		if purpose == service.UploadPurposeCommunityWorkVideo && !fallbackExempt {
			if !enforceRateLimit(c, "community-work-upload-min:"+ownerKey, communityWorkUploadBurstPerMin, time.Minute) {
				if releaseErr := release(); releaseErr != nil {
					log.Printf("release rate-limited community upload session failed: %v", releaseErr)
				}
				return
			}
			utcDay := time.Now().UTC().Format("2006-01-02")
			if !enforceRateLimit(c, "community-work-upload-day:"+ownerKey+":"+utcDay, policy.Request.CommunityWorkUploadPerDay, 24*time.Hour) {
				if releaseErr := release(); releaseErr != nil {
					log.Printf("release rate-limited community upload session failed: %v", releaseErr)
				}
				return
			}
		}

		if req.DirectPreferred {
			directInit, directErr := svc.TryInitDirectS3Upload(c.Request.Context(), ownerKey, spec, chunkUploadTTL)
			if directErr != nil {
				if releaseErr := release(); releaseErr != nil {
					log.Printf("release direct upload session failed: %v", releaseErr)
				}
				failService(c, directErr)
				return
			}
			if directInit != nil && directInit.Plan != nil {
				plan := directInit.Plan
				resolvedKind := normalizeUploadSessionKind(normalizedKind, directInit.MimeType)
				session := &chunkedUploadSession{
					ID:               id,
					release:          release,
					UserID:           ownerKey,
					Mode:             chunkUploadModeDirectS3,
					Purpose:          purpose,
					CanvasProjectID:  spec.CanvasProjectID,
					FileName:         req.FileName,
					Kind:             resolvedKind,
					MimeType:         directInit.MimeType,
					Size:             req.Size,
					Width:            req.Width,
					Height:           req.Height,
					DurationMs:       req.DurationMs,
					IdempotencyKey:   idempotencyKey,
					ChunkCount:       plan.PartCount,
					StorageSettingID: directInit.StorageSettingID,
					Provider:         directInit.Provider,
					Endpoint:         directInit.Endpoint,
					Bucket:           directInit.Bucket,
					ObjectKey:        directInit.ObjectKey,
					DirectMultipart:  plan.Multipart,
					S3UploadID:       plan.UploadID,
					CreatedAt:        createdAt,
				}
				if directInit.ObjectKey != "" {
					uploadIDToAbort := ""
					if plan.Multipart {
						uploadIDToAbort = plan.UploadID
					}
					if recordErr := svc.RecordDirectS3UploadSession(&model.DirectUploadSession{
						ID:                id,
						UserID:            ownerKey,
						StorageSettingID:  directInit.StorageSettingID,
						Provider:          directInit.Provider,
						Endpoint:          directInit.Endpoint,
						Bucket:            directInit.Bucket,
						ObjectKey:         directInit.ObjectKey,
						Multipart:         plan.Multipart,
						S3UploadID:        plan.UploadID,
						FileName:          req.FileName,
						Kind:              resolvedKind,
						MimeType:          directInit.MimeType,
						Size:              req.Size,
						Width:             req.Width,
						Height:            req.Height,
						DurationMs:        req.DurationMs,
						IdempotencyKey:    idempotencyKey,
						Purpose:           purpose,
						ExpectedPartCount: plan.PartCount,
						ExpiresAt:         createdAt.Add(chunkUploadTTL),
						CreatedAt:         createdAt,
					}); recordErr != nil {
						log.Printf("record direct-s3 upload session failed: id=%s err=%v", id, recordErr)
						_ = svc.AbortDirectS3Upload(context.WithoutCancel(c.Request.Context()), ownerKey, directInit.StorageSettingID, directInit.Provider, directInit.Endpoint, directInit.Bucket, directInit.ObjectKey, uploadIDToAbort)
						_ = release()
						failService(c, service.WrapAppError(http.StatusInternalServerError, "直传上传会话初始化失败，请重试", recordErr))
						return
					}
					// 已持久化到数据库的 direct-s3 会话不再双写进程本地内存表，
					// 以数据库为多实例唯一真相源，彻底消除跨实例完成/取消后旧实例 90 分钟过期误清理的问题。
					ok(c, gin.H{
						"uploadId":   session.ID,
						"mode":       chunkUploadModeDirectS3,
						"chunkSize":  plan.PartSize,
						"chunkCount": plan.PartCount,
						"direct":     plan,
					})
					return
				}
				chunkUploadSessions.Lock()
				chunkUploadSessions.m[session.ID] = session
				chunkUploadSessions.Unlock()
				ok(c, gin.H{
					"uploadId":   session.ID,
					"mode":       chunkUploadModeDirectS3,
					"chunkSize":  plan.PartSize,
					"chunkCount": plan.PartCount,
					"direct":     plan,
				})
				return
			}
		}

		shared := false
		var dir string
		if root := chunkUploadSharedRoot(svc); root != "" && isValidChunkUploadSessionID(id) {
			if mkErr := os.MkdirAll(filepath.Join(root, id), 0o750); mkErr != nil {
				if releaseErr := release(); releaseErr != nil {
					log.Printf("release upload session failed: %v", releaseErr)
				}
				failService(c, mkErr)
				return
			}
			dir = filepath.Join(root, id)
			shared = true
		} else {
			tmpDir, err := os.MkdirTemp("", "canvas-chunk-upload-*")
			if err != nil {
				if releaseErr := release(); releaseErr != nil {
					log.Printf("release upload session failed: %v", releaseErr)
				}
				failService(c, err)
				return
			}
			dir = tmpDir
		}
		session := &chunkedUploadSession{
			ID:              id,
			shared:          shared,
			release:         release,
			UserID:          ownerKey,
			Mode:            chunkUploadModeServerChunks,
			Purpose:         purpose,
			CanvasProjectID: spec.CanvasProjectID,
			FileName:        req.FileName,
			Kind:            normalizedKind,
			MimeType:        spec.MimeType,
			Size:            req.Size,
			Width:           req.Width,
			Height:          req.Height,
			DurationMs:      req.DurationMs,
			IdempotencyKey:  idempotencyKey,
			ChunkCount:      int((req.Size + chunkUploadChunkSize - 1) / chunkUploadChunkSize),
			Dir:             dir,
			CreatedAt:       createdAt,
		}
		if shared {
			if metaErr := writeChunkUploadSessionMetadata(session); metaErr != nil {
				_ = os.RemoveAll(dir)
				if releaseErr := release(); releaseErr != nil {
					log.Printf("release upload session failed: %v", releaseErr)
				}
				failService(c, metaErr)
				return
			}
		}
		chunkUploadSessions.Lock()
		chunkUploadSessions.m[session.ID] = session
		chunkUploadSessions.Unlock()
		ok(c, gin.H{"uploadId": session.ID, "mode": chunkUploadModeServerChunks, "chunkSize": chunkUploadChunkSize, "chunkCount": session.ChunkCount})
	})

	r.PUT("/resources/uploads/:id/chunks/:index", func(c *gin.Context) {
		ownerKey, err := currentContentKey(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		session := loadChunkSession(svc, c.Param("id"), ownerKey)
		if session == nil || session.UserID != ownerKey {
			if session == nil {
				if persisted, loadErr := svc.DirectS3UploadSession(ownerKey, c.Param("id")); loadErr == nil && persisted != nil && !time.Now().After(persisted.ExpiresAt) {
					fail(c, http.StatusBadRequest, fmt.Errorf("当前会话为对象存储直传模式，不支持服务端分片接口"))
					return
				}
			}
			fail(c, http.StatusNotFound, fmt.Errorf("上传会话不存在或已过期，请重新导入"))
			return
		}
		index, err := strconv.Atoi(c.Param("index"))
		session.mu.Lock()
		if session.closed || time.Since(session.CreatedAt) >= chunkUploadTTL {
			session.mu.Unlock()
			fail(c, http.StatusNotFound, fmt.Errorf("上传会话不存在或已过期，请重新导入"))
			return
		}
		if session.Mode == chunkUploadModeDirectS3 {
			session.mu.Unlock()
			fail(c, http.StatusBadRequest, fmt.Errorf("当前会话为对象存储直传模式，不支持服务端分片接口"))
			return
		}
		if err != nil || index < 0 || index >= session.ChunkCount {
			session.mu.Unlock()
			fail(c, http.StatusBadRequest, fmt.Errorf("非法的分片序号"))
			return
		}
		expected := session.chunkSizeAt(index)
		sessionDir := session.Dir
		targetPath := session.chunkPath(index)
		session.mu.Unlock()
		if expected <= 0 {
			fail(c, http.StatusBadRequest, fmt.Errorf("非法的分片序号"))
			return
		}
		// 分片一旦原子落盘即不可变，重传直接短路，避免重复分配临时文件占用磁盘。
		if _, statErr := os.Stat(targetPath); statErr == nil {
			ok(c, gin.H{"index": index})
			return
		}
		releasePutSlot, acquired := acquireChunkPutSlot(ownerKey)
		if !acquired {
			fail(c, http.StatusTooManyRequests, fmt.Errorf("分片并发上传过多，请稍后重试"))
			return
		}
		defer releasePutSlot()
		// 在无锁状态下将分片流式写入独立临时文件，允许多片并发上传；写完后短锁校验会话状态再原子落盘。
		body := http.MaxBytesReader(c.Writer, c.Request.Body, expected+chunkUploadSlackBytes)
		tmpFile, err := os.CreateTemp(sessionDir, fmt.Sprintf("chunk-%d-*.tmp", index))
		if err != nil {
			failService(c, err)
			return
		}
		tmpPath := tmpFile.Name()
		written, copyErr := io.CopyN(tmpFile, body, expected)
		closeErr := tmpFile.Close()
		var probe [1]byte
		extra, readErr := body.Read(probe[:])
		if copyErr != nil || closeErr != nil {
			_ = os.Remove(tmpPath)
			fail(c, http.StatusBadRequest, fmt.Errorf("分片 %d 上传不完整，请重试", index))
			return
		}
		if readErr != io.EOF || extra > 0 {
			_ = os.Remove(tmpPath)
			fail(c, http.StatusBadRequest, fmt.Errorf("分片 %d 超过大小限制", index))
			return
		}
		session.mu.Lock()
		if session.closed || session.aborted || session.completing || time.Since(session.CreatedAt) >= chunkUploadTTL {
			session.mu.Unlock()
			_ = os.Remove(tmpPath)
			fail(c, http.StatusNotFound, fmt.Errorf("上传会话不存在或已过期，请重新导入"))
			return
		}
		if _, statErr := os.Stat(sessionDir); os.IsNotExist(statErr) {
			session.closed = true
			session.mu.Unlock()
			chunkUploadSessions.Lock()
			delete(chunkUploadSessions.m, session.ID)
			chunkUploadSessions.Unlock()
			_ = os.Remove(tmpPath)
			fail(c, http.StatusNotFound, fmt.Errorf("上传会话不存在或已过期，请重新导入"))
			return
		}
		// 只发布完整且不可变的分片。跨副本重传也不能替换合并中的数据。
		renameErr := os.Link(tmpPath, targetPath)
		_ = os.Remove(tmpPath)
		if errors.Is(renameErr, os.ErrExist) {
			renameErr = nil
		}
		session.mu.Unlock()
		if renameErr != nil {
			_ = os.Remove(tmpPath)
			if os.IsNotExist(renameErr) {
				chunkUploadSessions.Lock()
				delete(chunkUploadSessions.m, session.ID)
				chunkUploadSessions.Unlock()
				fail(c, http.StatusNotFound, fmt.Errorf("上传会话不存在或已过期，请重新导入"))
				return
			}
			failService(c, renameErr)
			return
		}
		_ = written
		ok(c, gin.H{"index": index})
	})

	r.POST("/resources/uploads/:id/complete", func(c *gin.Context) {
		ownerKey, err := currentContentKey(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		id := c.Param("id")
		session := loadChunkSession(svc, id, ownerKey)
		if session == nil {
			var completeReq struct {
				Parts          []service.DirectS3CompletedPart `json:"parts"`
				IdempotencyKey string                          `json:"idempotencyKey"`
			}
			if c.Request.Body != nil {
				limited := http.MaxBytesReader(c.Writer, c.Request.Body, chunkUploadCompleteBodyCapJSON)
				if decodeErr := json.NewDecoder(limited).Decode(&completeReq); decodeErr != nil && !errors.Is(decodeErr, io.EOF) {
					fail(c, http.StatusBadRequest, fmt.Errorf("直传完成参数格式无效"))
					return
				}
			}
			// 多实例或进程重启场景下，直传 S3 会话可从持久化表恢复完成，避免误返 404。
			persisted, loadErr := svc.DirectS3UploadSession(ownerKey, id)
			if loadErr != nil || persisted == nil || time.Now().After(persisted.ExpiresAt) || persisted.Size <= 0 {
				idempotencyKey := strings.TrimSpace(c.GetHeader("X-Idempotency-Key"))
				if idempotencyKey == "" {
					idempotencyKey = strings.TrimSpace(completeReq.IdempotencyKey)
				}
				if idempotencyKey != "" {
					if existing, keyErr := svc.ReadyResourceByUploadKey(ownerKey, idempotencyKey); keyErr == nil && existing != nil {
						ok(c, gin.H{"resource": existing})
						return
					}
				}
				fail(c, http.StatusNotFound, fmt.Errorf("上传会话不存在或已过期，请重新导入"))
				return
			}
			resource, svcErr := svc.CompleteDirectS3ResourceUpload(c.Request.Context(), ownerKey, persisted.ID, service.DirectS3CompleteInput{
				FileName:                persisted.FileName,
				Kind:                    persisted.Kind,
				MimeType:                persisted.MimeType,
				Size:                    persisted.Size,
				Width:                   persisted.Width,
				Height:                  persisted.Height,
				DurationMs:              persisted.DurationMs,
				IdempotencyKey:          persisted.IdempotencyKey,
				Purpose:                 persisted.Purpose,
				StorageSettingID:        persisted.StorageSettingID,
				Provider:                persisted.Provider,
				Endpoint:                persisted.Endpoint,
				Bucket:                  persisted.Bucket,
				ObjectKey:               persisted.ObjectKey,
				Multipart:               persisted.Multipart,
				S3UploadID:              persisted.S3UploadID,
				ExpectedPartCount:       persisted.ExpectedPartCount,
				Parts:                   completeReq.Parts,
				RequirePersistedSession: true,
			})
			if svcErr != nil {
				failService(c, svcErr)
				return
			}
			ok(c, gin.H{"resource": resource})
			return
		}
		if session.UserID != ownerKey {
			fail(c, http.StatusNotFound, fmt.Errorf("上传会话不存在或已过期，请重新导入"))
			return
		}
		session.mu.Lock()
		if session.closed || session.aborted || time.Since(session.CreatedAt) >= chunkUploadTTL {
			session.mu.Unlock()
			fail(c, http.StatusNotFound, fmt.Errorf("上传会话不存在或已过期，请重新导入"))
			return
		}
		if session.completing || session.deleting {
			session.mu.Unlock()
			failService(c, service.NewAppError(http.StatusConflict, "上传合并正在进行中，请稍后重试"))
			return
		}
		completeCtx, cancelComplete := context.WithCancel(c.Request.Context())
		session.completing = true
		session.cancelComplete = cancelComplete
		session.mu.Unlock()
		defer func() {
			cancelComplete()
			session.mu.Lock()
			session.completing = false
			session.cancelComplete = nil
			session.mu.Unlock()
		}()

		if session.Mode == chunkUploadModeDirectS3 {
			var completeReq struct {
				Parts []service.DirectS3CompletedPart `json:"parts"`
			}
			if c.Request.Body != nil {
				limited := http.MaxBytesReader(c.Writer, c.Request.Body, chunkUploadCompleteBodyCapJSON)
				if decodeErr := json.NewDecoder(limited).Decode(&completeReq); decodeErr != nil && !errors.Is(decodeErr, io.EOF) {
					fail(c, http.StatusBadRequest, fmt.Errorf("直传完成参数格式无效"))
					return
				}
			}
			resource, svcErr := svc.CompleteDirectS3ResourceUpload(completeCtx, ownerKey, session.ID, service.DirectS3CompleteInput{
				FileName:          session.FileName,
				Kind:              session.Kind,
				MimeType:          session.MimeType,
				Size:              session.Size,
				Width:             session.Width,
				Height:            session.Height,
				DurationMs:        session.DurationMs,
				IdempotencyKey:    session.IdempotencyKey,
				Purpose:           session.Purpose,
				StorageSettingID:  session.StorageSettingID,
				Provider:          session.Provider,
				Endpoint:          session.Endpoint,
				Bucket:            session.Bucket,
				ObjectKey:         session.ObjectKey,
				Multipart:         session.DirectMultipart,
				S3UploadID:        session.S3UploadID,
				ExpectedPartCount: session.ChunkCount,
				Parts:             completeReq.Parts,
			})
			session.mu.Lock()
			detachChunkSession(id)
			session.mu.Unlock()
			if svcErr != nil {
				failService(c, svcErr)
				return
			}
			ok(c, gin.H{"resource": resource})
			return
		}

		if session.Mode != chunkUploadModeDirectS3 && svc != nil {
			unlockDist, lockErr := svc.LockChunkMerge(completeCtx, id, cancelComplete)
			if lockErr != nil {
				failService(c, lockErr)
				return
			}
			defer unlockDist()
			if session.shared {
				if _, statErr := os.Stat(filepath.Join(session.Dir, "session.json")); errors.Is(statErr, os.ErrNotExist) {
					session.mu.Lock()
					detachChunkSession(id)
					session.mu.Unlock()
					fail(c, http.StatusNotFound, fmt.Errorf("上传会话不存在或已过期，请重新导入"))
					return
				}
			}
		}

		if !session.hasAllChunks() {
			fail(c, http.StatusBadRequest, fmt.Errorf("上传文件不完整，请重新导入"))
			return
		}
		parts := &chunkReader{ctx: completeCtx, session: session}
		var fh io.ReadSeeker = io.NewSectionReader(parts, 0, session.Size)
		// 社区视频须保留 ffprobe 对非 MP4 容器的时长校验。
		var probeFile *os.File
		if session.Purpose == service.UploadPurposeCommunityWorkVideo {
			probeFile, err = os.CreateTemp(session.Dir, "probe-*")
			if err == nil {
				_, err = io.Copy(probeFile, fh)
				if err == nil {
					_, err = probeFile.Seek(0, io.SeekStart)
				}
			}
			if err != nil {
				if probeFile != nil {
					_ = probeFile.Close()
				}
				parts.close()
				finishDropChunkSession(session, id)
				failService(c, err)
				return
			}
			fh = probeFile
		}
		resource, svcErr := svc.UploadReservedResourceFileWithPurposeContext(completeCtx, ownerKey, session.ID, session.Purpose, session.FileName, session.Size, session.Kind, session.Width, session.Height, session.DurationMs, fh, session.IdempotencyKey)
		// 先关闭句柄再清理会话目录，避免 NFS/非 POSIX 卷上删除仍打开文件产生 EBUSY/.nfs* 残留。
		parts.close()
		if probeFile != nil {
			_ = probeFile.Close()
		}
		// 无论成败都结束会话：失败时前端会整传重试，不需要保留残片。
		finishDropChunkSession(session, id)
		if svcErr != nil {
			failService(c, svcErr)
			return
		}
		ok(c, gin.H{"resource": resource})
	})

	r.DELETE("/resources/uploads/:id", func(c *gin.Context) {
		ownerKey, err := currentContentKey(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		id := c.Param("id")
		session := loadChunkSession(svc, id, ownerKey)
		if session == nil {
			abortCtx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 15*time.Second)
			defer cancel()
			if abortErr := svc.AbortAndClearPersistedDirectS3Upload(abortCtx, ownerKey, id); abortErr != nil {
				log.Printf("abort persisted direct upload session failed: id=%s err=%v", id, abortErr)
				failService(c, abortErr)
				return
			}
			if releaseErr := svc.ReleaseChunkUploadSession(ownerKey, id); releaseErr != nil {
				log.Printf("release upload session failed: id=%s err=%v", id, releaseErr)
			}
			ok(c, gin.H{"aborted": true})
			return
		}
		if session.UserID != ownerKey {
			ok(c, gin.H{"aborted": true})
			return
		}
		session.mu.Lock()
		if session.completing {
			session.aborted = true
			if session.cancelComplete != nil {
				session.cancelComplete()
			}
			session.mu.Unlock()
			failService(c, service.NewAppError(http.StatusConflict, "上传合并正在进行中，请稍后重试"))
			return
		}
		if session.deleting {
			session.mu.Unlock()
			ok(c, gin.H{"aborted": true})
			return
		}
		session.deleting = true
		session.mu.Unlock()
		if session.shared && svc != nil {
			lockCtx, cancel := context.WithTimeout(c.Request.Context(), 500*time.Millisecond)
			unlockDist, lockErr := svc.AcquireChunkUploadCompleteLock(lockCtx, id)
			cancel()
			if lockErr != nil {
				session.mu.Lock()
				session.deleting = false
				session.mu.Unlock()
				if errors.Is(lockErr, context.DeadlineExceeded) {
					failService(c, service.NewAppError(http.StatusConflict, "上传合并正在进行中，请稍后重试"))
				} else {
					failService(c, service.WrapAppError(http.StatusServiceUnavailable, "上传协调服务暂时不可用，请稍后重试", lockErr))
				}
				return
			}
			defer unlockDist()
		}
		session.mu.Lock()
		if session.completing {
			session.deleting = false
			session.aborted = true
			if session.cancelComplete != nil {
				session.cancelComplete()
			}
			session.mu.Unlock()
			failService(c, service.NewAppError(http.StatusConflict, "上传合并正在进行中，请稍后重试"))
			return
		}
		session.aborted = true
		session.closed = true
		session.mu.Unlock()
		chunkUploadSessions.Lock()
		delete(chunkUploadSessions.m, id)
		chunkUploadSessions.Unlock()
		cleanupDetachedChunkSession(session, true)
		ok(c, gin.H{"aborted": true})
	})
}
