package platform

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestRuntimeCoordinatorLeaseRenewsAndCannotResurrect(t *testing.T) {
	c := &Coordinator{instanceID: "test", localSlots: map[string]map[string]time.Time{}}
	lease, acquired, err := c.AcquireLease(context.Background(), "workers", 1, time.Minute)
	if err != nil || !acquired {
		t.Fatalf("acquire: %v %v", acquired, err)
	}
	c.localSlots["workers"][lease.Token()] = time.Now().Add(10 * time.Second)
	if err := lease.Renew(context.Background()); err != nil {
		t.Fatal(err)
	}
	if time.Until(c.localSlots["workers"][lease.Token()]) < 50*time.Second {
		t.Fatal("lease was not extended")
	}
	if _, ok, err := c.AcquireLease(context.Background(), "workers", 1, time.Minute); err != nil || ok {
		t.Fatalf("capacity exceeded: %v %v", ok, err)
	}
	c.localSlots["workers"][lease.Token()] = time.Now().Add(-time.Second)
	if err := lease.Renew(context.Background()); err == nil {
		t.Fatal("expired lease resurrected")
	}
	replacement, acquired, err := c.AcquireLease(context.Background(), "workers", 1, time.Minute)
	if err != nil || !acquired {
		t.Fatalf("abandoned slot not recovered: %v %v", acquired, err)
	}
	lease.Release()
	lease.Release()
	if err := replacement.Renew(context.Background()); err != nil {
		t.Fatalf("old release removed new lease: %v", err)
	}
	replacement.Release()
	if len(c.localSlots) != 0 {
		t.Fatal("empty local slot scopes retained")
	}
}

func TestRuntimeCoordinatorWaitsUntilChannelSlotIsReleased(t *testing.T) {
	coordinator := &Coordinator{instanceID: "test", localRate: map[string]localRateEntry{}, localSlots: map[string]map[string]time.Time{}}
	releaseFirst, acquired, err := coordinator.Acquire(context.Background(), "channel:one", 1, time.Minute)
	if err != nil || !acquired {
		t.Fatalf("first acquire = (%v, %v), want acquired", acquired, err)
	}

	result := make(chan error, 1)
	go func() {
		releaseSecond, waitErr := coordinator.AcquireWithWait(context.Background(), "channel:one", 1, time.Minute)
		if waitErr == nil {
			releaseSecond()
		}
		result <- waitErr
	}()

	select {
	case err := <-result:
		t.Fatalf("second acquire returned before release: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	releaseFirst()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("second acquire after release: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("second acquire did not resume after release")
	}
}

func TestRuntimeCoordinatorStopsWaitingWhenContextIsCancelled(t *testing.T) {
	coordinator := &Coordinator{instanceID: "test", localRate: map[string]localRateEntry{}, localSlots: map[string]map[string]time.Time{}}
	release, acquired, err := coordinator.Acquire(context.Background(), "channel:one", 1, time.Minute)
	if err != nil || !acquired {
		t.Fatalf("first acquire = (%v, %v), want acquired", acquired, err)
	}
	defer release()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := coordinator.AcquireWithWait(ctx, "channel:one", 1, time.Minute); err == nil {
		t.Fatal("acquireWithWait() error = nil after cancellation")
	}
}

func TestChannelSlotRetryDelayStaysWithinBackoffWindow(t *testing.T) {
	for _, base := range []time.Duration{200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond, 1600 * time.Millisecond, 2 * time.Second} {
		for range 100 {
			if got := channelSlotRetryDelay(base); got < base/2 || got > base {
				t.Fatalf("delay %s outside [%s, %s]", got, base/2, base)
			}
		}
	}
}

func TestLocalRateLimitEvictionRespectsEntryOwnLimit(t *testing.T) {
	coordinator := NewCoordinatorWithRedis(nil, "test")
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		allowed, err := coordinator.Allow(ctx, "login:locked", 5, time.Minute)
		if err != nil || !allowed {
			t.Fatalf("login attempt %d = (%v, %v), want allowed", i, allowed, err)
		}
	}
	if allowed, err := coordinator.Allow(ctx, "login:locked", 5, time.Minute); err != nil || allowed {
		t.Fatalf("6th login attempt = (%v, %v), want blocked", allowed, err)
	}
	for i := 0; i < maxLocalRateEntries; i++ {
		key := fmt.Sprintf("flood:%d", i)
		if _, err := coordinator.Allow(ctx, key, 600, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	// Triggering a high-limit endpoint must not evict the already rate-limited low-limit entry.
	if allowed, err := coordinator.Allow(ctx, "login:locked", 5, time.Minute); err != nil || allowed {
		t.Fatalf("locked entry was evicted and allowed again: (%v, %v)", allowed, err)
	}
}

func TestLocalHasActiveSlotPrunesExpiredEmptyScopeMap(t *testing.T) {
	coordinator := NewCoordinatorWithRedis(nil, "test")
	coordinator.localSlots["channel:expired"] = map[string]time.Time{"tok": time.Now().Add(-time.Second)}
	active, err := coordinator.HasActiveSlot(context.Background(), "channel:expired")
	if err != nil || active {
		t.Fatalf("HasActiveSlot = (%v, %v), want (false, nil)", active, err)
	}
	if _, exists := coordinator.localSlots["channel:expired"]; exists {
		t.Fatal("expected empty expired scope map to be removed")
	}
}

func TestParseRedisOptionsFallbackPasswordWithSpecialChars(t *testing.T) {
	opts, err := parseRedisOptions("redis://redis:6379/0", "p@ss/w?rd#1%2")
	if err != nil {
		t.Fatalf("parseRedisOptions failed: %v", err)
	}
	if opts.Password != "p@ss/w?rd#1%2" {
		t.Fatalf("password = %q, want exact fallback password", opts.Password)
	}
	optsEmbedded, err := parseRedisOptions("redis://:urlpass@redis:6379/0", "ignored")
	if err != nil {
		t.Fatalf("parseRedisOptions embedded failed: %v", err)
	}
	if optsEmbedded.Password != "urlpass" {
		t.Fatalf("embedded password = %q, want urlpass", optsEmbedded.Password)
	}
}

func TestLocalRateLimitNamespacesIsolateUnauthenticatedFlood(t *testing.T) {
	coordinator := NewCoordinatorWithRedis(nil, "test")
	ctx := context.Background()
	for i := 0; i < maxLocalRateNamespaceEntries; i++ {
		key := fmt.Sprintf("login-account:spray-%d", i)
		if allowed, err := coordinator.Allow(ctx, key, 1, time.Hour); err != nil || !allowed {
			t.Fatalf("spray %d = (%v, %v), want allowed", i, allowed, err)
		}
	}
	if allowed, err := coordinator.Allow(ctx, "login-account:overflow", 1, time.Hour); err != nil || allowed {
		t.Fatalf("saturated namespace allowed overflow key: (%v, %v)", allowed, err)
	}
	if allowed, err := coordinator.Allow(ctx, "tasks:user-1", 5, time.Minute); err != nil || !allowed {
		t.Fatalf("authenticated tasks namespace blocked by login-account flood: (%v, %v)", allowed, err)
	}
}
