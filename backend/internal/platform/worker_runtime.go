package platform

import (
	"context"
	"log/slog"
	"runtime/debug"
	"sync"
	"sync/atomic"
)

type Worker struct {
	mu          sync.Mutex
	ctx         context.Context
	cancel      context.CancelFunc
	drainCh     chan struct{}
	drainClosed bool
	wg          sync.WaitGroup
	started     bool
	draining    atomic.Bool
	activeTasks atomic.Int64
}

func (r *Worker) Start() (context.Context, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.started {
		return r.ctx, false
	}
	r.ctx, r.cancel = context.WithCancel(context.Background())
	if r.drainCh == nil || r.drainClosed {
		r.drainCh = make(chan struct{})
		r.drainClosed = false
	}
	r.started = true
	r.draining.Store(false)
	return r.ctx, true
}

func (r *Worker) GoLoop(fn func(context.Context)) bool {
	r.mu.Lock()
	if !r.started || r.draining.Load() {
		r.mu.Unlock()
		return false
	}
	ctx := r.ctx
	r.wg.Add(1)
	r.mu.Unlock()
	go func() {
		defer r.wg.Done()
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("worker loop panic recovered", "panic", rec, "stack", string(debug.Stack()))
			}
		}()
		fn(ctx)
	}()
	return true
}

func (r *Worker) GoTask(fn func()) bool {
	return r.GoTaskContext(func(context.Context) { fn() })
}

func (r *Worker) GoTaskContext(fn func(context.Context)) bool {
	r.mu.Lock()
	if !r.started || r.draining.Load() {
		r.mu.Unlock()
		return false
	}
	ctx := r.ctx
	r.wg.Add(1)
	r.activeTasks.Add(1)
	r.mu.Unlock()
	go func() {
		defer r.wg.Done()
		defer r.activeTasks.Add(-1)
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("worker task panic recovered", "panic", rec, "stack", string(debug.Stack()))
			}
		}()
		fn(ctx)
	}()
	return true
}

func (r *Worker) BeginDrain() {
	r.mu.Lock()
	r.draining.Store(true)
	if r.cancel != nil {
		r.cancel()
	}
	if r.drainCh == nil {
		r.drainCh = make(chan struct{})
	}
	if !r.drainClosed {
		close(r.drainCh)
		r.drainClosed = true
	}
	r.mu.Unlock()
}

// DrainSignal returns a channel that closes as soon as BeginDrain is triggered,
// allowing long-lived SSE handlers to exit cleanly without cancelling in-flight HTTP BaseContext.
func (r *Worker) DrainSignal() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drainCh == nil {
		r.drainCh = make(chan struct{})
		if r.draining.Load() {
			close(r.drainCh)
			r.drainClosed = true
		}
	}
	return r.drainCh
}

func (r *Worker) Stop(ctx context.Context) error {
	r.BeginDrain()
	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		r.mu.Lock()
		r.started = false
		r.ctx = nil
		r.cancel = nil
		r.mu.Unlock()
		return nil
	}
}

func (r *Worker) IsDraining() bool { return r.draining.Load() }

func (r *Worker) ActiveTaskCount() int64 { return r.activeTasks.Load() }
