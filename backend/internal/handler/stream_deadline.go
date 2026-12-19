package handler

import (
	"errors"
	"io"
	"net/http"
	"time"
)

const defaultStreamWriteTimeout = 30 * time.Second

// setStreamWriteDeadline bounds blocking SSE/streaming writes so stalled clients
// cannot pin goroutines, slots, or graceful server shutdown indefinitely.
func setStreamWriteDeadline(w http.ResponseWriter, timeout time.Duration) {
	if w == nil || timeout <= 0 {
		return
	}
	controller := http.NewResponseController(w)
	if err := controller.SetWriteDeadline(time.Now().Add(timeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}
}

func clearStreamWriteDeadline(w http.ResponseWriter) {
	if w == nil {
		return
	}
	controller := http.NewResponseController(w)
	if err := controller.SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}
}

// deadlineWriter refreshes the write deadline before each Write chunk so long
// valid transfers (such as large database backups) never hit a single fixed deadline.
type deadlineWriter struct {
	w       http.ResponseWriter
	timeout time.Duration
}

func (d deadlineWriter) Write(p []byte) (int, error) {
	setStreamWriteDeadline(d.w, d.timeout)
	return d.w.Write(p)
}

var _ io.Writer = deadlineWriter{}

// deadlineResponseWriter refreshes write deadlines before each Write chunk without
// implementing io.ReaderFrom so http.ServeContent streams in bounded chunks.
type deadlineResponseWriter struct {
	http.ResponseWriter
	timeout time.Duration
}

func (d deadlineResponseWriter) Write(p []byte) (int, error) {
	setStreamWriteDeadline(d.ResponseWriter, d.timeout)
	return d.ResponseWriter.Write(p)
}

func (d deadlineResponseWriter) Unwrap() http.ResponseWriter {
	return d.ResponseWriter
}
