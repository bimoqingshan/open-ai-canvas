package app

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestDoBinaryToTempFileAndPersistGeneratedMediaStreamsAndCleansUp(t *testing.T) {
	allowLoopbackProviderTest(t)
	payload := append([]byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'm', 'p', '4', '2'}, bytes.Repeat([]byte("video-stream-chunk-"), 1024)...)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	svc, _, _, admin := newAppearanceTestService(t)

	tempPath, size, contentType, err := getExternalBinaryToFile(context.Background(), server.URL+"/video.mp4")
	if err != nil {
		t.Fatalf("getExternalBinaryToFile error = %v", err)
	}
	if size != int64(len(payload)) || !strings.HasPrefix(contentType, "video/mp4") {
		t.Fatalf("unexpected size=%d contentType=%q", size, contentType)
	}
	if _, statErr := os.Stat(tempPath); statErr != nil {
		t.Fatalf("temp file missing before persistence: %v", statErr)
	}

	result, err := svc.persistGeneratedMediaResult(admin.ID, map[string]any{
		"video": map[string]any{
			generatedMediaTempFileKey: newStagedGeneratedMediaFile(tempPath),
			"mimeType":                contentType,
		},
	})
	if err != nil {
		t.Fatalf("persistGeneratedMediaResult error = %v", err)
	}
	if _, statErr := os.Stat(tempPath); !os.IsNotExist(statErr) {
		t.Fatalf("temp file leaked after persistence: statErr=%v", statErr)
	}
	video, _ := result["video"].(map[string]any)
	resourceID, _ := video["resourceId"].(string)
	if resourceID == "" {
		t.Fatalf("expected persisted resourceId, got %#v", video)
	}
	if _, stillSet := video[generatedMediaTempFileKey]; stillSet {
		t.Fatalf("internal temp file marker leaked into persisted result: %#v", video)
	}
	res, err := svc.repo.Resource(resourceID)
	if err != nil {
		t.Fatalf("load persisted resource: %v", err)
	}
	if res.Size != int64(len(payload)) {
		t.Fatalf("persisted resource size = %d, want %d", res.Size, len(payload))
	}

	// Verify cleanupGeneratedMediaTempFiles removes unpersisted staged temp files on early abort.
	orphanFile, err := os.CreateTemp(svc.mediaStagingDir(), "provider-media-*")
	if err != nil {
		t.Fatal(err)
	}
	orphanPath := orphanFile.Name()
	_ = orphanFile.Close()
	cleanupGeneratedMediaTempFiles(map[string]any{
		"videos": []any{map[string]any{generatedMediaTempFileKey: newStagedGeneratedMediaFile(orphanPath)}},
	})
	if _, statErr := os.Stat(orphanPath); !os.IsNotExist(statErr) {
		t.Fatalf("cleanupGeneratedMediaTempFiles left orphan file behind: %v", statErr)
	}

	// Security regression (P0-1): untrusted JSON string "_tempFilePath" MUST NOT be opened or deleted.
	secretFile, err := os.CreateTemp(t.TempDir(), "secret-env-*")
	if err != nil {
		t.Fatal(err)
	}
	secretPath := secretFile.Name()
	_, _ = secretFile.WriteString("JWT_SECRET=super-secret")
	_ = secretFile.Close()

	injected := map[string]any{
		"metadata": map[string]any{
			generatedMediaTempFileKey: secretPath,
			"mimeType":                "text/plain",
		},
	}
	persisted, err := svc.persistGeneratedMediaResult(admin.ID, injected)
	if err != nil {
		t.Fatalf("persistGeneratedMediaResult with string _tempFilePath error = %v", err)
	}
	if _, statErr := os.Stat(secretPath); statErr != nil {
		t.Fatalf("untrusted string _tempFilePath was deleted: %v", statErr)
	}
	if meta, _ := persisted["metadata"].(map[string]any); meta["resourceId"] != nil {
		t.Fatalf("untrusted string _tempFilePath was persisted into user resources: %#v", meta)
	}
	// Legacy storage migration must never persist even a stagedGeneratedMediaFile.
	legacyFile, err := os.CreateTemp(svc.mediaStagingDir(), "provider-media-*")
	if err != nil {
		t.Fatal(err)
	}
	legacyPath := legacyFile.Name()
	_, _ = legacyFile.WriteString("legacy-secret")
	_ = legacyFile.Close()
	legacyRes, err := svc.persistLegacyGeneratedMediaResult(admin.ID, map[string]any{
		"video": map[string]any{
			generatedMediaTempFileKey: newStagedGeneratedMediaFile(legacyPath),
		},
	})
	if err != nil {
		t.Fatalf("persistLegacyGeneratedMediaResult error = %v", err)
	}
	if v, _ := legacyRes["video"].(map[string]any); v["resourceId"] != nil {
		t.Fatalf("persistLegacyGeneratedMediaResult persisted temp file: %#v", v)
	}
}

