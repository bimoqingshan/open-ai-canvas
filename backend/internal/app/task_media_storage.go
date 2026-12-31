package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"yingce/backend/internal/model"
)

const mediaStagingBudget int64 = 512 << 20
const mediaStagingMaxBudget int64 = 4 << 30
const mediaStagingChunkedInitialReserve int64 = 8 << 20
const mediaStagingTTL = 24 * time.Hour
const mediaStagingRefCacheTTL = 60 * time.Second

var errMediaStagingFull = errors.New("作品暂存空间不足")

// 单次结果下载的时限：上游慢但一直在传输时允许跑完，长时间收不到任何字节才判定卡住。
// 原来的固定 3 分钟总时限会让慢速结果服务器上的大图永远下载不完——每次重试都从零开始，
// 又在差不多同一位置超时。总时限仍有上限，避免一个下载长期占住有限的保存并发槽位。
var (
	mediaDownloadMaxDuration  = 15 * time.Minute
	mediaDownloadStallTimeout = 90 * time.Second
)

// errMediaDownloadStalled 包装 DeadlineExceeded，保证停滞与总超时一样按可重试的保存失败处理。
var errMediaDownloadStalled = fmt.Errorf("结果下载长时间没有进度：%w", context.DeadlineExceeded)

// mediaDownloadProgress 每收到一段数据就重置停滞计时。
type mediaDownloadProgress struct {
	reader io.Reader
	stall  *time.Timer
}

func (p mediaDownloadProgress) Read(buffer []byte) (int, error) {
	n, err := p.reader.Read(buffer)
	if n > 0 {
		p.stall.Reset(mediaDownloadStallTimeout)
	}
	return n, err
}

// mediaDownloadError 把停滞看门狗触发的取消还原成可识别的停滞错误；其他取消（任务租约失效、
// 服务停止）保持原样，不能被误判成上游问题。
func mediaDownloadError(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); errors.Is(cause, errMediaDownloadStalled) {
		return cause
	}
	return err
}

// mediaDownloadLogError 是写进请求明细的脱敏原因：不含地址与签名，只区分卡住、超时与其他失败。
func mediaDownloadLogError(err error) error {
	switch {
	case errors.Is(err, errMediaDownloadStalled):
		return errors.New("结果下载长时间没有进度")
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("结果下载超时")
	default:
		return errors.New("结果下载失败")
	}
}

// mediaStagingRetainedTTL 是未完成作品检查点仍引用的暂存文件的最长保留时间。
const mediaStagingRetainedTTL = 7 * 24 * time.Hour

var mediaStagingMu sync.Mutex

// Process-wide in-flight staging reservation tracker so concurrent un-preallocated
// temp files and chunked downloads cannot collectively bypass the staging budget.
var mediaStagingInFlight int64

type mediaStagingReservation struct {
	mu       sync.Mutex
	reserved int64
	budget   int64
	fileName string
	dir      string
	released bool
}

func acquireMediaStagingReservation(initial, budget int64) (*mediaStagingReservation, error) {
	if budget <= 0 {
		budget = mediaStagingBudget
	}
	if initial < 0 {
		initial = 0
	}
	mediaStagingMu.Lock()
	defer mediaStagingMu.Unlock()
	if initial > budget-mediaStagingInFlight {
		return nil, errMediaStagingFull
	}
	mediaStagingInFlight += initial
	return &mediaStagingReservation{reserved: initial, budget: budget}, nil
}

