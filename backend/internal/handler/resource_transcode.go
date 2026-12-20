package handler

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	// 资源可能以 PNG/WebP 存储；注册解码器供 image.DecodeConfig/Decode 使用。
	_ "golang.org/x/image/webp"
	_ "image/png"
)

// convertibleSourceSize 限制转码读取的原件大小，与电商导出的字节中转上限保持一致。
const (
	convertibleSourceSize = int64(32 * 1024 * 1024)
	// 限制解码像素上限（32MP，对应 RGBA 约 128MiB），防止超小 PNG/WebP 尺寸炸弹打爆内存。
	convertibleMaxPixels = int64(32 << 20)
)

var imageTranscodeSlots = make(chan struct{}, 4)

// imageTranscodeEligible 判断原件是否值得转码：仅 PNG/WebP 位图、大小在限制内。
func imageTranscodeEligible(mimeType string, size int64, targetFormat string) bool {
	if size <= 0 || size > convertibleSourceSize {
		return false
	}
	if targetFormat != "jpeg" {
		// Go 标准库没有 WebP 编码器；webp 目标由前端在可读字节时自行转码。
		return false
	}
	return mimeType == "image/png" || mimeType == "image/webp"
}

// transcodeImageToJPEG 把 PNG/WebP 图片字节转码为 JPEG（透明像素铺白底）。
// 先读取受限字节并经 DecodeConfig 校验像素尺寸，防止解压炸弹 OOM。
func transcodeImageToJPEG(body io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(body, convertibleSourceSize+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > convertibleSourceSize {
		return nil, errors.New("image source exceeds transcode limit")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > convertibleMaxPixels {
		return nil, errors.New("image dimensions exceed transcode pixel limit")
	}
	source, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	bounds := source.Bounds()
	// jpeg 没有透明通道，先铺白底再叠加原图，避免透明像素变成黑底。
	canvas := image.NewRGBA(bounds)
	draw.Draw(canvas, bounds, image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(canvas, bounds, source, bounds.Min, draw.Over)
	var buffer bytes.Buffer
	if err := jpeg.Encode(&buffer, canvas, &jpeg.Options{Quality: 92}); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// acquireImageTranscodeSlot acquires a transcoding slot before opening upstream streams,
// waiting briefly so bursts do not pin idle object-storage connections.
func acquireImageTranscodeSlot(ctx context.Context) (func(), bool) {
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case imageTranscodeSlots <- struct{}{}:
		return func() { <-imageTranscodeSlots }, true
	case <-ctx.Done():
		return nil, false
	case <-timer.C:
		return nil, false
	}
}

// serveImageTranscodedWithSlot transcodes when the caller already holds imageTranscodeSlots.
func serveImageTranscodedWithSlot(c *gin.Context, body io.Reader, mimeType string, size int64, targetFormat, etag, cacheControl string) bool {
	if c.Request.Method == http.MethodHead || !imageTranscodeEligible(mimeType, size, targetFormat) {
		return false
	}
	converted, err := transcodeImageToJPEG(body)
	if err != nil {
		return false
	}
	if cacheControl == "" {
		cacheControl = "private, no-store"
	}
	if etag != "" && cacheControl != "private, no-store" {
		c.Header("ETag", etag)
	}
	c.Header("Cache-Control", cacheControl)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, "image/jpeg", converted)
	return true
}

// tryServeImageTranscoded 按目标格式转码并直接输出；转码不可行或失败时返回 false，
// 由调用方回落到原交付链路（CDN/origin 重定向或原格式流）。
func tryServeImageTranscoded(c *gin.Context, body io.Reader, mimeType string, size int64, targetFormat string) bool {
	if c.Request.Method == http.MethodHead || !imageTranscodeEligible(mimeType, size, targetFormat) {
		return false
	}
	release, acquired := acquireImageTranscodeSlot(c.Request.Context())
	if !acquired {
		return false
	}
	defer release()
	return serveImageTranscodedWithSlot(c, body, mimeType, size, targetFormat, "", "private, no-store")
}
