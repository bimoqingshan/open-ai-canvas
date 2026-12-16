package storage

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"hash/crc64"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const multipartTestSize = int(14 << 20)

func TestMultipartUploadPartSizePreservesS3MultipartThreshold(t *testing.T) {
	for _, test := range []struct {
		size int64
		want int64
	}{
		{size: multipartUploadThreshold, want: multipartUploadMinPartSize},
		{size: 8 << 20, want: multipartUploadMinPartSize},
		{size: (8 << 20) + 1, want: multipartUploadPartSize},
		{size: 14 << 20, want: multipartUploadPartSize},
	} {
		if got := multipartUploadPartSizeForObject(test.size); got != test.want {
			t.Errorf("part size for %d bytes = %d, want %d", test.size, got, test.want)
		}
	}
}

func TestMultipartUploadPartCountScalesWithFileSize(t *testing.T) {
	for _, test := range []struct {
		size int64
		want int
	}{
		{size: multipartUploadThreshold, want: 2},
		{size: multipartUploadThreshold + 1, want: 2},
		{size: 8 << 20, want: 2},
		{size: (8 << 20) + 1, want: 2},
		{size: 10 << 20, want: 2},
		{size: 14 << 20, want: 3},
		{size: 15 << 20, want: 3},
		{size: (15 << 20) + 1, want: 4},
		{size: 512 << 20, want: 103},
	} {
		if got := multipartUploadPartCount(test.size); got != test.want {
			t.Errorf("part count for %d bytes = %d, want %d", test.size, got, test.want)
		}
	}
}

func TestMultipartUploadConcurrencyCapsAtEight(t *testing.T) {
	for _, test := range []struct {
		size int64
		want int
	}{
		{size: multipartUploadThreshold, want: 2},
		{size: 14 << 20, want: 3},
		{size: 30 << 20, want: 6},
		{size: 512 << 20, want: 8},
	} {
		if got := multipartUploadConcurrencyForSize(test.size); got != test.want {
			t.Errorf("upload concurrency for %d bytes = %d, want %d", test.size, got, test.want)
		}
	}
}

func TestPutMediaObjectContextUsesConcurrentCOSMultipartUpload(t *testing.T) {
	t.Setenv("CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS", "127.0.0.1")
	data := bytes.Repeat([]byte("video"), (multipartTestSize+4)/5)
	data = data[:multipartTestSize]
	var active atomic.Int32
	var maxActive atomic.Int32
	var mu sync.Mutex
	partSizes := map[int]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		switch {
		case r.Method == http.MethodPost && query.Has("uploads"):
			_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>upload-id</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == http.MethodPut && query.Get("uploadId") == "upload-id":
			partNumber := 0
			_, _ = fmt.Sscanf(query.Get("partNumber"), "%d", &partNumber)
			current := active.Add(1)
			for maximum := maxActive.Load(); current > maximum && !maxActive.CompareAndSwap(maximum, current); maximum = maxActive.Load() {
			}
			time.Sleep(40 * time.Millisecond)
			body, _ := io.ReadAll(r.Body)
			active.Add(-1)
			mu.Lock()
			partSizes[partNumber] = len(body)
			mu.Unlock()
			w.Header().Set("ETag", fmt.Sprintf("\"part-%d\"", partNumber))
			w.Header().Set("x-cos-hash-crc64ecma", strconv.FormatUint(crc64.Checksum(body, crc64.MakeTable(crc64.ECMA)), 10))
		case r.Method == http.MethodPost && query.Get("uploadId") == "upload-id":
			var complete struct {
				Parts []struct {
					PartNumber int    `xml:"PartNumber"`
					ETag       string `xml:"ETag"`
				} `xml:"Part"`
			}
			if err := xml.NewDecoder(r.Body).Decode(&complete); err != nil {
				t.Errorf("decode COS completion: %v", err)
			}
			if len(complete.Parts) != 3 || complete.Parts[0].PartNumber != 1 || complete.Parts[1].PartNumber != 2 || complete.Parts[2].PartNumber != 3 {
				t.Errorf("completion parts = %+v", complete.Parts)
			}
			_, _ = io.WriteString(w, `<CompleteMultipartUploadResult><ETag>"combined-etag"</ETag></CompleteMultipartUploadResult>`)
		default:
			t.Errorf("unexpected COS request %s %s", r.Method, r.URL)
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
	}))
	defer server.Close()

	etag, err := PutMediaObjectContext(context.Background(), Settings{
		Provider: tencentCOSProvider, Endpoint: server.URL, Bucket: "bucket", AccessKeyID: "access-id", AccessKeySecret: "secret",
	}, "generated/video.mp4", "video/mp4", int64(len(data)), bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if etag != "combined-etag" {
		t.Fatalf("ETag = %q", etag)
	}
	if maxActive.Load() != int32(multipartUploadPartCount(int64(len(data)))) {
		t.Fatalf("max concurrent COS parts = %d", maxActive.Load())
	}
	wantSizes := map[int]int{
		1: int(multipartUploadPartSize),
		2: int(multipartUploadPartSize),
		3: len(data) - 2*int(multipartUploadPartSize),
	}
	if fmt.Sprint(partSizes) != fmt.Sprint(wantSizes) {
		t.Fatalf("part sizes = %v, want %v", partSizes, wantSizes)
	}
}

