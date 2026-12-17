package protocol

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
)

func TestInspectPluginPackageRejectsZipBombTotalUncompressedSize(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	manifest := `{"apiVersion":"yingce.plugin/v1","id":"com.example.bomb","name":"Bomb","version":"1.0.0","contributes":{"canvasNodes":[{"id":"com.example.bomb/node","label":"Node","defaultTitle":"Node","defaultSize":{"width":320,"height":200},"schema":{},"renderer":"declarative"}]}}`
	mw, err := zw.Create("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mw.Write([]byte(manifest)); err != nil {
		t.Fatal(err)
	}

	// Each entry is 15 MiB (< 16 MiB per-file limit), 9 entries = 135 MiB (> 128 MiB cumulative limit).
	chunk := bytes.Repeat([]byte("A"), 15<<20)
	for _, name := range []string{
		"backend/p1.bin", "backend/p2.bin", "backend/p3.bin",
		"backend/p4.bin", "backend/p5.bin", "backend/p6.bin",
		"backend/p7.bin", "backend/p8.bin", "backend/p9.bin",
	} {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	_, err = ParsePluginPackage(buf.Bytes())
	if err == nil || !strings.Contains(err.Error(), "total uncompressed size") {
		t.Fatalf("ParsePluginPackage err = %v, want total uncompressed size error", err)
	}
}

func TestInterpolateManifestStringDoesNotRescanSubstitutedPlaceholders(t *testing.T) {
	env := map[string]any{
		"request": map[string]any{
			"model": "{{request.model}}",
			"extra": map[string]any{
				"nested": "{{secret.token}}",
			},
		},
		"secret": map[string]any{
			"token": "TOP_SECRET",
		},
	}

	selfRef := interpolateManifestString("prefix/{{request.model}}/suffix", env)
	if selfRef != "prefix/{{request.model}}/suffix" {
		t.Fatalf("self-referential interpolation = %q, want single-pass literal substitution", selfRef)
	}

	secondOrder := interpolateManifestString("val={{request.extra.nested}}", env)
	if secondOrder != "val={{secret.token}}" {
		t.Fatalf("second-order interpolation = %q, want {{secret.token}} unexpanded", secondOrder)
	}
}
