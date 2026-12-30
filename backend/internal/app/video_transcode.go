package app

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

// 播放副本转码：HEVC/H.265 原片在 Chrome/Firefox 等无法解码（<video> 黑屏），
// 上传就绪后若探测到 hvc1/hev1 且本机可用 ffmpeg，则异步转 H.264/AAC 到本地
// playback 目录，供 file 端点 variant=playback 读取。转码只作用于本地原件；
// OSS 原件不转码（避免每次上传拉取远端）。

// ErrPlaybackNotReady 表示资源没有可用的浏览器兼容播放副本（未转码/转码中/失败），
// file 端点应回退 serve 原件。
var ErrPlaybackNotReady = errors.New("播放副本尚未就绪")

const (
	playbackDirName          = "playback"
	videoCodecH264           = "h264"
	videoCodecH265           = "h265"
	videoCodecAV1            = "av1"
	videoCodecVP9            = "vp9"
	videoCodecMPEG4          = "mpeg4"
	probeMaxMoovSize         = 128 << 20
	probeMaxBoxVisits        = 4096
	probeMaxBoxDepth         = 16
	playbackPersistAttempts  = 3
	playbackTranscodeTimeout = 15 * time.Minute
	playbackLeaseTTL         = 20 * time.Minute
	playbackLeaseRenewEvery  = 5 * time.Minute
	playbackStderrLimitBytes = 64 << 10
)

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.limit > 0 && l.buf.Len() < l.limit {
		remain := l.limit - l.buf.Len()
		if len(p) > remain {
			_, _ = l.buf.Write(p[:remain])
		} else {
			_, _ = l.buf.Write(p)
		}
	}
	return len(p), nil
}

func (l *limitedBuffer) String() string {
	return l.buf.String()
}

// probeVideoCodec 解析本地 mp4 的 stsd 首个视频 sample entry fourcc，返回 h264/h265 等。
// 非 mp4 容器或解析失败返回空串（调用方按“无需转码”处理，前端仍可用原件）。
func probeVideoCodec(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || stat.Size() < 8 {
		return ""
	}
	fileSize := stat.Size()

	// 顶层 box 遍历（跳过 mdat 数据体），直接在文件上按需读取 moov 子树头部，避免把整个 moov 分配进堆内存。
	pos := int64(0)
	for visits := 0; pos < fileSize && visits < probeMaxBoxVisits; visits++ {
		boxType, size, hdrSize, err := readMP4BoxHeaderAt(f, pos)
		if err != nil || size < hdrSize || size > fileSize-pos {
			return ""
		}
		if boxType == "moov" {
			bodySize := size - hdrSize
			if size > probeMaxMoovSize || bodySize <= 0 {
				return ""
			}
			return codecFromMoovReaderAt(f, pos+hdrSize, pos+size)
		}
		pos += size
	}
	return ""
}

// readMP4BoxHeaderAt 定位文件 pos 处的 box（8/16 字节头），返回类型、总大小与头部字节数。
func readMP4BoxHeaderAt(r io.ReaderAt, pos int64) (string, int64, int64, error) {
	var hdr [16]byte
	if _, err := r.ReadAt(hdr[:8], pos); err != nil {
		return "", 0, 0, err
	}
	size := int64(binary.BigEndian.Uint32(hdr[:4]))
	boxType := string(hdr[4:8])
	hdrSize := int64(8)
	if size == 1 {
		if _, err := r.ReadAt(hdr[8:16], pos+8); err != nil {
			return "", 0, 0, err
		}
		rawSize := binary.BigEndian.Uint64(hdr[8:16])
		if rawSize < 16 || rawSize > math.MaxInt64 {
			return "", 0, 0, fmt.Errorf("invalid box size %d", rawSize)
		}
		size = int64(rawSize)
		hdrSize = 16
	}
	if size < hdrSize {
		return "", 0, 0, fmt.Errorf("invalid box size %d", size)
	}
	return boxType, size, hdrSize, nil
}