func (r *mediaStagingReservation) growTo(totalNeeded int64) error {
	if r == nil || totalNeeded <= 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.released || totalNeeded <= r.reserved {
		return nil
	}
	delta := totalNeeded - r.reserved
	step := max(delta, mediaStagingChunkedInitialReserve)
	mediaStagingMu.Lock()
	baseline := mediaStagingBaseline.Load()
	if baseline+mediaStagingInFlight+delta > r.budget && r.dir != "" && baseline > 0 {
		mediaStagingMu.Unlock()
		scanMediaStagingDir(r.dir, true)
		mediaStagingMu.Lock()
		baseline = mediaStagingBaseline.Load()
	}
	defer mediaStagingMu.Unlock()
	if baseline+mediaStagingInFlight+delta > r.budget {
		return errMediaStagingFull
	}
	if baseline+mediaStagingInFlight+step > r.budget {
		step = delta
	}
	mediaStagingInFlight += step
	r.reserved += step
	return nil
}

func (r *mediaStagingReservation) handoffToBaseline(finalSize int64) {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.released {
		r.mu.Unlock()
		return
	}
	amount := r.reserved
	fileName := r.fileName
	dir := r.dir
	r.reserved = 0
	r.fileName = ""
	r.released = true
	r.mu.Unlock()
	if finalSize < 0 {
		finalSize = 0
	}
	mediaStagingMu.Lock()
	mediaStagingInFlight -= amount
	if mediaStagingInFlight < 0 {
		mediaStagingInFlight = 0
	}
	if fileName != "" {
		delete(mediaStagingActive, fileName)
	}
	if dir != "" && (lastMediaStagingDir == "" || lastMediaStagingDir == dir) {
		mediaStagingBaseline.Add(finalSize)
	}
	mediaStagingMu.Unlock()
}

func (r *mediaStagingReservation) release() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.released {
		r.mu.Unlock()
		return
	}
	amount := r.reserved
	fileName := r.fileName
	r.reserved = 0
	r.fileName = ""
	r.released = true
	r.mu.Unlock()
	mediaStagingMu.Lock()
	mediaStagingInFlight -= amount
	if mediaStagingInFlight < 0 {
		mediaStagingInFlight = 0
	}
	if fileName != "" {
		delete(mediaStagingActive, fileName)
	}
	mediaStagingMu.Unlock()
}

type budgetedStagingWriter struct {
	file    *os.File
	res     *mediaStagingReservation
	written int64
}

func (w *budgetedStagingWriter) Write(p []byte) (int, error) {
	if w.res != nil {
		if err := w.res.growTo(w.written + int64(len(p))); err != nil {
			return 0, err
		}
	}
	n, err := w.file.Write(p)
	w.written += int64(n)
	return n, err
}

func (s *Service) cachedMediaStagingReferenced(aged []string) (func(string) bool, bool) {
	s.mediaStagingRefMu.Lock()
	defer s.mediaStagingRefMu.Unlock()
	if s.mediaStagingRefNames == nil || time.Since(s.mediaStagingRefAt) >= mediaStagingRefCacheTTL {
		return nil, false
	}
	for _, name := range aged {
		if !s.mediaStagingRefNames[name] {
			return nil, false
		}
	}
	names := s.mediaStagingRefNames
	return func(name string) bool { return names[name] }, true
}

func (s *Service) mediaStagingLimitBytes() int64 {
	budget := mediaStagingBudget
	if s != nil && s.repo != nil {
		if policy, err := s.RuntimePolicy(); err == nil && policy.Resource.GeneratedFileMB > 0 {
			dynamic := 4 * megabytes(policy.Resource.GeneratedFileMB)
			if dynamic > budget {
				budget = min(dynamic, mediaStagingMaxBudget)
			}
		}
	}
	return budget
}

// Reserve the maximum response size before opening a file. Temporary files are
// sparse reservations, so concurrent downloads cannot oversubscribe this budget.
func (s *Service) newMediaTemp(limit int64) (*os.File, error) {
	return s.newMediaTempWithBudget(limit, limit, s.mediaStagingLimitBytes())
}

var mediaStagingTempPrefixes = []string{"result-", "provider-media-", "discover-clone-", "canvas-remote-resource-", "provider-multipart-", "yingce-render-", "yingce-whisper-"}

