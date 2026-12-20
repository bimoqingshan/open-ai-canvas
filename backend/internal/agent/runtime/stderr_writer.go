package runtime

import (
	"io"
	"sync"
)

type boundedStderrWriter struct {
	mu        sync.Mutex
	dst       io.Writer
	limit     int64
	written   int64
	truncated bool
}

func (w *boundedStderrWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.written >= w.limit {
		if !w.truncated {
			w.truncated = true
			_, _ = io.WriteString(w.dst, "\n[yingce-agent] stderr truncated after 2 MiB\n")
		}
		return len(p), nil
	}
	remain := w.limit - w.written
	if int64(len(p)) > remain {
		n, _ := w.dst.Write(p[:remain])
		w.written += int64(n)
		if !w.truncated {
			w.truncated = true
			_, _ = io.WriteString(w.dst, "\n[yingce-agent] stderr truncated after 2 MiB\n")
		}
		return len(p), nil
	}
	n, _ := w.dst.Write(p)
	w.written += int64(n)
	return len(p), nil
}
