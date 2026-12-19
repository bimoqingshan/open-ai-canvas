package handler

import (
	"errors"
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