// codecFromMoov 在 moov 子树中找出所有 stsd，取首个视频 sample entry fourcc。
func codecFromMoov(moov []byte) string {
	return codecFromMoovReaderAt(bytes.NewReader(moov), 0, int64(len(moov)))
}

// codecFromMoovReaderAt 直接在 io.ReaderAt 上递归遍历 moov/trak/mdia/minf/stbl 容器并读取 stsd fourcc，
// 全程仅使用固定小栈缓冲，不把整块 moov 读入堆内存。
func codecFromMoovReaderAt(r io.ReaderAt, start, end int64) string {
	visits := 0
	var walk func(s, e int64, depth int) string
	walk = func(s, e int64, depth int) string {
		if depth > probeMaxBoxDepth {
			return ""
		}
		pos := s
		for e-pos >= 8 && visits < probeMaxBoxVisits {
			visits++
			boxType, size, hdr, err := readMP4BoxHeaderAt(r, pos)
			if err != nil || size < hdr || size > e-pos {
				return ""
			}
			bodyStart := pos + hdr
			bodyEnd := pos + size
			if boxType == "stsd" && bodyEnd-bodyStart >= 16 {
				var fourccBuf [4]byte
				if _, err := r.ReadAt(fourccBuf[:], bodyStart+12); err == nil {
					switch string(fourccBuf[:]) {
					case "avc1":
						return videoCodecH264
					case "hvc1", "hev1":
						return videoCodecH265
					case "av01":
						return videoCodecAV1
					case "vp09":
						return videoCodecVP9
					case "mp4v":
						return videoCodecMPEG4
					}
				}
			}
			switch boxType {
			case "moov", "trak", "mdia", "minf", "stbl":
				if codec := walk(bodyStart, bodyEnd, depth+1); codec != "" {
					return codec
				}
			}
			pos += size
		}
		return ""
	}
	return walk(start, end, 0)
}

// boxBodies 在 data 中递归查找类型为 want 的 box，返回其 body 起始偏移。
// 只下钻容器 box（moov/trak/mdia/minf/stbl），避免误入 sample entry 内部。
func boxBodies(data []byte, want string) []int {
	var out []int
	var walk func(start, end int)
	walk = func(start, end int) {
		pos := start
		for end-pos >= 8 {
			rawSize32 := binary.BigEndian.Uint32(data[pos : pos+4])
			boxType := string(data[pos+4 : pos+8])
			hdr := 8
			var size int
			if rawSize32 == 1 {
				if end-pos < 16 {
					return
				}
				rawSize := binary.BigEndian.Uint64(data[pos+8 : pos+16])
				hdr = 16
				if rawSize < uint64(hdr) || rawSize > uint64(end-pos) {
					return
				}
				size = int(rawSize)
			} else {
				if uint64(rawSize32) < uint64(hdr) || uint64(rawSize32) > uint64(end-pos) {
					return
				}
				size = int(rawSize32)
			}
			if boxType == want {
				out = append(out, pos+hdr)
			}
			switch boxType {
			case "moov", "trak", "mdia", "minf", "stbl":
				walk(pos+hdr, pos+size)
			}
			pos += size
		}
	}
	walk(0, len(data))
	return out
}

