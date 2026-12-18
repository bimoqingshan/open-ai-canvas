package app

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestKeyedMutexAllowsDifferentKeysConcurrently(t *testing.T) {
	var km keyedMutex
	enteredA := make(chan struct{})
	enteredB := make(chan struct{})
	release := make(chan struct{})

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		unlock := km.Lock("user:a")
		defer unlock()
		close(enteredA)
		<-release
	}()
	go func() {
		defer wg.Done()
		unlock := km.Lock("user:b")
		defer unlock()
		close(enteredB)
		<-release
	}()

	select {
	case <-enteredA:
	case <-time.After(2 * time.Second):
		t.Fatal("user:a did not acquire lock")
	}
	select {
	case <-enteredB:
	case <-time.After(2 * time.Second):
		t.Fatal("user:b was blocked by user:a")
	}
	close(release)
	wg.Wait()

	km.mu.Lock()
	remaining := len(km.entries)
	km.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected 0 remaining lock entries, got %d", remaining)
	}
}

func TestKeyedMutexSharedLocksAllowConcurrentUsersAndBlockExclusiveWriters(t *testing.T) {
	var km keyedMutex
	enteredA := make(chan struct{})
	enteredB := make(chan struct{})
	releaseReaders := make(chan struct{})

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		unlock := km.LockSpecs(
			storageLockSpec{key: storageLockKeyAnnouncement, shared: true},
			storageLockSpec{key: storageLockKeyAppearance, shared: true},
			storageLockSpec{key: "user:a"},
		)
		defer unlock()
		close(enteredA)
		<-releaseReaders
	}()
	go func() {
		defer wg.Done()
		unlock := km.LockSpecs(
			storageLockSpec{key: storageLockKeyAnnouncement, shared: true},
			storageLockSpec{key: storageLockKeyAppearance, shared: true},
			storageLockSpec{key: "user:b"},
		)
		defer unlock()
		close(enteredB)
		<-releaseReaders
	}()

	select {
	case <-enteredA:
	case <-time.After(2 * time.Second):
		t.Fatal("user:a shared reader did not acquire lock")
	}
	select {
	case <-enteredB:
	case <-time.After(2 * time.Second):
		t.Fatal("user:b shared reader was blocked by user:a")
	}

	writerEntered := make(chan struct{})
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		unlock := km.LockSpecs(storageLockSpec{key: storageLockKeyAnnouncement}, storageLockSpec{key: "user:admin"})
		defer unlock()
		close(writerEntered)
	}()

	select {
	case <-writerEntered:
		t.Fatal("exclusive writer acquired announcement lock while shared readers held it")
	case <-time.After(50 * time.Millisecond):
	}

	close(releaseReaders)
	wg.Wait()

	select {
	case <-writerEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("exclusive writer did not acquire lock after readers released")
	}
	<-writerDone
}

func TestKeyedMutexSerializesSameKeyAndDoubleUnlockSafe(t *testing.T) {
	var km keyedMutex
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	var counter int

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				unlock := km.Lock("user:same")
				cur := inFlight.Add(1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				counter++
				inFlight.Add(-1)
				unlock()
				unlock() // idempotent
			}
		}()
	}
	wg.Wait()

	if maxInFlight.Load() != 1 {
		t.Fatalf("expected strict mutual exclusion on same key, got maxInFlight=%d", maxInFlight.Load())
	}
	if counter != 320 {
		t.Fatalf("expected counter=320, got %d", counter)
	}
	km.mu.Lock()
	remaining := len(km.entries)
	km.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected 0 remaining lock entries, got %d", remaining)
	}
}

func TestKeyedMutexLockKeysDeadlockFreeAndDeduplicates(t *testing.T) {
	var km keyedMutex
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				var unlock func()
				if (id+j)%2 == 0 {
					unlock = km.LockKeys("user:c", "user:a", "user:b", "user:a", "global:appearance")
				} else {
					unlock = km.LockKeys("global:appearance", "user:b", "user:c", "user:a", "user:c")
				}
				unlock()
				unlock()
			}
		}(i)
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("LockKeys deadlocked under reversed key orders")
	}
	km.mu.Lock()
	remaining := len(km.entries)
	km.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected 0 remaining lock entries, got %d", remaining)
	}
}
