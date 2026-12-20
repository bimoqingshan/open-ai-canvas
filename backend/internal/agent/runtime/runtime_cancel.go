package runtime

import (
	"context"
	"sync/atomic"
	"time"
)

func watchCancelProcessGroup(ctx context.Context, grace time.Duration, reaped *atomic.Bool, signalGroup func(kill bool)) func() {
	done := make(chan struct{})
	if ctx != nil && ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				if reaped.Load() {
					return
				}
				// Ensure the entire process group is killed before WaitDelay reaps only the leader.
				timer := time.NewTimer(grace)
				defer timer.Stop()
				select {
				case <-timer.C:
					signalGroup(true)
				case <-done:
				}
			case <-done:
			}
		}()
	}
	return func() { close(done) }
}
