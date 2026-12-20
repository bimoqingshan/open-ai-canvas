package app

import (
	"bytes"
	"context"
	"io"
	"net/textproto"
	"os"
	"testing"
)

func TestMultipartPayloadBuilderMemorySpillAndCap(t *testing.T) {
	// Small payload stays in memory.
	small := newMultipartPayloadBuilder(context.Background())
	if err := small.WriteField("prompt", "hi"); err != nil {
		t.Fatal(err)
	}
	hdr := make(textproto.MIMEHeader)
	hdr.Set("Content-Disposition", `form-data; name="file"; filename="a.bin"`)
	hdr.Set("Content-Type", "application/octet-stream")
	if err := small.WriteFilePart(hdr, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	payload, ct, err := small.Finalize()
	if err != nil {
		t.Fatal(err)
	}
	defer payload.Close()
	if payload.file != nil {
		t.Fatalf("expected small payload to stay in memory")
	}
	if ct == "" || payload.Size() <= 0 {
		t.Fatalf("unexpected contentType=%q size=%d", ct, payload.Size())
	}

	// Large payload (> 2 MiB) spills to temp file and removes it on Close().
	svc := &Service{dataDir: t.TempDir()}
	ctx := context.WithValue(context.Background(), providerAnalyticsKey{}, providerAnalyticsContext{Service: svc})
	spilled := newMultipartPayloadBuilder(ctx)
	big := bytes.Repeat([]byte("A"), int(providerMultipartSpillThreshold)+1024)
	if err := spilled.WriteFilePart(hdr, big); err != nil {
		t.Fatal(err)
	}
	bigPayload, _, err := spilled.Finalize()
	if err != nil {
		t.Fatal(err)
	}
	if bigPayload.file == nil {
		t.Fatalf("expected >2MiB payload to spill to temp file")
	}
	tempPath := bigPayload.file.Name()
	if _, err := os.Stat(tempPath); err != nil {
		t.Fatalf("expected temp file to exist: %v", err)
	}
	data, err := io.ReadAll(bigPayload)
	if err != nil || int64(len(data)) != bigPayload.Size() {
		t.Fatalf("read spilled payload len=%d size=%d err=%v", len(data), bigPayload.Size(), err)
	}
	if err := bigPayload.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(tempPath); !os.IsNotExist(err) {
		t.Fatalf("expected temp file to be deleted on Close(), err=%v", err)
	}

	// Aggregate cap enforced.
	capped := newMultipartPayloadBuilder(context.Background())
	half := make([]byte, int(providerMultipartMaxFileBytes/2)+1)
	if err := capped.WriteFilePart(hdr, half); err != nil {
		t.Fatal(err)
	}
	if err := capped.WriteFilePart(hdr, half); err == nil {
		t.Fatal("expected aggregate multipart cap error")
	}
	capped.Abort()
}

func TestMediaStagingInFlightBudgetWithinScanWindow(t *testing.T) {
	dir := t.TempDir()
	const budget int64 = 16 << 20
	f1, r1, err := createMediaStagingTempInDirWithReservation(dir, "provider-media-*", 10<<20, budget)
	if err != nil {
		t.Fatalf("first alloc failed: %v", err)
	}
	defer func() {
		r1.release()
		_ = f1.Close()
		_ = os.Remove(f1.Name())
	}()
	// Second allocation within the same 60s scan window must be rejected via in-flight tracking.
	if f2, r2, err := createMediaStagingTempInDirWithReservation(dir, "provider-media-*", 10<<20, budget); err == nil {
		r2.release()
		_ = f2.Close()
		_ = os.Remove(f2.Name())
		t.Fatal("expected second concurrent allocation to fail budget check")
	}
}