// maybeStartPlaybackTranscode 由上传就绪路径调用；H.265 且 ffmpeg 可用时置
// processing 并异步转码。H.264 直接标记 none，避免每次上传重复探测。
func (s *Service) maybeStartPlaybackTranscode(resource *model.Resource) {
	if resource == nil || resource.Kind != "video" {
		return
	}
	// 远端存储（OSS 等）不落本地副本：标 none 表示无需转码，前端按原生播放/直链处理，
	// 避免状态留空被当成 processing 无限轮询（markPlaybackNone 幂等）。
	if resource.Provider != "local" || resource.Status != model.ResourceStatusReady {
		if resource.Provider != "local" {
			markPlaybackNone(s, resource)
		}
		return
	}
	if resource.PlaybackStatus != "" && resource.PlaybackStatus != model.PlaybackStatusNone {
		return
	}
	// 不可转码场景（无 ffmpeg）落 none：状态为空会被前端当成 processing 无限轮询，
	// 也会让启动回填每次重试探测。none 表示"无需转码"，按原生播放处理。
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		markPlaybackNone(s, resource)
		return
	}
	src := filepath.Join(s.dataDir, "resources", filepath.FromSlash(resource.ObjectKey))
	switch probeVideoCodec(src) {
	case videoCodecH265, videoCodecMPEG4:
		// H.265 与 MPEG-4 Part 2（mp4v）Chromium/Firefox/Edge 均不能解码：
		// H.265 需转 H.264；MPEG-4 Part 2 浏览器不支持，老式/损坏文件只能转码兜底
		// （转码失败会落 failed，前端据此显示终止性错误，不再出现死循环）。
		// 原子抢占（空/none 或租约已过期 → processing）：多实例同抢时仅一个能成功持租约。
		// 先受有界队列上限约束，避免海量待转码文件在内存里堆积无界协程并提前占住租约。
		select {
		case playbackTranscodePending <- struct{}{}:
		default:
			return
		}
		owner := s.workerID
		if owner == "" {
			owner = "worker"
		}
		owner += ":" + newID()
		claimed, err := s.repo.ClaimPlaybackTranscodeWithLease(resource.ID, owner, playbackLeaseTTL)
		if err != nil || !claimed {
			<-playbackTranscodePending
			if err != nil {
				log.Printf("playback transcode claim failed: resource=%s error_type=%T", sanitizeDiagnosticIdentifier(resource.ID), err)
			}
			return
		}
		resource.PlaybackStatus = model.PlaybackStatusProcessing
		s.launchPlaybackTranscode(context.Background(), resource.UserID, resource.ID, src, owner)
	case videoCodecH264, videoCodecAV1, videoCodecVP9, "":
		// H.264 浏览器可直接解码；AV1/VP9 现代浏览器可直接解码，均不需转码；
		// 探针读不出编码（非 mp4 / moov 在尾部 / 加密容器）也无法处理 —— 均标 none，
		// 避免重复探测与前端无限轮询。
		markPlaybackNone(s, resource)
	}
}

var (
	playbackTranscodeSlots   = make(chan struct{}, 2)
	playbackTranscodePending = make(chan struct{}, 32)
)

func (s *Service) launchPlaybackTranscode(parent context.Context, userID, resourceID, src, owner string) {
	if parent == nil {
		parent = context.Background()
	}
	s.transcodeMu.Lock()
	if s.transcodeClosed {
		s.transcodeMu.Unlock()
		<-playbackTranscodePending
		s.releasePlaybackTranscodeLease(resourceID, owner)
		return
	}
	if s.transcodeCancels == nil {
		s.transcodeCancels = make(map[uint64]context.CancelFunc)
	}
	s.transcodeCancelSeq++
	token := s.transcodeCancelSeq
	tCtx, cancel := context.WithCancel(parent)
	s.transcodeCancels[token] = cancel
	s.transcodeWg.Add(1)
	s.transcodeMu.Unlock()

	go func() {
		defer func() {
			<-playbackTranscodePending
			cancel()
			s.transcodeMu.Lock()
			delete(s.transcodeCancels, token)
			s.transcodeMu.Unlock()
			s.transcodeWg.Done()
		}()
		s.runPlaybackTranscodeBounded(tCtx, cancel, userID, resourceID, src, owner)
	}()
}

func (s *Service) closePlaybackTranscodes() {
	s.transcodeMu.Lock()
	s.transcodeClosed = true
	for _, cancel := range s.transcodeCancels {
		cancel()
	}
	s.transcodeMu.Unlock()
	s.transcodeWg.Wait()
}

