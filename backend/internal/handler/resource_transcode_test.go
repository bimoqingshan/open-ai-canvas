package handler

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"yingce/backend/internal/imagelimit"
)

func TestTranscodeImageToJPEGFlattensTransparency(t *testing.T) {
	var source bytes.Buffer
	if err := png.Encode(&source, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	data, err := transcodeImageToJPEG(&source)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if r, g, b, _ := decoded.At(0, 0).RGBA(); r < 0xff00 || g < 0xff00 || b < 0xff00 {
		t.Fatalf("transparent pixel became (%d, %d, %d), want white", r, g, b)
	}
}

func TestTranscodeRejectsOversizedPNGBeforeDecode(t *testing.T) {
	// 仅提供 PNG 签名和 IHDR，验证转码拒绝来自声明的尺寸，而非缺少像素数据。
	header := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR")
	header = binary.BigEndian.AppendUint32(header, 8192)
	header = binary.BigEndian.AppendUint32(header, 4097)
	header = append(header, 8, 2, 0, 0, 0)
	header = binary.BigEndian.AppendUint32(header, crc32.ChecksumIEEE(header[12:]))
	if _, err := transcodeImageToJPEG(bytes.NewReader(header)); !errors.Is(err, imagelimit.ErrTooManyPixels) {
		t.Fatalf("transcodeImageToJPEG() error = %v, want ErrTooManyPixels", err)
	}

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	if tryServeImageTranscoded(ctx, bytes.NewReader(header), "image/png", int64(len(header)), "jpeg") || ctx.Writer.Written() {
		t.Fatal("oversized PNG must leave the response untouched for original delivery")
	}
}