func isMediaStagingTempFile(name string) bool {
	for _, prefix := range mediaStagingTempPrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func (s *Service) createMediaStagingTemp(prefix string, reserve int64) (*os.File, error) {
	budget := s.mediaStagingLimitBytes()
	if reserve <= 0 {
		reserve = min(budget, mediaStagingChunkedInitialReserve)
	}
	if reserve > budget {
		reserve = budget
	}
	return s.newMediaTempFileWithBudget(prefix, reserve, budget, budget, false)
}

// createMediaStagingTempInDir is used by package-level download helpers without a *Service receiver.
var (
	lastMediaStagingScanAt  atomic.Int64
	lastMediaStagingDir     string
	mediaStagingBaseline    atomic.Int64
	mediaStagingScanRunning atomic.Bool
	mediaStagingActive      = make(map[string]struct{})
)

func scanMediaStagingDir(dir string, force bool) {
	if strings.TrimSpace(dir) == "" {
		return
	}
	now := time.Now().UnixNano()
	last := lastMediaStagingScanAt.Load()
	mediaStagingMu.Lock()
	dirChanged := lastMediaStagingDir != dir
	mediaStagingMu.Unlock()
	if !force && !dirChanged && last != 0 && now-last < int64(60*time.Second) {
		return
	}
	if !mediaStagingScanRunning.CompareAndSwap(false, true) {
		return
	}
	defer mediaStagingScanRunning.Store(false)
	mediaStagingMu.Lock()
	activeSnapshot := make(map[string]struct{}, len(mediaStagingActive))
	for name := range mediaStagingActive {
		activeSnapshot[name] = struct{}{}
	}
	mediaStagingMu.Unlock()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var used int64
	for _, entry := range entries {
		name := entry.Name()
		if !isMediaStagingTempFile(name) {
			continue
		}
		if _, active := activeSnapshot[name]; active {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		age := time.Since(info.ModTime())
		if age > mediaStagingRetainedTTL || (!strings.HasPrefix(name, "result-") && age > mediaStagingTTL) {
			_ = os.RemoveAll(filepath.Join(dir, name))
			continue
		}
		if entry.Type().IsRegular() {
			used += info.Size()
		}
	}
	mediaStagingMu.Lock()
	lastMediaStagingDir = dir
	mediaStagingBaseline.Store(used)
	lastMediaStagingScanAt.Store(time.Now().UnixNano())
	mediaStagingMu.Unlock()
}

func createMediaStagingTempInDir(dir, prefix string, reserve int64) (*os.File, error) {
	file, res, err := createMediaStagingTempInDirWithReservation(dir, prefix, reserve, mediaStagingBudget)
	if err != nil {
		return nil, err
	}
	// Caller does not hold the reservation object; release immediately only if we didn't return it.
	// File size on disk becomes tracked by the next directory scan.
	res.release()
	return file, nil
}

func createMediaStagingTempInDirWithReservation(dir, prefix string, reserve, budget int64) (*os.File, *mediaStagingReservation, error) {
	if strings.TrimSpace(dir) == "" {
		f, err := os.CreateTemp("", prefix)
		return f, nil, err
	}
	if budget <= 0 {
		budget = mediaStagingBudget
	}
	if reserve <= 0 {
		reserve = min(budget, mediaStagingChunkedInitialReserve)
	}
	if reserve > budget {
		reserve = budget
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, nil, err
	}
	scanMediaStagingDir(dir, false)
	// Enforce baseline (orphan files only) + in-flight reservations on EVERY allocation.
	mediaStagingMu.Lock()
	baseline := mediaStagingBaseline.Load()
	if baseline+mediaStagingInFlight+reserve > budget && baseline > 0 {
		mediaStagingMu.Unlock()
		scanMediaStagingDir(dir, true)
		mediaStagingMu.Lock()
		baseline = mediaStagingBaseline.Load()
	}
	if baseline+mediaStagingInFlight+reserve > budget {
		mediaStagingMu.Unlock()
		return nil, nil, errMediaStagingFull
	}
	mediaStagingInFlight += reserve
	mediaStagingMu.Unlock()
	res := &mediaStagingReservation{reserved: reserve, budget: budget, dir: dir}
	file, err := os.CreateTemp(dir, prefix)
	if err != nil {
		res.release()
		return nil, nil, err
	}
	fileName := filepath.Base(file.Name())
	res.mu.Lock()
	res.fileName = fileName
	res.mu.Unlock()
	mediaStagingMu.Lock()
	mediaStagingActive[fileName] = struct{}{}
	mediaStagingMu.Unlock()
	return file, res, nil
}

func (s *Service) cleanupExpiredMediaStagingFiles() {
	if s == nil || strings.TrimSpace(s.dataDir) == "" {
		return
	}
	dir := filepath.Join(s.dataDir, "media-staging")
	mediaStagingMu.Lock()
	defer mediaStagingMu.Unlock()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !isMediaStagingTempFile(entry.Name()) {
			continue
		}
		// Only non-"result-" crash orphans can be safely deleted unconditionally past mediaStagingTTL;
		// "result-*" files may be referenced by recovery checkpoints until mediaStagingRetainedTTL.
		info, err := entry.Info()
		if err != nil {
			continue
		}
		age := time.Since(info.ModTime())
		if age > mediaStagingRetainedTTL || (!strings.HasPrefix(entry.Name(), "result-") && age > mediaStagingTTL) {
			_ = os.RemoveAll(filepath.Join(dir, entry.Name()))
		}
	}
}

func (s *Service) newMediaTempWithBudget(reserve int64, maxLimit int64, budget int64) (*os.File, error) {
	return s.newMediaTempFileWithBudget("result-*", reserve, maxLimit, budget, true)
}

func (s *Service) newMediaTempFileWithBudget(prefix string, reserve int64, maxLimit int64, budget int64, preallocate bool) (*os.File, error) {
	file, res, err := s.newMediaTempFileWithReservation(prefix, reserve, maxLimit, budget, preallocate)
	if err != nil {
		return nil, err
	}
	// Legacy callers without a reservation handle keep the preallocated/created file on disk.
	// Move its initial reserve out of in-flight so baseline tracks it accurately until the next scan.
	if preallocate {
		res.handoffToBaseline(reserve)
	} else {
		res.release()
	}
	return file, nil
}

func (s *Service) newMediaTempFileWithReservation(prefix string, reserve int64, maxLimit int64, budget int64, preallocate bool) (*os.File, *mediaStagingReservation, error) {
	if budget <= 0 {
		budget = mediaStagingBudget
	}
	if maxLimit <= 0 || maxLimit > budget || reserve <= 0 || reserve > budget {
		return nil, nil, errors.New("作品暂存空间不足，请稍后重试保存")
	}
	dir := filepath.Join(s.dataDir, "media-staging")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, nil, err
	}
	var referenced func(string) bool
	for {
		mediaStagingMu.Lock()
		activeSnapshot := make(map[string]struct{}, len(mediaStagingActive))
		for name := range mediaStagingActive {
			activeSnapshot[name] = struct{}{}
		}
		mediaStagingMu.Unlock()

		// Scan and prune expired files outside mediaStagingMu so concurrent downloads do not stall on disk syscalls.
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, nil, err
		}
		var used int64
		var needLookup []string
		for _, entry := range entries {
			name := entry.Name()
			if !isMediaStagingTempFile(name) || !entry.Type().IsRegular() {
				continue
			}
			if _, active := activeSnapshot[name]; active {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return nil, nil, err
			}
			age := time.Since(info.ModTime())
			if age > mediaStagingRetainedTTL {
				if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
					return nil, nil, err
				}
				continue
			}
			if age > mediaStagingTTL {
				if !strings.HasPrefix(name, "result-") {
					if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
						return nil, nil, err
					}
					continue
				}
				if referenced == nil {
					needLookup = append(needLookup, name)
					continue
				}
				if !referenced(name) {
					if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
						return nil, nil, err
					}
					continue
				}
			}
			used += info.Size()
		}
		if len(needLookup) > 0 {
			if cached, ok := s.cachedMediaStagingReferenced(needLookup); ok {
				referenced = cached
				needLookup = nil
				for _, entry := range entries {
					name := entry.Name()
					if !strings.HasPrefix(name, "result-") || !entry.Type().IsRegular() {
						continue
					}
					if _, active := activeSnapshot[name]; active {
						continue
					}
					info, err := entry.Info()
					if err != nil {
						if errors.Is(err, os.ErrNotExist) {
							continue
						}
						return nil, nil, err
					}
					age := time.Since(info.ModTime())
					if age > mediaStagingTTL && age <= mediaStagingRetainedTTL {
						used += info.Size()
					}
				}
			} else {
				referenced = s.referencedMediaStagingNames()
				continue
			}
		}

		mediaStagingMu.Lock()
		lastMediaStagingDir = dir
		mediaStagingBaseline.Store(used)
		lastMediaStagingScanAt.Store(time.Now().UnixNano())
		if used+mediaStagingInFlight > budget-reserve {
			mediaStagingMu.Unlock()
			return nil, nil, errMediaStagingFull
		}
		mediaStagingInFlight += reserve
		mediaStagingMu.Unlock()

		res := &mediaStagingReservation{reserved: reserve, budget: budget, dir: dir}
		file, err := os.CreateTemp(dir, prefix)
		if err != nil {
			res.release()
			return nil, nil, err
		}
		if preallocate {
			if err := file.Truncate(reserve); err != nil {
				file.Close()
				_ = os.Remove(file.Name())
				res.release()
				return nil, nil, err
			}
		}
		fileName := filepath.Base(file.Name())
		res.mu.Lock()
		res.fileName = fileName
		res.mu.Unlock()
		mediaStagingMu.Lock()
		mediaStagingActive[fileName] = struct{}{}
		mediaStagingMu.Unlock()
		return file, res, nil
	}
}