func (s *Service) runPlaybackTranscodeBounded(ctx context.Context, cancelJob context.CancelFunc, userID, resourceID, src, owner string) {
	renewCtx, stopRenew := context.WithCancel(ctx)
	if owner != "" {
		exited := make(chan struct{})
		defer func() { stopRenew(); <-exited }()
		// 排队等待并发槽位期间也持续续约，防止高负载下排队超时导致租约过期被其他实例抢占。
		go func() {
			defer close(exited)
			ticker := time.NewTicker(playbackLeaseRenewEvery)
			defer ticker.Stop()
			for {
				select {
				case <-renewCtx.Done():
					return
				case <-ticker.C:
					if err := s.repo.WithContext(renewCtx).RenewPlaybackTranscodeLease(resourceID, owner, playbackLeaseTTL); errors.Is(err, repository.ErrResourceObjectUnavailable) {
						// 租约已失去归属时立刻终止排队/本地转码，避免覆盖接管实例的结果。
						cancelJob()
						return
					}
				}
			}
		}()
	} else {
		stopRenew()
	}
	select {
	case playbackTranscodeSlots <- struct{}{}:
		defer func() { <-playbackTranscodeSlots }()
	case <-ctx.Done():
		s.releasePlaybackTranscodeLease(resourceID, owner)
		return
	}
	if owner != "" {
		if err := s.repo.RenewPlaybackTranscodeLease(resourceID, owner, playbackLeaseTTL); errors.Is(err, repository.ErrResourceObjectUnavailable) {
			return
		}
	}
	s.runPlaybackTranscode(ctx, userID, resourceID, src, owner)
}

// markPlaybackNone 将资源标记为无需播放副本（幂等）。写失败必须可见：空状态会被前端当成 processing 轮询。
func markPlaybackNone(s *Service, resource *model.Resource) {
	if resource.PlaybackStatus == model.PlaybackStatusNone {
		return
	}
	previous := resource.PlaybackStatus
	resource.PlaybackStatus = model.PlaybackStatusNone
	if err := persistPlaybackResource(s.repo, resource, "mark_none"); err != nil {
		resource.PlaybackStatus = previous
	}
}

// runPlaybackTranscode 转码本地原件到 playback/<id>.mp4 并回写状态（幂等按 id 重载）。
func (s *Service) runPlaybackTranscode(ctx context.Context, userID string, resourceID string, src string, owner string) {
	// 转码 goroutine 意外 panic 时把状态落 failed，避免 processing 卡死到下次重启。
	defer func() {
		if r := recover(); r != nil {
			s.persistTerminalPlayback(ctx, userID, resourceID, owner, "", fmt.Errorf("转码 panic：%v", r))
		}
	}()
	dst := filepath.Join(s.dataDir, playbackDirName, resourceID+".mp4")
	var tmpDst string
	var err error
	// 副本已存在且为 H.264（上次转码完成但回写随进程崩溃丢失）：直接置 ready 不重转。
	if probeVideoCodec(dst) != videoCodecH264 {
		tmpDst, err = runH264Transcode(ctx, src, dst)
	}
	s.persistTerminalPlayback(ctx, userID, resourceID, owner, tmpDst, err)
}

