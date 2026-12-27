package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"yingce/backend/internal/model"
)

// 媒体探测的唯一 ffprobe 入口：宽高（按显示旋转换算）、时长与容器级标签一次读出。
// 与 probeHasAudioStream 相同，二进制通过 PATH 查找 ffprobe；未安装时调用方按“未知”降级。

const (
	// mediaProbeTimeout 是单次 ffprobe 的上限；探测只读容器头，正常远小于该值。
	mediaProbeTimeout = 20 * time.Second
	// mediaProbeMaxDimension 过滤损坏容器报出的离谱尺寸，避免把垃圾值写进资源。
	mediaProbeMaxDimension = 16384
	// mediaProbeRemoteHeadBytes 是对象存储资源探测时下载的文件头上限。moov 在文件头（faststart）
	// 的视频足够探测；moov 在文件尾的视频会探测失败并保持尺寸未知，不为补尺寸下载整段视频。
	mediaProbeRemoteHeadBytes int64 = 8 << 20
	// mediaProbeRemoteReadTimeout 防止对象存储读取卡住时占住请求或回填任务。
	mediaProbeRemoteReadTimeout = 60 * time.Second

	// 限制所有本地 ffmpeg/ffprobe 调用仅允许读取本地 file 协议及白名单容器格式，
	// 防止恶意视频/播放列表通过外部引用绕过 Go 侧出站 SSRF 防护。
	safeFFmpegProtocolWhitelist   = "file"
	safeMediaProbeFormatWhitelist = "mov,mp4,m4a,3gp,3g2,mj2,matroska,webm,ogg,mp3,wav,flac,aac,aiff,amr,ac3,caf,image2,png_pipe,jpeg_pipe,webp_pipe,gif,bmp_pipe"
	safeVideoFormatWhitelist      = "mov,mp4,m4a,3gp,3g2,mj2,matroska,webm,ogg"
	safeAudioVideoFormatWhitelist = "mov,mp4,m4a,3gp,3g2,mj2,matroska,webm,ogg,mp3,wav,flac,aac,aiff,amr,ac3,caf"
	safeRenderFormatWhitelist     = "lavfi,mov,mp4,m4a,3gp,3g2,mj2,matroska,webm,ogg,mp3,wav,flac,aac,aiff,amr,ac3,caf,image2,png_pipe,jpeg_pipe,webp_pipe,gif,bmp_pipe"
)

// errMediaProbeUnavailable 表示宿主机没有 ffprobe；它不代表媒体损坏。
var errMediaProbeUnavailable = errors.New("媒体探测依赖未安装（需要 ffprobe）")

// mediaProbeInfo 是 ffprobe 对一个本地媒体文件的探测结果。没有视频流（纯音频）时宽高为 0；
// Tags 是容器级（format）标签，键保持 ffprobe 输出的原样大小写。
type mediaProbeInfo struct {
	Width      int
	Height     int
	DurationMs int64
	HasAudio   bool
	Tags       map[string]string
}

func mediaProbeAvailable() bool {
	_, err := exec.LookPath("ffprobe")
	return err == nil
}

// probeMediaFile 运行一次 ffprobe。ctx 取消或超过 mediaProbeTimeout 时终止子进程。
func probeMediaFile(ctx context.Context, path string) (mediaProbeInfo, error) {
	if strings.TrimSpace(path) == "" {
		return mediaProbeInfo{}, errors.New("媒体路径为空")
	}
	bin, err := exec.LookPath("ffprobe")
	if err != nil {
		return mediaProbeInfo{}, errMediaProbeUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, mediaProbeTimeout)
	defer cancel()
	select {
	case ffmpegProcessSlots <- struct{}{}:
		defer func() { <-ffmpegProcessSlots }()
	case <-ctx.Done():
		return mediaProbeInfo{}, fmt.Errorf("等待媒体探测槽位超时：%w", ctx.Err())
	}
	output, err := hideCommandWindow(exec.CommandContext(ctx, bin,
		"-v", "error",
		"-protocol_whitelist", safeFFmpegProtocolWhitelist,
		"-format_whitelist", safeMediaProbeFormatWhitelist,
		"-show_entries", "stream=codec_type,width,height:stream_side_data_list:format=duration:format_tags",
		"-of", "json", path)).Output()
	if err != nil {
		return mediaProbeInfo{}, fmt.Errorf("媒体探测失败：%w", err)
	}
	return parseMediaProbeOutput(output)
}

