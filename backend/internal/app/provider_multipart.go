package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/textproto"
	"os"
	"sync"
)

const (
	providerMultipartSpillThreshold int64 = 2 << 20
	providerMultipartMaxFileBytes   int64 = maxInlineBase64ReferenceBytes * 4
)

// multipartPayloadBuilder streams multipart/form-data into a small in-memory
// buffer up to providerMultipartSpillThreshold, then transparently spills into
// a budgeted staging temp file so concurrent uploads cannot amplify heap usage.
type multipartPayloadBuilder struct {
	ctx        context.Context
	stagingDir string
	budget     int64
	buf        *bytes.Buffer
	file       *os.File
	res        *mediaStagingReservation
	writer     *multipart.Writer
	totalBytes int64
	fileBytes  int64
	closed     bool
}

func newMultipartPayloadBuilder(ctx context.Context) *multipartPayloadBuilder {
	stagingDir := ""
	budget := mediaStagingBudget
	if ctx != nil {
		if metadata, ok := ctx.Value(providerAnalyticsKey{}).(providerAnalyticsContext); ok && metadata.Service != nil {
			stagingDir = metadata.Service.mediaStagingDir()
			budget = metadata.Service.mediaStagingLimitBytes()
		}
	}
	buf := &bytes.Buffer{}
	return &multipartPayloadBuilder{
		ctx:        ctx,
		stagingDir: stagingDir,
		budget:     budget,
		buf:        buf,
		writer:     multipart.NewWriter(buf),
	}
}

func (b *multipartPayloadBuilder) WriteField(fieldname, value string) error {
	if err := b.ensureCapacity(int64(len(fieldname) + len(value) + 128)); err != nil {
		return err
	}
	return b.writer.WriteField(fieldname, value)
}

func (b *multipartPayloadBuilder) WriteFilePart(header textproto.MIMEHeader, data []byte) error {
	if b.fileBytes+int64(len(data)) > providerMultipartMaxFileBytes {
		return errors.New("multipart 上传总体积超过允许上限")
	}
	b.fileBytes += int64(len(data))
	if err := b.ensureCapacity(int64(len(data) + 256)); err != nil {
		return err
	}
	part, err := b.writer.CreatePart(header)
	if err != nil {
		return err
	}
	_, err = part.Write(data)
	return err
}

func (b *multipartPayloadBuilder) ensureCapacity(extra int64) error {
	projected := b.totalBytes + extra
	if b.file == nil && projected > providerMultipartSpillThreshold {
		if err := b.spill(); err != nil {
			return err
		}
	}
	if b.file != nil && b.res != nil {
		if err := b.res.growTo(projected); err != nil {
			return err
		}
	}
	b.totalBytes = projected
	return nil
}

func (b *multipartPayloadBuilder) spill() error {
	boundary := b.writer.Boundary()
	var (
		file *os.File
		res  *mediaStagingReservation
		err  error
	)
	if b.stagingDir != "" {
		file, res, err = createMediaStagingTempInDirWithReservation(b.stagingDir, "provider-multipart-*", max(providerMultipartSpillThreshold, mediaStagingChunkedInitialReserve), b.budget)
	} else {
		file, err = os.CreateTemp("", "provider-multipart-*")
	}
	if err != nil {
		return err
	}
	if b.buf.Len() > 0 {
		if _, err := file.Write(b.buf.Bytes()); err != nil {
			_ = file.Close()
			_ = os.Remove(file.Name())
			res.release()
			return err
		}
	}
	next := multipart.NewWriter(file)
	if err := next.SetBoundary(boundary); err != nil {
		_ = file.Close()
		_ = os.Remove(file.Name())
		res.release()
		return err
	}
	b.buf = nil
	b.file = file
	b.res = res
	b.writer = next
	return nil
}

func (b *multipartPayloadBuilder) Finalize() (*multipartPayload, string, error) {
	if err := b.writer.Close(); err != nil {
		b.Abort()
		return nil, "", err
	}
	contentType := b.writer.FormDataContentType()
	if b.file != nil {
		stat, err := b.file.Stat()
		if err != nil {
			b.Abort()
			return nil, "", err
		}
		if _, err := b.file.Seek(0, io.SeekStart); err != nil {
			b.Abort()
			return nil, "", err
		}
		p := &multipartPayload{
			rs:   b.file,
			file: b.file,
			res:  b.res,
			size: stat.Size(),
		}
		b.file = nil
		b.res = nil
		b.closed = true
		return p, contentType, nil
	}
	raw := b.buf.Bytes()
	var memBudget int64
	if b.ctx != nil && len(raw) > 0 {
		needed := int64(len(raw))
		if providerBufferBudget.TryAcquire(needed) {
			memBudget = needed
		}
	}
	b.buf = nil
	b.closed = true
	return &multipartPayload{
		rs:        bytes.NewReader(raw),
		size:      int64(len(raw)),
		memBudget: memBudget,
	}, contentType, nil
}

func (b *multipartPayloadBuilder) Abort() {
	if b.closed {
		return
	}
	b.closed = true
	if b.file != nil {
		name := b.file.Name()
		_ = b.file.Close()
		_ = os.Remove(name)
		b.file = nil
	}
	b.res.release()
	b.res = nil
	b.buf = nil
}

func writeMediaPartToBuilder(b *multipartPayloadBuilder, field string, media providerMedia) error {
	raw, mimeType, err := mediaBytes(media)
	if err != nil {
		return err
	}
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": field, "filename": providerMediaFilename(media, mimeType)}))
	header.Set("Content-Type", mimeType)
	return b.WriteFilePart(header, raw)
}

type multipartPayload struct {
	once      sync.Once
	rs        io.ReadSeeker
	file      *os.File
	res       *mediaStagingReservation
	size      int64
	memBudget int64
}

func (p *multipartPayload) Read(b []byte) (int, error) {
	return p.rs.Read(b)
}

func (p *multipartPayload) Seek(offset int64, whence int) (int64, error) {
	return p.rs.Seek(offset, whence)
}

func (p *multipartPayload) Size() int64 {
	return p.size
}

func (p *multipartPayload) Close() error {
	var closeErr error
	p.once.Do(func() {
		if p.file != nil {
			name := p.file.Name()
			closeErr = p.file.Close()
			_ = os.Remove(name)
			p.file = nil
		}
		if p.res != nil {
			p.res.release()
			p.res = nil
		}
		if p.memBudget > 0 {
			providerBufferBudget.Release(p.memBudget)
			p.memBudget = 0
		}
	})
	return closeErr
}