func (s *Service) persistTerminalPlayback(ctx context.Context, userID, resourceID, owner, tmpDst string, transcodeErr error) {
	defer func() {
		if tmpDst != "" {
			_ = os.Remove(tmpDst)
		}
	}()
	repo := s.repo.WithContext(ctx)
	var resource *model.Resource
	persist := func() error {
		if err := repo.RenewPlaybackTranscodeLease(resourceID, owner, playbackLeaseTTL); err != nil {
			return err
		}
		// 首次读取成功后固定对象身份，后续写库重试不能重复移动文件或改写新绑定。
		if resource == nil {
			res, err := repo.ResourceForUser(userID, resourceID)
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			resource = res
			key := resourceID + ".mp4"
			if tmpDst != "" {
				if err := os.Rename(tmpDst, filepath.Join(s.dataDir, playbackDirName, key)); err != nil {
					transcodeErr = fmt.Errorf("保存转码播放副本失败：%w", err)
				} else {
					tmpDst = ""
				}
			}
			if transcodeErr != nil {
				resource.PlaybackStatus = model.PlaybackStatusFailed
				resource.PlaybackObjectKey = ""
				resource.PlaybackError = clipText(transcodeErr.Error(), 1000)
			} else {
				resource.PlaybackStatus = model.PlaybackStatusReady
				resource.PlaybackObjectKey = key
				resource.PlaybackError = ""
			}
		}
		return repo.SaveResourcePlaybackOwned(resource, owner)
	}
	backoffs := [...]time.Duration{time.Second, 4 * time.Second, 16 * time.Second}
	for attempt := 0; ctx.Err() == nil; attempt++ {
		err := persist()
		if err == nil {
			return
		}
		if ctx.Err() != nil {
			break
		}
		if errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, repository.ErrResourceObjectUnavailable) {
			log.Printf("playback transcode persist skipped: resource=%s error=%v", resourceID, err)
			return
		}
		if attempt == len(backoffs) {
			log.Printf("playback transcode persist failed: resource=%s attempts=%d error=%v", resourceID, attempt+1, err)
			return
		}
		if sleepContext(ctx, backoffs[attempt]) != nil {
			break
		}
	}
	s.releasePlaybackTranscodeLease(resourceID, owner)
}

func (s *Service) releasePlaybackTranscodeLease(resourceID, owner string) {
	if err := s.repo.ReleasePlaybackTranscodeLease(resourceID, owner); err != nil {
		log.Printf("playback transcode release failed: resource=%s error_type=%T", sanitizeDiagnosticIdentifier(resourceID), err)
	}
}

type resourcePersister interface {
	SaveResourcePlayback(resource *model.Resource) error
}

func persistPlaybackResource(saver resourcePersister, resource *model.Resource, context string) error {
	var err error
	for attempt := 1; attempt <= playbackPersistAttempts; attempt++ {
		err = saver.SaveResourcePlayback(resource)
		if err == nil {
			return nil
		}
	}
	log.Printf("playback transcode persist failed: resource=%s context=%s attempts=%d error=%v", resource.ID, context, playbackPersistAttempts, err)
	return err
}

// runH264Transcode 用 ffmpeg 将任意输入转为 H.264/AAC mp4（faststart、yuv420p、偶数尺寸），
// 写入临时文件并由调用方在租约校验后原子替换目标路径，避免异常中止或失租覆盖。
func runH264Transcode(ctx context.Context, src string, dst string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return "", err
	}
	tmpDst := dst + ".tmp." + newID()
	keepTmp := false
	defer func() {
		if !keepTmp {
			_ = os.Remove(tmpDst)
		}
	}()

	tCtx, cancel := context.WithTimeout(ctx, playbackTranscodeTimeout)
	defer cancel()
	cmd := exec.CommandContext(tCtx, "ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-threads", "2",
		"-protocol_whitelist", safeFFmpegProtocolWhitelist,
		"-format_whitelist", safeVideoFormatWhitelist,
		"-i", src,
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "23",
		"-pix_fmt", "yuv420p", "-vf", "scale=trunc(iw/2)*2:trunc(ih/2)*2",
		"-c:a", "aac", "-b:a", "128k", "-movflags", "+faststart",
		"-f", "mp4",
		tmpDst)
	hideCommandWindow(cmd)
	stderr := &limitedBuffer{limit: playbackStderrLimitBytes}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(tCtx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("ffmpeg 转码超时（超过 %v）", playbackTranscodeTimeout)
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		log.Printf("playback transcode ffmpeg failed: src=%s err=%s", filepath.Base(src), clipText(msg, 800))
		return "", errors.New("ffmpeg 转码失败，请检查视频格式是否有效")
	}
	if probeVideoCodec(tmpDst) != videoCodecH264 {
		return "", errors.New("ffmpeg 转码输出不是有效的 H.264 播放副本")
	}
	keepTmp = true
	return tmpDst, nil
}

func clipText(s string, max int) string {
	return truncateRunes(s, max)
}