func TestPutMediaObjectContextAbortsFailedCOSMultipartUpload(t *testing.T) {
	t.Setenv("CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS", "127.0.0.1")
	data := bytes.Repeat([]byte("video"), (multipartTestSize+4)/5)
	data = data[:multipartTestSize]
	var aborts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		switch {
		case r.Method == http.MethodPost && query.Has("uploads"):
			_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>failed-upload</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == http.MethodPut && query.Get("uploadId") == "failed-upload":
			if query.Get("partNumber") == "2" {
				http.Error(w, `<Error><Code>InvalidPart</Code></Error>`, http.StatusBadRequest)
				return
			}
			body, _ := io.ReadAll(r.Body)
			w.Header().Set("ETag", `"part-1"`)
			w.Header().Set("x-cos-hash-crc64ecma", strconv.FormatUint(crc64.Checksum(body, crc64.MakeTable(crc64.ECMA)), 10))
		case r.Method == http.MethodDelete && query.Get("uploadId") == "failed-upload":
			aborts.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected COS request %s %s", r.Method, r.URL)
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
	}))
	defer server.Close()

	_, err := PutMediaObjectContext(context.Background(), Settings{
		Provider: tencentCOSProvider, Endpoint: server.URL, Bucket: "bucket", AccessKeyID: "access-id", AccessKeySecret: "secret",
	}, "generated/video.mp4", "video/mp4", int64(len(data)), bytes.NewReader(data))
	if err == nil || aborts.Load() != 1 {
		t.Fatalf("upload error = %v, abort calls = %d", err, aborts.Load())
	}
}

func TestPutMediaObjectContextUsesConcurrentS3MultipartUpload(t *testing.T) {
	t.Setenv("CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS", "127.0.0.1")
	data := bytes.Repeat([]byte("video"), (multipartTestSize+4)/5)
	data = data[:multipartTestSize]
	var active atomic.Int32
	var maxActive atomic.Int32
	var mu sync.Mutex
	partSizes := map[int]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if r.URL.Path != "/bucket/generated/video.mp4" {
			t.Errorf("S3 path = %q", r.URL.Path)
		}
		switch {
		case r.Method == http.MethodPost && query.Has("uploads"):
			_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>upload-id</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == http.MethodPut && query.Get("uploadId") == "upload-id":
			partNumber := 0
			_, _ = fmt.Sscanf(query.Get("partNumber"), "%d", &partNumber)
			current := active.Add(1)
			for maximum := maxActive.Load(); current > maximum && !maxActive.CompareAndSwap(maximum, current); maximum = maxActive.Load() {
			}
			time.Sleep(40 * time.Millisecond)
			body, _ := io.ReadAll(r.Body)
			active.Add(-1)
			mu.Lock()
			partSizes[partNumber] = len(body)
			mu.Unlock()
			w.Header().Set("ETag", fmt.Sprintf("\"part-%d\"", partNumber))
		case r.Method == http.MethodPost && query.Get("uploadId") == "upload-id":
			var complete struct {
				Parts []struct {
					PartNumber int    `xml:"PartNumber"`
					ETag       string `xml:"ETag"`
				} `xml:"Part"`
			}
			if err := xml.NewDecoder(r.Body).Decode(&complete); err != nil {
				t.Errorf("decode S3 completion: %v", err)
			}
			if len(complete.Parts) != 3 || complete.Parts[0].PartNumber != 1 || complete.Parts[1].PartNumber != 2 || complete.Parts[2].PartNumber != 3 {
				t.Errorf("completion parts = %+v", complete.Parts)
			}
			_, _ = io.WriteString(w, `<CompleteMultipartUploadResult><ETag>"combined-etag"</ETag></CompleteMultipartUploadResult>`)
		case r.Method == http.MethodDelete && query.Get("uploadId") == "upload-id":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected S3 request %s %s", r.Method, r.URL)
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
	}))
	defer server.Close()

	etag, err := PutMediaObjectContext(context.Background(), Settings{
		Provider: s3Provider, Region: "us-east-1", Endpoint: server.URL, Bucket: "bucket", AccessKeyID: "access-id", AccessKeySecret: "secret",
	}, "generated/video.mp4", "video/mp4", int64(len(data)), bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if etag != "combined-etag" {
		t.Fatalf("ETag = %q", etag)
	}
	if maxActive.Load() != int32(multipartUploadPartCount(int64(len(data)))) {
		t.Fatalf("max concurrent S3 parts = %d", maxActive.Load())
	}
	wantSizes := map[int]int{
		1: int(multipartUploadPartSize),
		2: int(multipartUploadPartSize),
		3: len(data) - 2*int(multipartUploadPartSize),
	}
	if fmt.Sprint(partSizes) != fmt.Sprint(wantSizes) {
		t.Fatalf("part sizes = %v, want %v", partSizes, wantSizes)
	}
}

func TestPutMediaObjectContextKeepsSmallCOSUploadSingleRequest(t *testing.T) {
	t.Setenv("CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS", "127.0.0.1")
	data := bytes.Repeat([]byte("video"), int((multipartUploadThreshold-1+4)/5))
	data = data[:multipartUploadThreshold-1]
	var methods []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		if r.Method != http.MethodPut || r.URL.RawQuery != "" {
			t.Errorf("small object request = %s %s", r.Method, r.URL)
		}
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("ETag", `"small-etag"`)
		w.Header().Set("x-cos-hash-crc64ecma", strconv.FormatUint(crc64.Checksum(body, crc64.MakeTable(crc64.ECMA)), 10))
	}))
	defer server.Close()

	etag, err := PutMediaObjectContext(context.Background(), Settings{
		Provider: tencentCOSProvider, Endpoint: server.URL, Bucket: "bucket", AccessKeyID: "access-id", AccessKeySecret: "secret",
	}, "generated/small.mp4", "video/mp4", int64(len(data)), bytes.NewReader(data))
	if err != nil || etag != "small-etag" || fmt.Sprint(methods) != "[PUT]" {
		t.Fatalf("ETag = %q, methods = %v, err = %v", etag, methods, err)
	}
}
