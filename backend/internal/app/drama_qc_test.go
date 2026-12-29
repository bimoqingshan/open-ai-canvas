package app

import (
	"bytes"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDramaGeneratedVideoQualityAndTailSelection(t *testing.T) {
	requireFFmpegTools(t)
	service := newResourceTestService(t)
	const owner = "quality-owner"
	for _, c := range []struct {
		name, filter string
		expected     int
		issue        string
	}{
		{"black", "color=black:s=96x96:r=15:d=2", 3, "全黑"},
		{"static", "color=red:s=96x96:r=15:d=2", 3, "静止"},
		{"short", "testsrc2=s=96x96:r=15:d=2", 6, "明显短于"},
		{"black ending", "testsrc2=s=96x96:r=15:d=2,drawbox=enable='gte(t,1.7)':color=black:t=fill", 3, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "sample.mp4")
			if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", c.filter, "-c:v", "libx264", "-pix_fmt", "yuv420p", path).CombinedOutput(); err != nil {
				t.Fatalf("fixture: %v %s", err, out)
			}
			video, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			resource, err := service.UploadResourceFile(owner, "sample.mp4", int64(len(video)), "video", 96, 96, 0, bytes.NewReader(video))
			if err != nil {
				t.Fatal(err)
			}
			frame, err := service.extractDramaTailFrame(owner, resource.ID, 0, c.expected)
			if c.issue != "" {
				if err == nil || !strings.Contains(err.Error(), c.issue) || frame != "" {
					t.Fatalf("want %s, got %q %v", c.issue, frame, err)
				}
				if frame, err = service.extractDramaTailFrame(owner, resource.ID, 0, 0); err != nil || frame == "" {
					t.Fatalf("manual acceptance: %q %v", frame, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			checkFrame := func(id string, wantBlack bool) {
				_, body, err := service.OpenResource(owner, id)
				if err != nil {
					t.Fatal(err)
				}
				defer body.Close()
				img, err := png.Decode(body)
				if err != nil {
					t.Fatal(err)
				}
				r, g, b, _ := img.At(30, 45).RGBA()
				if black := r+g+b < 3*256*10; black != wantBlack {
					t.Fatalf("black=%v want %v", black, wantBlack)
				}
			}
			checkFrame(frame, false)
			exact, err := service.extractDramaTailFrame(owner, resource.ID, 1900, c.expected)
			if err != nil {
				t.Fatal(err)
			}
			checkFrame(exact, true)
		})
	}
}
