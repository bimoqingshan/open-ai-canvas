package app

import (
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	storageLockKeyAppearance   = "global:appearance"
	storageLockKeyAnnouncement = "global:announcement"
)

type keyedMutexEntry struct {
	mu   sync.Mutex
	refs int
}

// keyedMutex provides deadlock-free per-key mutual exclusion with automatic
// entry cleanup once no goroutines hold or wait on a key.
type keyedMutex struct {
	mu      sync.Mutex
	entries map[string]*keyedMutexEntry
}

func (k *keyedMutex) acquire(key string) *keyedMutexEntry {
	k.mu.Lock()
	if k.entries == nil {
		k.entries = make(map[string]*keyedMutexEntry)
	}
	entry := k.entries[key]
	if entry == nil {
		entry = &keyedMutexEntry{}
		k.entries[key] = entry
	}
	entry.refs++
	k.mu.Unlock()
	entry.mu.Lock()
	return entry
}

func (k *keyedMutex) release(key string, entry *keyedMutexEntry) {
	entry.mu.Unlock()
	k.mu.Lock()
	entry.refs--
	if entry.refs == 0 {
		delete(k.entries, key)
	}
	k.mu.Unlock()
}

func (k *keyedMutex) Lock(key string) func() {
	entry := k.acquire(key)
	var released atomic.Bool
	return func() {
		if released.CompareAndSwap(false, true) {
			k.release(key, entry)
		}
	}
}

// LockKeys deduplicates and sorts keys lexicographically before acquiring them
// so multi-key operations cannot deadlock regardless of input ordering.
func (k *keyedMutex) LockKeys(keys ...string) func() {
	if len(keys) == 0 {
		return func() {}
	}
	if len(keys) == 1 {
		return k.Lock(keys[0])
	}
	sorted := make([]string, len(keys))
	copy(sorted, keys)
	sort.Strings(sorted)
	unique := sorted[:0]
	for _, key := range sorted {
		if len(unique) == 0 || unique[len(unique)-1] != key {
			unique = append(unique, key)
		}
	}
	entries := make([]*keyedMutexEntry, len(unique))
	for i, key := range unique {
		entries[i] = k.acquire(key)
	}
	var released atomic.Bool
	return func() {
		if !released.CompareAndSwap(false, true) {
			return
		}
		for i := len(unique) - 1; i >= 0; i-- {
			k.release(unique[i], entries[i])
		}
	}
}

func storageLockUserKey(userID string) string {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return "user:__empty__"
	}
	return "user:" + userID
}

func (s *Service) lockUserStorage(userID string) func() {
	return s.storageMu.Lock(storageLockUserKey(userID))
}

func (s *Service) lockStorageKeys(keys ...string) func() {
	return s.storageMu.LockKeys(keys...)
}