func (s *Service) stageInlineMedia(data []byte) (string, error) {
	if len(data) == 0 {
		return "", errors.New("上游返回空作品")
	}
	file, err := s.newMediaTemp(int64(len(data)))
	if err != nil {
		return "", err
	}
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(file.Name())
		return "", err
	}
	return filepath.Base(file.Name()), nil
}

func (s *Service) downloadTaskMedia(ctx context.Context, config providerConfig, url, mode string) (name, mimeType string, err error) {
	url, err = resolveProtocolMediaURL(config.BaseURL, url)
	if err != nil {
		return "", "", err
	}
	policy, err := s.RuntimePolicy()
	if err != nil {
		return "", "", err
	}
	budget := s.mediaStagingLimitBytes()
	limit := min(megabytes(policy.Resource.GeneratedFileMB), budget)
	deadlineCtx, cancelDeadline := context.WithTimeout(withProviderRequestKind(ctx, "download"), mediaDownloadMaxDuration)
	defer cancelDeadline()
	downloadCtx, cancelStalled := context.WithCancelCause(deadlineCtx)
	defer cancelStalled(nil)
	stall := time.AfterFunc(mediaDownloadStallTimeout, func() { cancelStalled(errMediaDownloadStalled) })
	defer stall.Stop()
	req, err := http.NewRequestWithContext(downloadCtx, http.MethodGet, url, nil)
	if err != nil {
		return "", "", err
	}
	started := time.Now()
	statusCode := 0
	defer func() {
		// Signed paths and net/url errors can contain bearer credentials. Keep
		// the real error for retry classification, never in request logs.
		logged := req.Clone(req.Context())
		redactedURL := *req.URL
		redactedURL.Path, redactedURL.RawPath, redactedURL.RawQuery, redactedURL.Fragment = "/task-media", "", "", ""
		redactedURL.User = nil
		logged.URL = &redactedURL
		var safeErr error
		if err != nil {
			safeErr = mediaDownloadLogError(err)
		}
		recordProviderRequest(logged, started, statusCode, nil, safeErr)
	}()
	// 结果文件可能托管在渠道同域（sameProviderOrigin 时还带渠道鉴权），
	// 渠道配置了出站代理时下载必须走同一代理，否则配代理渠道的结果无法取回。
	proxyURL := ""
	if metadata, ok := ctx.Value(providerAnalyticsKey{}).(providerAnalyticsContext); ok {
		proxyURL = metadata.ProxyURL
	}
	if strings.TrimSpace(proxyURL) == "" && strings.TrimSpace(config.ChannelID) != "" {
		if ch, err := s.SystemChannel(config.ChannelID); err == nil {
			proxyURL = ch.ProxyURL
		}
	}
	strictUserRelay := strictUserRelayFromContext(ctx) || (strings.TrimSpace(config.ChannelID) == "" && strings.TrimSpace(proxyURL) == "")
	if strictUserRelay && strings.TrimSpace(proxyURL) == "" {
		if _, err = ValidateUserMediaURL(url); err != nil {
			return "", "", err
		}
	} else if _, err = ValidateOutboundURLWithProxy(url, proxyURL); err != nil {
		return "", "", err
	}
	if sameProviderOrigin(config.BaseURL, url) {
		applyProviderAuth(req, config)
		ApplyOutboundHeaders(req, config.Headers)
	}
	ApplyDefaultOutboundHeaders(req)
	// 客户端总时限与上下文一致；真正决定何时放弃的是停滞看门狗。
	response, err := providerRequestClient(mediaDownloadMaxDuration, proxyURL, "download", strictUserRelay).Do(req)
	if err != nil {
		return "", "", mediaDownloadError(downloadCtx, err)
	}
	defer response.Body.Close()
	statusCode = response.StatusCode
	if statusCode < 200 || statusCode >= 300 {
		return "", "", providerHTTPError{StatusCode: statusCode, Status: response.Status, RetryAfter: parseRetryAfter(response.Header.Get("Retry-After"), time.Now())}
	}
	if response.ContentLength > limit {
		return "", "", errors.New("生成文件超过大小限制")
	}
	reserve := limit
	if response.ContentLength > 0 {
		limit = response.ContentLength
		reserve = limit
	} else {
		// Chunked 未知长度响应只做小额稀疏预留，避免单路直接预占整块 budget 阻塞并发下载。
		reserve = min(limit, mediaStagingChunkedInitialReserve)
	}
	preallocate := response.ContentLength > 0
	file, stageRes, err := s.newMediaTempFileWithReservation("result-*", reserve, limit, budget, preallocate)
	if err != nil {
		return "", "", err
	}
	var writtenSize int64
	defer func() {
		_ = file.Close()
		if err != nil {
			stageRes.release()
			_ = os.Remove(file.Name())
		} else {
			stageRes.handoffToBaseline(writtenSize)
		}
	}()
	var dst io.Writer = file
	if !preallocate {
		dst = &budgetedStagingWriter{file: file, res: stageRes}
	}
	size, err := io.Copy(dst, io.LimitReader(mediaDownloadProgress{reader: response.Body, stall: stall}, limit+1))
	writtenSize = size
	if err != nil {
		return "", "", mediaDownloadError(downloadCtx, err)
	}
	if size == 0 || size > limit {
		return "", "", errors.New("生成文件为空或超过大小限制")
	}
	if response.ContentLength >= 0 && size != response.ContentLength {
		return "", "", io.ErrUnexpectedEOF
	}
	if err = file.Truncate(size); err != nil {
		return "", "", err
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return "", "", err
	}
	head := make([]byte, min(size, 512))
	if _, err = io.ReadFull(file, head); err != nil {
		return "", "", err
	}
	mimeType = normalizedMediaMimeType(response.Header.Get("Content-Type"), head)
	if mode == "audio" && mimeType == "application/ogg" {
		mimeType = "audio/ogg"
	}
	if !strings.HasPrefix(mimeType, mode+"/") {
		return "", "", errors.New("上游返回的内容不是有效的" + mode + "媒体")
	}
	if err = file.Sync(); err != nil {
		return "", "", err
	}
	if err = file.Close(); err != nil {
		return "", "", err
	}
	return filepath.Base(file.Name()), mimeType, nil
}