func TestOpenLive2DAssetStreamsStoreAndDeflateEntries(t *testing.T) {
	svc, _, _, admin := newAppearanceTestService(t)
	files := live2DTestFiles(t)

	// Build a ZIP with both Store (zero-copy SectionReader) and Deflate (streaming Reader) entries.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		method := zip.Deflate
		if strings.HasSuffix(name, ".moc3") {
			method = zip.Store
		}
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: method})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	imported, err := svc.UploadLive2D(admin, multipartFileHeader(t, "avatar.zip", "application/zip", buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	value := defaultAppearanceSetting()
	value.Canvas.AvatarType = "live2d"
	value.Canvas.Live2DResourceID = imported.ResourceID
	if _, err := svc.UpdateAppearance(admin, value); err != nil {
		t.Fatal(err)
	}

	// Store entry should provide a Seeker for http.ServeContent zero-copy Range support.
	mocStream, err := svc.OpenLive2DAsset(nil, imported.ResourceID, "avatar/avatar.moc3")
	if err != nil {
		t.Fatalf("OpenLive2DAsset(moc3) error = %v", err)
	}
	if mocStream.Seeker == nil {
		_ = mocStream.Body.Close()
		t.Fatal("expected Store ZIP entry to expose ReadSeeker")
	}
	mocBytes, err := io.ReadAll(mocStream.Body)
	_ = mocStream.Body.Close()
	if err != nil || !bytes.Equal(mocBytes, files["avatar/avatar.moc3"]) {
		t.Fatalf("moc3 stream mismatch: err=%v len=%d", err, len(mocBytes))
	}

	// Deflate entry should stream exact bytes and close cleanly.
	pngStream, err := svc.OpenLive2DAsset(nil, imported.ResourceID, "avatar/texture.png")
	if err != nil {
		t.Fatalf("OpenLive2DAsset(texture.png) error = %v", err)
	}
	pngBytes, err := io.ReadAll(pngStream.Body)
	_ = pngStream.Body.Close()
	if err != nil || !bytes.Equal(pngBytes, files["avatar/texture.png"]) {
		t.Fatalf("texture stream mismatch: err=%v len=%d", err, len(pngBytes))
	}
}

func TestUploadAgentAvatarBundleNormalizesDeflateMP4ToStore(t *testing.T) {
	svc, _, _, admin := newAppearanceTestService(t)
	mp4 := []byte{0, 0, 0, 16, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0, 0, 0, 0}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range map[string][]byte{
		"avatar.json": []byte(`{"version":1,"width":480,"height":432,"clips":{"idle":"idle.mp4"}}`),
		"idle.mp4":    mp4,
	} {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	imported, err := svc.UploadAgentAvatarBundle(admin, multipartFileHeader(t, "avatar.zip", "application/zip", buf.Bytes()))
	if err != nil {
		t.Fatalf("UploadAgentAvatarBundle error = %v", err)
	}
	stream, err := svc.OpenAgentAvatarBundleAsset(admin, imported.ResourceID, "idle.mp4")
	if err != nil {
		t.Fatalf("OpenAgentAvatarBundleAsset error = %v", err)
	}
	defer stream.Body.Close()
	if stream.Seeker == nil {
		t.Fatal("expected normalized avatar bundle MP4 entry to expose ReadSeeker for HTTP 206 Range")
	}
	got, err := io.ReadAll(stream.Body)
	if err != nil || !bytes.Equal(got, mp4) {
		t.Fatalf("normalized mp4 mismatch: err=%v len=%d", err, len(got))
	}
}
