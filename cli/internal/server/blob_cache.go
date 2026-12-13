package server

import "sync"

const DefaultMaxKnownBlobs = 100_000

// knownBlobSet is a bounded, concurrency-safe positive presence cache for immutable
// content-addressed SHA-256 blobs. Negative (404) results are never cached.
type knownBlobSet struct {
	mu      sync.RWMutex
	maxSize int
	entries map[string]struct{}
	order   []string
	head    int
}

func newKnownBlobSet(maxSize int) *knownBlobSet {
	if maxSize <= 0 {
		maxSize = DefaultMaxKnownBlobs
	}
	return &knownBlobSet{
		maxSize: maxSize,
		entries: make(map[string]struct{}),
	}
}

func (k *knownBlobSet) Has(key string) bool {
	if k == nil {
		return false
	}
	k.mu.RLock()
	_, ok := k.entries[key]
	k.mu.RUnlock()
	return ok
}

func (k *knownBlobSet) Add(key string) {
	if k == nil {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, exists := k.entries[key]; exists {
		return
	}
	if len(k.order) < k.maxSize {
		k.order = append(k.order, key)
	} else {
		evict := k.order[k.head]
		delete(k.entries, evict)
		k.order[k.head] = key
		k.head = (k.head + 1) % k.maxSize
	}
	k.entries[key] = struct{}{}
}
