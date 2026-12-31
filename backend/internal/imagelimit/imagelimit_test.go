package imagelimit

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"testing"
)

func pngHeaderOnly(width, height uint32) []byte {
	const pngSignature = "\x89PNG\r\n\x1a\n"
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], width)
	binary.BigEndian.PutUint32(ihdr[4:8], height)
	ihdr[8] = 8
	ihdr[9] = 2
	var out bytes.Buffer
	out.WriteString(pngSignature)
	_ = binary.Write(&out, binary.BigEndian, uint32(len(ihdr)))
	out.WriteString("IHDR")
	out.Write(ihdr)
	crc := crc32.NewIEEE()
	crc.Write([]byte("IHDR"))
	crc.Write(ihdr)
	_ = binary.Write(&out, binary.BigEndian, crc.Sum32())
	return out.Bytes()
}

func TestDecodeLimitedRejectsOversizedPixelsFromHeader(t *testing.T) {
	raw := pngHeaderOnly(20000, 20000)
	_, _, err := DecodeLimited(bytes.NewReader(raw), 0, MaxPixels)
	if !errors.Is(err, ErrTooManyPixels) {
		t.Fatalf("DecodeLimited() error = %v, want ErrTooManyPixels", err)
	}
}

func TestDecodeLimitedRejectsOversizedBytes(t *testing.T) {
	_, _, err := DecodeLimited(bytes.NewReader(make([]byte, 33)), 32, MaxPixels)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("DecodeLimited() error = %v, want ErrTooLarge", err)
	}
}

func TestDecodeLimitedAcceptsSmallPNG(t *testing.T) {
	source := image.NewRGBA(image.Rect(0, 0, 2, 2))
	source.SetRGBA(0, 0, color.RGBA{R: 255, A: 255})
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, source); err != nil {
		t.Fatal(err)
	}
	decoded, format, err := DecodeLimited(bytes.NewReader(encoded.Bytes()), int64(encoded.Len()), 4)
	if err != nil {
		t.Fatalf("DecodeLimited() error = %v", err)
	}
	if format != "png" || decoded.Bounds().Dx() != 2 || decoded.Bounds().Dy() != 2 {
		t.Fatalf("DecodeLimited() = %s %v", format, decoded.Bounds())
	}
}

func TestDecodeLimitedRejectsMismatchedDimensions(t *testing.T) {
	// GIF 的画布可以比首帧大，能用真实解码器验证声明尺寸与解码结果的一致性。
	frame := image.NewPaletted(image.Rect(0, 0, 1, 1), color.Palette{color.Black, color.White})
	var encoded bytes.Buffer
	if err := gif.EncodeAll(&encoded, &gif.GIF{
		Image: []*image.Paletted{frame}, Delay: []int{0},
		Config: image.Config{Width: 2, Height: 2, ColorModel: frame.Palette},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := DecodeLimited(&encoded, int64(encoded.Len()), MaxPixels); err == nil {
		t.Fatal("accepted 1x1 frame for a declared 2x2 image")
	}
}

func TestValidateConfigRejectsNonPositiveAndOversized(t *testing.T) {
	if err := ValidateConfig(0, 10, MaxPixels); err == nil {
		t.Fatal("zero width must be rejected")
	}
	if err := ValidateConfig(10, 0, MaxPixels); err == nil {
		t.Fatal("zero height must be rejected")
	}
	if err := ValidateConfig(20000, 20000, MaxPixels); !errors.Is(err, ErrTooManyPixels) {
		t.Fatalf("ValidateConfig(20000, 20000) error = %v, want ErrTooManyPixels", err)
	}
	maxInt := int(^uint(0) >> 1)
	if err := ValidateConfig(maxInt, maxInt, MaxPixels); !errors.Is(err, ErrTooManyPixels) {
		t.Fatalf("ValidateConfig(maxInt, maxInt) error = %v, want ErrTooManyPixels", err)
	}
	if err := ValidateConfig(1000, 1000, MaxPixels); err != nil {
		t.Fatalf("ValidateConfig(1000, 1000) error = %v", err)
	}
}
