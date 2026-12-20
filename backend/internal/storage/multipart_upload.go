package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/service/s3/s3manager"
	cos "github.com/tencentyun/cos-go-sdk-v5"
	"golang.org/x/sync/errgroup"
)

const (
	multipartUploadThreshold      int64 = 6 << 20
	multipartUploadMinPartSize    int64 = 5 << 20
	multipartUploadPartSize       int64 = 5 << 20
	multipartUploadMaxConcurrency       = 8
	multipartAbortTimeout               = 10 * time.Second
)

// 限制同时进行的服务端大文件分片上传任务数，防止 8×5MiB 并发缓冲在突发请求下引起堆内存飙升。
var serverMultipartUploadSlots = make(chan struct{}, 4)

func multipartUploadPartSizeForObject(size int64) int64 {
	// Keep 6–8 MiB objects on the S3 multipart path, which uses a single PUT when size <= PartSize.
	if size <= multipartUploadPartSize {
		return multipartUploadMinPartSize
	}
	const maxMultipartParts int64 = 10_000
	minForCount := (size + maxMultipartParts - 1) / maxMultipartParts
	if minForCount > multipartUploadPartSize {
		return minForCount
	}
	return multipartUploadPartSize
}

func multipartUploadPartCount(size int64) int {
	if size <= 0 {
		return 0
	}
	partSize := multipartUploadPartSizeForObject(size)
	return int((size-1)/partSize + 1)
}

func multipartUploadConcurrencyForSize(size int64) int {
	return min(multipartUploadPartCount(size), multipartUploadMaxConcurrency)
}

// PutMediaObjectContext uses parallel multipart writes for large staged media files.
func PutMediaObjectContext(ctx context.Context, setting Settings, objectKey string, mimeType string, size int64, body io.Reader) (string, error) {
	setting = NormalizeSettings(setting)
	if size < multipartUploadThreshold {
		return PutOSSObjectContext(ctx, setting, objectKey, mimeType, size, body)
	}
	readerAt, ok := body.(io.ReaderAt)
	if !ok {
		return PutOSSObjectContext(ctx, setting, objectKey, mimeType, size, body)
	}
	switch {
	case setting.Provider == tencentCOSProvider:
		return putCOSMultipartObject(ctx, setting, objectKey, mimeType, size, readerAt)
	case usesS3Protocol(setting.Provider):
		return putS3MultipartObject(ctx, setting, objectKey, mimeType, size, readerAt)
	default:
		return PutOSSObjectContext(ctx, setting, objectKey, mimeType, size, body)
	}
}

func putCOSMultipartObject(ctx context.Context, setting Settings, objectKey string, mimeType string, size int64, body io.ReaderAt) (etag string, err error) {
	select {
	case serverMultipartUploadSlots <- struct{}{}:
		defer func() { <-serverMultipartUploadSlots }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	client, err := NewCOSClient(setting, transferTimeout(setting))
	if err != nil {
		return "", err
	}
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	initiated, _, err := client.Object.InitiateMultipartUpload(ctx, objectKey, &cos.InitiateMultipartUploadOptions{
		ObjectPutHeaderOptions: &cos.ObjectPutHeaderOptions{ContentType: mimeType},
	})
	if err != nil {
		return "", fmt.Errorf("COS multipart upload initialization failed: %w", err)
	}
	if initiated == nil || initiated.UploadID == "" {
		return "", errors.New("COS multipart upload did not return an upload ID")
	}
	uploadID := initiated.UploadID
	defer func() {
		if err == nil {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), multipartAbortTimeout)
		defer cancel()
		if _, abortErr := client.Object.AbortMultipartUpload(cleanupCtx, objectKey, uploadID); abortErr != nil {
			err = errors.Join(err, fmt.Errorf("COS multipart upload cleanup failed: %w", abortErr))
		}
	}()

	partCount := multipartUploadPartCount(size)
	if partCount > 10_000 {
		return "", fmt.Errorf("object requires %d multipart parts, exceeding 10000 limit", partCount)
	}
	partSize := multipartUploadPartSizeForObject(size)
	parts := make([]cos.Object, partCount)
	group, partCtx := errgroup.WithContext(ctx)
	group.SetLimit(multipartUploadConcurrencyForSize(size))
	for index := range parts {
		index := index
		partNumber := index + 1
		offset := int64(index) * partSize
		chunkSize := min(partSize, size-offset)
		group.Go(func() error {
			part := io.NewSectionReader(body, offset, chunkSize)
			response, uploadErr := client.Object.UploadPart(partCtx, objectKey, uploadID, partNumber, part, &cos.ObjectUploadPartOptions{ContentLength: chunkSize})
			if uploadErr != nil {
				return fmt.Errorf("COS multipart upload part %d failed: %w", partNumber, uploadErr)
			}
			parts[index] = cos.Object{PartNumber: partNumber, ETag: response.Header.Get("ETag")}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return "", err
	}
	completed, _, err := client.Object.CompleteMultipartUpload(ctx, objectKey, uploadID, &cos.CompleteMultipartUploadOptions{Parts: parts})
	if err != nil {
		return "", fmt.Errorf("COS multipart upload completion failed: %w", err)
	}
	return strings.Trim(completed.ETag, `"`), nil
}

func putS3MultipartObject(ctx context.Context, setting Settings, objectKey string, mimeType string, size int64, body io.ReaderAt) (string, error) {
	select {
	case serverMultipartUploadSlots <- struct{}{}:
		defer func() { <-serverMultipartUploadSlots }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	client, err := NewS3Client(setting, transferTimeout(setting))
	if err != nil {
		return "", err
	}
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	uploader := s3manager.NewUploaderWithClient(client, func(uploader *s3manager.Uploader) {
		uploader.PartSize = multipartUploadPartSizeForObject(size)
		uploader.Concurrency = multipartUploadConcurrencyForSize(size)
		uploader.LeavePartsOnError = false
	})
	result, err := uploader.UploadWithContext(ctx, &s3manager.UploadInput{
		Bucket:      aws.String(setting.Bucket),
		Key:         aws.String(strings.TrimLeft(objectKey, "/")),
		Body:        io.NewSectionReader(body, 0, size),
		ContentType: aws.String(mimeType),
	})
	if err != nil {
		return "", fmt.Errorf("%s multipart upload failed: %w", s3ServiceName(setting), err)
	}
	return strings.Trim(aws.StringValue(result.ETag), `"`), nil
}
