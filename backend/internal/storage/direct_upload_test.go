package storage

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestDirectS3MultipartUploadLifecycle(t *testing.T) {
	t.Setenv("CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS", "127.0.0.1")
	payload := append([]byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'm', 'p', '4', '2'}, bytes.Repeat([]byte("a"), (6<<20))...)

	var mu sync.Mutex
	parts := map[int][]byte{}
	var combined []byte

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case r.Method == http.MethodPost && q.Has("uploads"):
			_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>direct-up-1</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == http.MethodPut && q.Get("uploadId") == "direct-up-1":
			partNum, _ := strconv.Atoi(q.Get("partNumber"))
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			parts[partNum] = body
			mu.Unlock()
			w.Header().Set("ETag", fmt.Sprintf("\"etag-%d\"", partNum))
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && q.Get("uploadId") == "direct-up-1":
			var req struct {
				Parts []struct {
					PartNumber int    `xml:"PartNumber"`
					ETag       string `xml:"ETag"`
				} `xml:"Part"`
			}
			if err := xml.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode complete xml: %v", err)
			}
			mu.Lock()
			combined = nil
			for _, p := range req.Parts {
				combined = append(combined, parts[p.PartNumber]...)
			}
			mu.Unlock()
			_, _ = io.WriteString(w, `<CompleteMultipartUploadResult><ETag>"final-etag"</ETag></CompleteMultipartUploadResult>`)
		case r.Method == http.MethodHead:
			mu.Lock()
			n := len(combined)
			mu.Unlock()
			w.Header().Set("Content-Length", strconv.Itoa(n))
			w.Header().Set("ETag", `"final-etag"`)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet:
			mu.Lock()
			data := combined
			mu.Unlock()
			if len(data) > 512 {
				data = data[:512]
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(data)
		default:
			http.Error(w, "unexpected", http.StatusBadRequest)
		}
	}))
	defer server.Close()

	setting := Settings{
		Enabled:         true,
		Provider:        s3Provider,
		Region:          "cn-nb2",
		Endpoint:        server.URL,
		Bucket:          "linghua",
		AccessKeyID:     "ak",
		AccessKeySecret: "sk",
		PathStyle:       true,
	}

	plan, err := InitDirectS3Upload(context.Background(), setting, "linghua/users/u1/video/test.mp4", "video/mp4", int64(len(payload)), 30*time.Minute)
	if err != nil {
		t.Fatalf("InitDirectS3Upload: %v", err)
	}
	if !plan.Multipart || plan.PartCount != 2 || len(plan.PartURLs) != 2 {
		t.Fatalf("unexpected plan: %+v", plan)
	}

	var completed []DirectS3CompletedPart
	for idx, u := range plan.PartURLs {
		start := int64(idx) * plan.PartSize
		end := min(int64(len(payload)), start+plan.PartSize)
		req, err := http.NewRequest(http.MethodPut, u, bytes.NewReader(payload[start:end]))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("part %d status = %d", idx+1, resp.StatusCode)
		}
		completed = append(completed, DirectS3CompletedPart{PartNumber: idx + 1, ETag: resp.Header.Get("ETag")})
	}

	etag, err := CompleteDirectS3Upload(context.Background(), setting, "linghua/users/u1/video/test.mp4", plan.UploadID, plan.PartCount, completed)
	if err != nil || etag != "final-etag" {
		t.Fatalf("CompleteDirectS3Upload etag=%q err=%v", etag, err)
	}

	size, headETag, headContentType, err := HeadS3Object(context.Background(), setting, "linghua/users/u1/video/test.mp4")
	if err != nil || size != int64(len(payload)) || headETag != "final-etag" {
		t.Fatalf("HeadS3Object size=%d etag=%q contentType=%q err=%v", size, headETag, headContentType, err)
	}

	prefix, err := ReadS3ObjectPrefix(context.Background(), setting, "linghua/users/u1/video/test.mp4", 64)
	if err != nil || !bytes.Equal(prefix[:12], payload[:12]) {
		t.Fatalf("ReadS3ObjectPrefix len=%d err=%v", len(prefix), err)
	}
}

func TestRewriteDirectS3UploadURLForR2Proxy(t *testing.T) {
	t.Setenv("CANVAS_R2_DIRECT_UPLOAD_PROXY_BASE", "https://media.linghua.tv/_s3/")

	r2Setting := Settings{
		Provider: s3Provider,
		Endpoint: "https://0cf0a633c7aefbcdac975d1ae30a49b6.r2.cloudflarestorage.com",
		Bucket:   "linghua",
	}
	raw := "https://0cf0a633c7aefbcdac975d1ae30a49b6.r2.cloudflarestorage.com/linghua/users/u1/video/a%20b.mp4?partNumber=1&uploadId=up-1&X-Amz-Signature=deadbeef"
	got := rewriteDirectS3UploadURL(r2Setting, raw)
	want := "https://media.linghua.tv/_s3/linghua/users/u1/video/a%20b.mp4?partNumber=1&uploadId=up-1&X-Amz-Signature=deadbeef"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	// Non-R2 S3 endpoints (e.g. Rainyun) must not be rewritten.
	nonR2 := Settings{
		Provider: s3Provider,
		Endpoint: "https://cn-nb2.rains3.com",
		Bucket:   "linghua",
	}
	rainRaw := "https://cn-nb2.rains3.com/linghua/test.mp4?X-Amz-Signature=abc"
	if got := rewriteDirectS3UploadURL(nonR2, rainRaw); got != rainRaw {
		t.Fatalf("non-R2 URL should remain unchanged, got %q", got)
	}
}
