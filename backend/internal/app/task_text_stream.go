package app

import (
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	taskTextStreamFlushBytes    = 2 << 10
	taskTextStreamFlushInterval = 500 * time.Millisecond
)

// taskTextStreamPublisher batches model deltas before persisting them. Streaming
// is an observability and recovery enhancement: persistence failure must not turn
// an otherwise successful model response into a failed generation task.
type taskTextStreamPublisher struct {
	service   *Service
	userID    string
	taskID    string
	mu        sync.Mutex
	flushCond *sync.Cond
	buffer    strings.Builder
	timer     *time.Timer
	flushing  bool
	disabled  bool
	closed    bool
	sink      func(string) error
}

func newTaskTextStreamPublisher(service *Service, userID string, taskID string) *taskTextStreamPublisher {
	p := &taskTextStreamPublisher{service: service, userID: userID, taskID: taskID}
	p.flushCond = sync.NewCond(&p.mu)
	return p
}

func (p *taskTextStreamPublisher) Publish(delta string) {
	if p == nil || delta == "" {
		return
	}
	p.mu.Lock()
	if p.disabled || p.closed {
		p.mu.Unlock()
		return
	}
	p.buffer.WriteString(delta)
	if p.buffer.Len() >= taskTextStreamFlushBytes {
		p.mu.Unlock()
		p.drain(false)
		return
	}
	if p.timer == nil {
		p.timer = time.AfterFunc(taskTextStreamFlushInterval, p.flush)
	}
	p.mu.Unlock()
}

func (p *taskTextStreamPublisher) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.closed = true
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
	p.mu.Unlock()
	p.drain(true)
}

func (p *taskTextStreamPublisher) flush() {
	if p == nil {
		return
	}
	p.drain(false)
}

func (p *taskTextStreamPublisher) drain(wait bool) {
	if p == nil {
		return
	}
	for {
		p.mu.Lock()
		for p.flushing {
			if !wait {
				p.mu.Unlock()
				return
			}
			p.flushCond.Wait()
		}
		if p.timer != nil {
			p.timer.Stop()
			p.timer = nil
		}
		if p.disabled || p.buffer.Len() == 0 {
			p.mu.Unlock()
			return
		}
		content := p.buffer.String()
		p.buffer.Reset()
		p.flushing = true
		p.mu.Unlock()

		var err error
		for _, chunk := range splitTextStreamChunks(content, textReplayMaxEventBytes) {
			if p.sink != nil {
				err = p.sink(chunk)
			} else {
				_, err = p.service.appendTaskTextDelta(p.userID, p.taskID, chunk, true)
			}
			if err != nil {
				break
			}
		}

		p.mu.Lock()
		p.flushing = false
		if err != nil {
			p.disabled = true
			p.flushCond.Broadcast()
			p.mu.Unlock()
			_ = p.service.log(p.userID, p.taskID, "warn", "文本流持久化已降级", err.Error())
			return
		}
		more := p.buffer.Len() > 0 && (p.closed || wait || p.buffer.Len() >= taskTextStreamFlushBytes)
		if !more && p.buffer.Len() > 0 && p.timer == nil {
			p.timer = time.AfterFunc(taskTextStreamFlushInterval, p.flush)
		}
		p.flushCond.Broadcast()
		p.mu.Unlock()
		if !more {
			return
		}
	}
}

func splitTextStreamChunks(content string, maxBytes int) []string {
	if content == "" || maxBytes <= 0 || len(content) <= maxBytes {
		return []string{content}
	}
	chunks := make([]string, 0, (len(content)/maxBytes)+1)
	for len(content) > maxBytes {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(content[cut]) {
			cut--
		}
		if cut == 0 {
			// Single invalid byte sequence fallback: advance at least one rune/byte.
			_, size := utf8.DecodeRuneInString(content)
			if size <= 0 {
				size = 1
			}
			cut = min(size, len(content))
		}
		chunks = append(chunks, content[:cut])
		content = content[cut:]
	}
	if content != "" {
		chunks = append(chunks, content)
	}
	return chunks
}
