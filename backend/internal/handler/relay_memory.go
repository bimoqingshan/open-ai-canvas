package handler

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
)

const (
	defaultRelayMaxMemoryMB        int64 = 512
	relayLargeBufferThresholdBytes int64 = 4 << 20
	relayReserveStepBytes          int64 = 4 << 20
	relayReadChunkBytes                  = 64 << 10
)

var (
	errRelayMemoryBudgetExhausted = errors.New("relay memory budget exhausted")
	errRelayPayloadTooLarge       = errors.New("relay payload exceeds limit")
	globalRelayMemoryBudget       = newRelayMemoryBudgetFromEnv()
)

type relayMemoryBudget struct {
	mu    sync.Mutex
	used  int64
	limit int64
}

func newRelayMemoryBudget(limitBytes int64) *relayMemoryBudget {
	if limitBytes <= 0 {
		limitBytes = defaultRelayMaxMemoryMB << 20
	}
	return &relayMemoryBudget{limit: limitBytes}
}

func newRelayMemoryBudgetFromEnv() *relayMemoryBudget {
	mb := defaultRelayMaxMemoryMB
	if raw := strings.TrimSpace(os.Getenv("CANVAS_RELAY_MAX_MEMORY_MB")); raw != "" {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil && parsed > 0 {
			mb = parsed
		}
	}
	return newRelayMemoryBudget(mb << 20)
}

func (b *relayMemoryBudget) reserve(amount int64) bool {
	if b == nil || amount <= 0 {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.used+amount > b.limit {
		return false
	}
	b.used += amount
	return true
}

func (b *relayMemoryBudget) release(amount int64) {
	if b == nil || amount <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.used -= amount
	if b.used < 0 {
		b.used = 0
	}
}

func (b *relayMemoryBudget) currentUsed() int64 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

// readRelayPayloadWithBudget reads up to limit bytes while enforcing a shared
// memory budget across buffered payloads larger than relayLargeBufferThresholdBytes.
func readRelayPayloadWithBudget(body io.Reader, declaredLength int64, limit int64, budget *relayMemoryBudget) ([]byte, func(), error) {
	if budget == nil {
		budget = globalRelayMemoryBudget
	}
	if limit >= 0 && declaredLength > limit {
		return nil, func() {}, errRelayPayloadTooLarge
	}
	var reserved int64
	release := func() {
		if reserved > 0 {
			budget.release(reserved)
			reserved = 0
		}
	}
	if declaredLength > relayLargeBufferThresholdBytes {
		if !budget.reserve(declaredLength) {
			return nil, func() {}, errRelayMemoryBudgetExhausted
		}
		reserved = declaredLength
	}
	var buf bytes.Buffer
	if declaredLength > 0 && (limit < 0 || declaredLength <= limit) {
		buf.Grow(int(declaredLength))
	}
	reader := body
	if limit >= 0 {
		reader = io.LimitReader(body, limit+1)
	}
	chunk := make([]byte, relayReadChunkBytes)
	for {
		n, readErr := reader.Read(chunk)
		if n > 0 {
			nextLen := int64(buf.Len() + n)
			if limit >= 0 && nextLen > limit {
				release()
				return nil, func() {}, errRelayPayloadTooLarge
			}
			if nextLen > relayLargeBufferThresholdBytes && nextLen > reserved {
				step := nextLen - reserved
				if step < relayReserveStepBytes {
					step = relayReserveStepBytes
				}
				if limit >= 0 && reserved+step > limit {
					step = limit - reserved
				}
				if step > 0 {
					if !budget.reserve(step) {
						release()
						return nil, func() {}, errRelayMemoryBudgetExhausted
					}
					reserved += step
				}
			}
			buf.Write(chunk[:n])
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(readErr, &maxBytesErr) {
				release()
				return nil, func() {}, readErr
			}
			release()
			return nil, func() {}, readErr
		}
	}
	actual := int64(buf.Len())
	if actual <= relayLargeBufferThresholdBytes {
		release()
	} else if reserved > actual {
		budget.release(reserved - actual)
		reserved = actual
	}
	return buf.Bytes(), release, nil
}