func mediaUploadKey(taskID string, index int) *string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("task-media:%s:%d", taskID, index)))
	key := hex.EncodeToString(sum[:])
	return &key
}

// storeTaskMediaFile 保存一份暂存作品。fallbackCause 非 nil 表示对象存储写入失败、
// 作品已兜底保存到本地并登记了补传任务。
func (s *Service) storeTaskMediaFile(ctx context.Context, task *model.Task, index int, path, mimeType, kind string, existing *model.Resource) (resource *model.Resource, fallbackCause error, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errors.New("暂存作品不是普通文件")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errors.New("暂存作品不是普通文件")
	}
	width, height := 0, 0
	durationMs := int64(0)
	if kind == "image" {
		config, _, err := image.DecodeConfig(file)
		if err != nil {
			// The standard library does not decode WebP/AVIF. Verify their
			// container signatures instead of trusting a response MIME header.
			head := make([]byte, 64)
			n, _ := file.ReadAt(head, 0)
			head = head[:n]
			webp := mimeType == "image/webp" && n >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP"
			avif := mimeType == "image/avif" && n >= 16 && string(head[4:8]) == "ftyp" && (strings.Contains(string(head[8:]), "avif") || strings.Contains(string(head[8:]), "avis"))
			if !webp && !avif {
				return nil, nil, fmt.Errorf("图片内容校验失败：%w", err)
			}
		}
		width, height = config.Width, config.Height
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return nil, nil, err
		}
	} else if kind == "audio" {
		durationMs, _ = measureAudioFile(path)
	} else if kind == "video" {
		if probed, probeErr := probeMediaFile(ctx, path); probeErr == nil {
			durationMs = probed.DurationMs
			width, height = probed.Width, probed.Height
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	quotaID, err := s.reserveGeneratedResourceQuota(task.UserID, info.Size())
	if err != nil {
		return nil, nil, err
	}
	committed := false
	defer func() {
		if !committed {
			s.releaseUserUploadQuota(task.UserID, quotaID)
		}
	}()
	writeObject := s.taskMediaObjectWriter(ctx, task, path, &fallbackCause)
	stored := false
	if existing == nil {
		resource, stored, err = s.storeResourceWithWriter(task.UserID, kind, "generated."+extensionFromMimeType(mimeType), mimeType, info.Size(), width, height, durationMs, file, mediaUploadKey(task.ID, index), false, writeObject, quotaID)
	} else {
		// Reuse the same object key after a failed upload; no orphan per retry.
		resource = existing
		if resource.UserID != task.UserID || resource.Size != info.Size() || resource.MimeType != mimeType {
			return nil, nil, errors.New("恢复文件与原始资源不一致")
		}
		if kind != "audio" || durationMs > 0 {
			resource.DurationMs = durationMs
		}
		if kind == "video" && width > 0 && height > 0 {
			resource.Width, resource.Height = width, height
		}
		resource.ETag, err = writeObject(resource, "generated."+extensionFromMimeType(mimeType), file)
		if err == nil {
			resource.Status, resource.Error, resource.UpdatedAt = model.ResourceStatusReady, "", time.Now()
			err = s.saveResourceWithinStorageLimit(resource, quotaID)
			if err != nil {
				cleanupErr := s.deleteStoredResourceObject(task.UserID, resource)
				resource.Status, resource.Error, resource.UpdatedAt = model.ResourceStatusFailed, err.Error(), time.Now()
				if saveErr := s.repo.SaveResource(resource); saveErr != nil {
					err = errors.Join(err, saveErr)
				}
				if cleanupErr != nil {
					err = errors.Join(err, cleanupErr)
				}
			}
		} else {
			// 保留最近一次的存储错误，管理员排查时不必只看首次失败原因。
			resource.Status, resource.Error, resource.UpdatedAt = model.ResourceStatusFailed, err.Error(), time.Now()
			if saveErr := s.repo.SaveResource(resource); saveErr != nil {
				err = errors.Join(err, fmt.Errorf("记录资源失败状态失败：%w", saveErr))
			}
		}
	}
	if err != nil {
		return nil, nil, err
	}
	if existing == nil && !stored {
		return resource, fallbackCause, nil
	}

	committed = true
	if existing != nil {
		s.invalidateStorageStatus(task.UserID)
		s.recordActivity(task.UserID, "resource", 1)
		s.maybeStartPlaybackTranscode(resource)
	}
	return resource, fallbackCause, nil
}

// storeTaskMediaObjectContext 直传对象存储。是否改存本地由 taskMediaObjectWriter
// 决定：只有平台存储失败才会兜底，并且总会登记补传任务，不会静默改变存储位置。
func (s *Service) storeTaskMediaObjectContext(ctx context.Context, resource *model.Resource, body io.Reader) (string, error) {
	setting, err := s.ossSettingForResource(resource.UserID, resource)
	if err != nil {
		return "", err
	}
	return putMediaObjectContext(ctx, s.storageSettingWithRuntimePolicy(setting), resource.ObjectKey, resource.MimeType, resource.Size, body)
}

// Cleanup is best effort only after durable completion. Expired leftovers are
// also collected on staging allocation, never by deleting resource objects.
func (s *Service) cleanupMediaCheckpointFiles(task *model.Task) {
	checkpoint, err := s.decodeMediaCheckpoint(task)
	if err != nil {
		return
	}
	for _, item := range checkpoint.Items {
		if path := s.mediaTempPath(item.TempName); path != "" {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				_ = s.log(task.UserID, task.ID, "warn", "清理作品暂存文件失败", "")
			}
		}
	}
	for _, source := range checkpoint.SourceImages {
		if path := s.mediaTempPath(source.TempName); path != "" {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				_ = s.log(task.UserID, task.ID, "warn", "清理作品暂存文件失败", "")
			}
		}
	}
}

