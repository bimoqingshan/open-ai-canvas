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
	mu      sync.RWMutex
	refs    int
	version uint64
}

type storageLockSpec struct {
	key    string
	shared bool
}

// keyedMutex provides deadlock-free per-key mutual exclusion (with optional
// shared read locks) and automatic entry cleanup once no goroutines hold or
// wait on a key.
type keyedMutex struct {
	mu      sync.Mutex
	entries map[string]*keyedMutexEntry
}

func (k *keyedMutex) acquire(key string, shared bool) *keyedMutexEntry {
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
	if shared {
		entry.mu.RLock()
	} else {
		entry.mu.Lock()
		entry.version++
	}
	return entry
}

// 保持条目存活但不持锁扫描。写入版本发生变化时，清理任务须放弃本轮候选。
func (k *keyedMutex) observe(key string) (*keyedMutexEntry, uint64) {
	entry := k.acquire(key, true)
	version := entry.version
	entry.mu.RUnlock()
	return entry, version
}

func (k *keyedMutex) release(key string, entry *keyedMutexEntry, shared bool) {
	if shared {
		entry.mu.RUnlock()
	} else {
		entry.mu.Unlock()
	}
	k.dropRef(key, entry)
}
func (k *keyedMutex) dropRef(key string, entry *keyedMutexEntry) {
	k.mu.Lock()
	entry.refs--
	if entry.refs == 0 {
		delete(k.entries, key)
	}
	k.mu.Unlock()
}

func (k *keyedMutex) Lock(key string) func() {
	entry := k.acquire(key, false)
	var released atomic.Bool
	return func() {
		if released.CompareAndSwap(false, true) {
			k.release(key, entry, false)
		}
	}
}

func (k *keyedMutex) RLock(key string) func() {
	entry := k.acquire(key, true)
	var released atomic.Bool
	return func() {
		if released.CompareAndSwap(false, true) {
			k.release(key, entry, true)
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
	specs := make([]storageLockSpec, len(keys))
	for i, key := range keys {
		specs[i] = storageLockSpec{key: key}
	}
	return k.LockSpecs(specs...)
}

// LockSpecs deduplicates and sorts lock requests lexicographically before
// acquiring them. If the same key is requested as both shared and exclusive,
// it upgrades to exclusive.
func (k *keyedMutex) LockSpecs(specs ...storageLockSpec) func() {
	if len(specs) == 0 {
		return func() {}
	}
	if len(specs) == 1 {
		if specs[0].shared {
			return k.RLock(specs[0].key)
		}
		return k.Lock(specs[0].key)
	}
	sorted := make([]storageLockSpec, len(specs))
	copy(sorted, specs)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].key != sorted[j].key {
			return sorted[i].key < sorted[j].key
		}
		return !sorted[i].shared && sorted[j].shared
	})
	unique := sorted[:0]
	for _, spec := range sorted {
		if len(unique) == 0 || unique[len(unique)-1].key != spec.key {
			unique = append(unique, spec)
		} else if !spec.shared {
			unique[len(unique)-1].shared = false
		}
	}
	entries := make([]*keyedMutexEntry, len(unique))
	for i, spec := range unique {
		entries[i] = k.acquire(spec.key, spec.shared)
	}
	var released atomic.Bool
	return func() {
		if !released.CompareAndSwap(false, true) {
			return
		}
		for i := len(unique) - 1; i >= 0; i-- {
			k.release(unique[i].key, entries[i], unique[i].shared)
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

func (s *Service) lockStorageSpecs(specs ...storageLockSpec) func() {
	return s.storageMu.LockSpecs(specs...)
}