// parseMediaProbeOutput 解析 ffprobe 的 JSON 输出。显示旋转 ±90° 的视频交换宽高，
// 与 ffmpeg 默认 autorotate 后实际参与滤镜的画面一致。
func parseMediaProbeOutput(raw []byte) (mediaProbeInfo, error) {
	var document struct {
		Streams []struct {
			CodecType    string `json:"codec_type"`
			Width        int    `json:"width"`
			Height       int    `json:"height"`
			SideDataList []struct {
				Rotation *float64 `json:"rotation"`
			} `json:"side_data_list"`
		} `json:"streams"`
		Format struct {
			Duration string            `json:"duration"`
			Tags     map[string]string `json:"tags"`
		} `json:"format"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		return mediaProbeInfo{}, fmt.Errorf("媒体探测结果无效：%w", err)
	}
	info := mediaProbeInfo{Tags: document.Format.Tags}
	seenVideo := false
	for _, stream := range document.Streams {
		if stream.CodecType == "audio" {
			info.HasAudio = true
			continue
		}
		if seenVideo || (stream.CodecType != "" && stream.CodecType != "video") {
			continue
		}
		seenVideo = true
		if stream.Width > 0 && stream.Height > 0 && stream.Width <= mediaProbeMaxDimension && stream.Height <= mediaProbeMaxDimension {
			info.Width, info.Height = stream.Width, stream.Height
			for _, side := range stream.SideDataList {
				if side.Rotation != nil && int(math.Abs(math.Round(*side.Rotation)))%180 == 90 {
					info.Width, info.Height = info.Height, info.Width
					break
				}
			}
		}
	}
	if seconds, err := strconv.ParseFloat(strings.TrimSpace(document.Format.Duration), 64); err == nil && seconds > 0 && !math.IsNaN(seconds) && !math.IsInf(seconds, 0) {
		info.DurationMs = int64(math.Ceil(seconds * 1000))
	}
	return info, nil
}

// probeMediaDurationMs 只取时长；探测不可用或失败时返回 0（按秒结算会转人工或回退上游用量）。
func probeMediaDurationMs(path string) int64 {
	info, err := probeMediaFile(context.Background(), path)
	if err != nil {
		return 0
	}
	return info.DurationMs
}

// mediaProbeTag 按大小写不敏感读取容器标签；mp4 的 mdta 键与 Matroska 标签大小写不一。
func mediaProbeTag(tags map[string]string, key string) string {
	if value, ok := tags[key]; ok {
		return value
	}
	for name, value := range tags {
		if strings.EqualFold(name, key) {
			return value
		}
	}
	return ""
}

var probeStoredResourceMediaFn = (*Service).probeStoredResourceMediaImpl

// StubStoredResourceMediaDurationForTest overrides stored-resource probing in cross-package tests.
func StubStoredResourceMediaDurationForTest(t interface {
	Helper()
	Cleanup(func())
}, durationMs int64) {
	if !testing.Testing() {
		panic("StubStoredResourceMediaDurationForTest is test-only")
	}
	t.Helper()
	previous := probeStoredResourceMediaFn
	probeStoredResourceMediaFn = func(_ *Service, _ context.Context, _ *model.Resource) (mediaProbeInfo, error) {
		return mediaProbeInfo{DurationMs: durationMs}, nil
	}
	t.Cleanup(func() {
		probeStoredResourceMediaFn = previous
	})
}

// probeStoredResourceMedia 探测已保存资源：本地存储直接读文件；对象存储只下载文件头
// （mediaProbeRemoteHeadBytes），并在读取卡住时由看门狗关闭读取流。
func (s *Service) probeStoredResourceMedia(ctx context.Context, resource *model.Resource) (mediaProbeInfo, error) {
	return probeStoredResourceMediaFn(s, ctx, resource)
}

func (s *Service) probeStoredResourceMediaImpl(ctx context.Context, resource *model.Resource) (mediaProbeInfo, error) {
	if resource == nil || resource.Status != model.ResourceStatusReady || strings.TrimSpace(resource.ObjectKey) == "" {
		return mediaProbeInfo{}, errors.New("资源未就绪")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if resource.Provider == "local" {
		localPath := filepath.Join(s.dataDir, "resources", filepath.FromSlash(resource.ObjectKey))
		if mediaProbeAvailable() {
			return probeMediaFile(ctx, localPath)
		}
		if f, openErr := os.Open(localPath); openErr == nil {
			defer f.Close()
			if stat, statErr := f.Stat(); statErr == nil && stat.Size() > 0 {
				if durationMs, ok := probeMP4DurationMs(f, stat.Size()); ok && durationMs > 0 {
					return mediaProbeInfo{DurationMs: durationMs}, nil
				}
			}
		}
		return mediaProbeInfo{}, errMediaProbeUnavailable
	}
	if !mediaProbeAvailable() {
		if durationMs, ok := s.probeRemoteMP4DurationMs(ctx, resource); ok && durationMs > 0 {
			return mediaProbeInfo{DurationMs: durationMs}, nil
		}
		return mediaProbeInfo{}, errMediaProbeUnavailable
	}
	stream, err := s.openResourceRangeContext(ctx, resource.UserID, resource, fmt.Sprintf("bytes=0-%d", mediaProbeRemoteHeadBytes-1))
	if err != nil {
		return mediaProbeInfo{}, err
	}
	var stalled atomic.Bool
	watchdog := time.AfterFunc(mediaProbeRemoteReadTimeout, func() {
		stalled.Store(true)
		_ = stream.Body.Close()
	})
	defer watchdog.Stop()
	defer stream.Body.Close()
	file, err := os.CreateTemp("", "yingce-probe-*")
	if err != nil {
		return mediaProbeInfo{}, err
	}
	defer os.Remove(file.Name())
	_, copyErr := io.Copy(file, io.LimitReader(stream.Body, mediaProbeRemoteHeadBytes))
	closeErr := file.Close()
	if copyErr != nil {
		if stalled.Load() {
			return mediaProbeInfo{}, errors.New("读取媒体文件头超时")
		}
		return mediaProbeInfo{}, copyErr
	}
	if closeErr != nil {
		return mediaProbeInfo{}, closeErr
	}
	info, probeErr := probeMediaFile(ctx, file.Name())
	if probeErr != nil && resource.Size > mediaProbeRemoteHeadBytes {
		if durationMs, ok := s.probeRemoteMP4DurationMs(ctx, resource); ok && durationMs > 0 {
			return mediaProbeInfo{DurationMs: durationMs}, nil
		}
	}
	return info, probeErr
}

type resourceRangeReaderAt struct {
	svc      *Service
	ctx      context.Context
	resource *model.Resource
	cacheOff int64
	cache    []byte
	fetches  int
	maxFetch int
}

func (r *resourceRangeReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if off < 0 || off >= r.resource.Size {
		return 0, io.EOF
	}
	want := int64(len(p))
	if off+want > r.resource.Size {
		want = r.resource.Size - off
	}
	if len(r.cache) > 0 && off >= r.cacheOff && off+want <= r.cacheOff+int64(len(r.cache)) {
		n := copy(p[:want], r.cache[off-r.cacheOff:])
		if n < len(p) {
			return n, io.EOF
		}
		return n, nil
	}
	if r.fetches >= r.maxFetch {
		return 0, errors.New("mp4 probe exceeded range fetch limit")
	}
	r.fetches++
	fetchLen := max(want, int64(64<<10))
	if off+fetchLen > r.resource.Size {
		fetchLen = r.resource.Size - off
	}
	stream, err := r.svc.openResourceRangeContext(r.ctx, r.resource.UserID, r.resource, fmt.Sprintf("bytes=%d-%d", off, off+fetchLen-1))
	if err != nil {
		return 0, err
	}
	chunk, readErr := io.ReadAll(io.LimitReader(stream.Body, fetchLen))
	_ = stream.Body.Close()
	if readErr != nil {
		return 0, readErr
	}
	if len(chunk) == 0 {
		return 0, io.EOF
	}
	r.cacheOff = off
	r.cache = chunk
	n := copy(p[:want], chunk)
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (s *Service) probeRemoteMP4DurationMs(ctx context.Context, resource *model.Resource) (int64, bool) {
	if s == nil || resource == nil || resource.Size <= 0 {
		return 0, false
	}
	reader := &resourceRangeReaderAt{
		svc:      s,
		ctx:      ctx,
		resource: resource,
		maxFetch: 16,
	}
	return probeMP4DurationMs(reader, resource.Size)
}