// referencedMediaStagingNames 判断暂存文件是否仍被未完成的作品检查点引用。查询失败时
// 把所有文件都视为仍被引用：宁可多占暂存空间，也不删掉可能是唯一副本的作品。
func (s *Service) referencedMediaStagingNames() func(string) bool {
	names := map[string]bool{}
	afterID := ""
	for {
		tasks, err := s.repo.TasksWithPendingMediaCheckpoint(time.Now().Add(-mediaStagingRetainedTTL), afterID, 500)
		if err != nil {
			slog.Warn("media staging reference query failed", "error", err)
			return func(string) bool { return true }
		}
		for index := range tasks {
			checkpoint, err := s.decodeMediaCheckpoint(&tasks[index])
			if err == nil {
				for _, item := range checkpoint.Items {
					if item.TempName != "" {
						names[item.TempName] = true
					}
				}
				for _, source := range checkpoint.SourceImages {
					if source.TempName != "" {
						names[source.TempName] = true
					}
				}
			}
		}
		if len(tasks) < 500 {
			break
		}
		afterID = tasks[len(tasks)-1].ID
	}
	s.mediaStagingRefMu.Lock()
	s.mediaStagingRefNames = names
	s.mediaStagingRefAt = time.Now()
	s.mediaStagingRefMu.Unlock()
	return func(name string) bool { return names[name] }
}
