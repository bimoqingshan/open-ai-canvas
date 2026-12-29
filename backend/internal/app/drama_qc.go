package app

import (
	"context"
	"fmt"
	"image"
	_ "image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// dramaFrameMetrics 是单帧画面的零依赖本地画质指标（亮度、对比度、锐度）。
type dramaFrameMetrics struct {
	meanLuma  float64
	lumaStd   float64
	sharpness float64
	thumb     []float64 // 16x16 灰度降采样，用于帧间变化度检测
}

func analyzeDramaPNGFrame(path string) (dramaFrameMetrics, error) {
	file, err := os.Open(path)
	if err != nil {
		return dramaFrameMetrics{}, err
	}
	defer file.Close()
	img, _, err := image.Decode(file)
	if err != nil {
		return dramaFrameMetrics{}, err
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 2 || h <= 2 {
		return dramaFrameMetrics{}, fmt.Errorf("frame too small: %dx%d", w, h)
	}
	// 采样网格，最多约 120x120，兼顾速度与精度。
	stepX := max(1, w/120)
	stepY := max(1, h/120)
	gw := (w + stepX - 1) / stepX
	gh := (h + stepY - 1) / stepY
	gray := make([]float64, gw*gh)
	var sum, sumSq float64
	for gy := 0; gy < gh; gy++ {
		py := bounds.Min.Y + min(h-1, gy*stepY)
		for gx := 0; gx < gw; gx++ {
			px := bounds.Min.X + min(w-1, gx*stepX)
			r, g, b, _ := img.At(px, py).RGBA()
			luma := (0.299*float64(r>>8) + 0.587*float64(g>>8) + 0.114*float64(b>>8))
			gray[gy*gw+gx] = luma
			sum += luma
			sumSq += luma * luma
		}
	}
	total := float64(len(gray))
	mean := sum / total
	variance := math.Max(0, sumSq/total-mean*mean)

	// 拉普拉斯方差近似（3x3 中心差分能量）衡量锐度，过滤运动模糊帧。
	var lapSum, lapSq float64
	lapCount := 0.0
	for gy := 1; gy < gh-1; gy++ {
		for gx := 1; gx < gw-1; gx++ {
			c := gray[gy*gw+gx]
			lap := 4*c - gray[(gy-1)*gw+gx] - gray[(gy+1)*gw+gx] - gray[gy*gw+(gx-1)] - gray[gy*gw+(gx+1)]
			lapSum += lap
			lapSq += lap * lap
			lapCount++
		}
	}
	sharpness := 0.0
	if lapCount > 0 {
		lapMean := lapSum / lapCount
		sharpness = math.Max(0, lapSq/lapCount-lapMean*lapMean)
	}

	// 16x16 灰度缩略图，供帧间运动幅度检测。
	const thumbN = 16
	thumb := make([]float64, thumbN*thumbN)
	for ty := 0; ty < thumbN; ty++ {
		gy := min(gh-1, ty*gh/thumbN)
		for tx := 0; tx < thumbN; tx++ {
			gx := min(gw-1, tx*gw/thumbN)
			thumb[ty*thumbN+tx] = gray[gy*gw+gx]
		}
	}

	return dramaFrameMetrics{
		meanLuma:  mean,
		lumaStd:   math.Sqrt(variance),
		sharpness: sharpness,
		thumb:     thumb,
	}, nil
}

func dramaFrameDiff(a, b []float64) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var diff float64
	for i := range a {
		diff += math.Abs(a[i] - b[i])
	}
	return diff / float64(len(a))
}

// 共用尾帧任务的超时和 FFmpeg 进程配额。输入仅限已下载的本地视频。
func dramaExtractFrames(ctx context.Context, ffmpegBin string, args ...string) error {
	flags := []string{"-hide_banner", "-loglevel", "error", "-threads", "2", "-protocol_whitelist", safeFFmpegProtocolWhitelist, "-format_whitelist", safeVideoFormatWhitelist}
	cmd := exec.CommandContext(ctx, ffmpegBin, append(flags, args...)...)
	hideCommandWindow(cmd)
	tail := newTailBuffer(64 << 10)
	cmd.Stderr = tail
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(tail.String())
		if detail == "" {
			detail = err.Error()
		}
		return fmt.Errorf("视频抽帧失败：%s", clipText(detail, 400))
	}
	return nil
}

// 自然片尾在最后 0.6 秒内按清晰度和时间选帧。剪辑切点严格使用最后一个可见帧。
func pickBestDramaTailFrame(ctx context.Context, ffmpegBin, input, dir string, contentDurationMs int64) (string, error) {
	if contentDurationMs > 0 {
		end := strconv.FormatFloat(float64(contentDurationMs)/1000, 'f', 3, 64)
		filter := "trim=end=" + end + ",tpad=stop_mode=clone:stop=-1,trim=start=" + end
		output := filepath.Join(dir, "tail.png")
		return output, dramaExtractFrames(ctx, ffmpegBin, "-i", input, "-vf", filter, "-frames:v", "1", "-an", "-update", "1", "-y", output)
	}
	pattern := filepath.Join(dir, "tail-%02d.png")
	if err := dramaExtractFrames(ctx, ffmpegBin, "-sseof", "-0.6", "-i", input, "-vf", "fps=10:round=up", "-frames:v", "6", "-an", "-y", pattern); err != nil {
		return "", err
	}
	best := ""
	bestScore := -1.0
	for i := 1; i <= 6; i++ {
		path := fmt.Sprintf(pattern, i)
		frame, err := analyzeDramaPNGFrame(path)
		if os.IsNotExist(err) && i > 1 {
			break
		}
		if err != nil {
			return "", err
		}
		score := (frame.sharpness + 1) * (1 + 0.06*float64(i))
		if frame.lumaStd < 4 {
			score *= 0.05
		}
		if frame.meanLuma < 8 {
			score *= 0.05
		}
		if score > bestScore {
			best, bestScore = path, score
		}
	}
	return best, nil
}

func inspectDramaVideoQC(ctx context.Context, ffmpegBin, input, dir string, durationMs int64, expectedSeconds int) error {
	if durationMs <= 0 {
		return fmt.Errorf("未能读取视频时长")
	}
	if expectedSeconds >= 3 && durationMs < int64(expectedSeconds)*400 {
		return fmt.Errorf("视频仅 %.1f 秒，明显短于目标 %d 秒", float64(durationMs)/1000, expectedSeconds)
	}
	var frames [3]dramaFrameMetrics
	allBlack := true
	maxDiff := 0.0
	for i, fraction := range []float64{0.15, 0.50, 0.85} {
		path := filepath.Join(dir, fmt.Sprintf("qc-%d.png", i))
		at := strconv.FormatFloat(float64(durationMs)*fraction/1000, 'f', 3, 64)
		if err := dramaExtractFrames(ctx, ffmpegBin, "-ss", at, "-i", input, "-frames:v", "1", "-vf", "scale=256:256", "-an", "-y", path); err != nil {
			return err
		}
		frame, err := analyzeDramaPNGFrame(path)
		if err != nil {
			return err
		}
		allBlack = allBlack && frame.meanLuma < 10 && frame.lumaStd < 4
		for _, prev := range frames[:i] {
			maxDiff = max(maxDiff, dramaFrameDiff(prev.thumb, frame.thumb))
		}
		frames[i] = frame
	}
	if allBlack {
		return fmt.Errorf("视频采样画面全黑")
	}
	if maxDiff < 0.8 {
		return fmt.Errorf("视频采样画面几乎静止")
	}
	return nil
}