// OpenResourcePlaybackRange 打开浏览器兼容播放副本（本地 ffmpeg 转码的 H.264）。
// 仅当资源为本地存储且副本 ready 时可用；否则返回 ErrPlaybackNotReady，调用方回退原件。
func (s *Service) OpenResourcePlaybackRange(userID string, resourceID string) (*ResourceStream, error) {
	resource, err := s.repo.ResourceForUser(userID, resourceID)
	if err != nil {
		return nil, err
	}
	return s.openResourcePlaybackRange(resource)
}

func (s *Service) openResourcePlaybackRange(resource *model.Resource) (*ResourceStream, error) {
	if resource == nil || resource.Status != model.ResourceStatusReady || resource.Provider != "local" ||
		resource.PlaybackStatus != model.PlaybackStatusReady || resource.PlaybackObjectKey == "" {
		return nil, ErrPlaybackNotReady
	}
	body, err := os.Open(filepath.Join(s.dataDir, playbackDirName, filepath.FromSlash(resource.PlaybackObjectKey)))
	if err != nil {
		return nil, err
	}
	playback := *resource
	playback.MimeType = "video/mp4"
	playback.ObjectKey = filepath.Join(playbackDirName, resource.PlaybackObjectKey)
	size := int64(0)
	if st, err := body.Stat(); err == nil {
		size = st.Size()
	}
	return &ResourceStream{Resource: &playback, Body: body, StatusCode: http.StatusOK, ContentLength: size, AcceptRanges: "bytes"}, nil
}

// BackfillPlaybackTranscodes 在服务启动后扫描存量本地视频：未判定 codec 的补判定，
// H.265/MPEG-4 Part 2 触发转码、H.264 标记 none；再对旧规则遗留的 none 行做一次
// 有界重判（见 PlaybackNoneVideos）。幂等：maybeStartPlaybackTranscode 先置
// processing/none 再入库，重复扫描不会重复转码。
func (s *Service) BackfillPlaybackTranscodes() {
	s.BackfillPlaybackTranscodesContext(context.Background())
}

func (s *Service) BackfillPlaybackTranscodesContext(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	cleanupStalePlaybackTempFiles(filepath.Join(s.dataDir, playbackDirName), time.Hour)
	// 上次进程可能崩溃在转码中途（状态卡 processing），先重置为待判定。
	repo := s.repo.WithContext(ctx)
	if err := repo.ResetStuckPlaybackTranscodes(); err != nil && ctx.Err() == nil {
		log.Printf("reset stuck playback transcodes failed: %v", err)
	}
	// 按稳定顺序推进，不让仍待判定的失败项反复占据首批。
	var after *model.Resource
	for ctx.Err() == nil {
		resources, err := repo.PlaybackPendingVideosAfter(after, 20)
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("query pending playback videos failed: %v", err)
			}
			break
		}
		if len(resources) == 0 {
			break
		}
		after = &resources[len(resources)-1]
		for i := range resources {
			if ctx.Err() != nil {
				return
			}
			s.maybeStartPlaybackTranscode(&resources[i])
		}
	}
	if ctx.Err() != nil {
		return
	}
	// 旧版本曾把 H.265/MPEG-4 Part 2 误判为浏览器可播并落 none；对存量 none 行
	// 做一次有界重判（H.264 保持 none，H.265/MPEG-4 Part 2 触发转码），使 codec
	// 判定规则的变更覆盖规则变更前已导入的文件。每次启动最多重判 20 条最旧行，
	// 天然收敛且不会重复转码（claim 原子地把 none → processing）。
	legacy, err := repo.PlaybackNoneVideos(20)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("query legacy playback videos failed: %v", err)
		}
		return
	}
	for i := range legacy {
		if ctx.Err() != nil {
			return
		}
		s.maybeStartPlaybackTranscode(&legacy[i])
	}
}

func cleanupStalePlaybackTempFiles(dir string, maxAge time.Duration) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	for _, entry := range entries {
		if entry.IsDir() || !strings.Contains(entry.Name(), ".tmp.") {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, entry.Name()))
	}
}
