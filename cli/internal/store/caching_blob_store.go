package store

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

// CachingBlobStore is a composable read-through / write-through local disk CAS cache
// wrapping an upstream BlobStore. It verifies SHA-256 on every local read, auto-recovers
// from local corruption via Upstream, supports BatchBlobTransferStore delta fetches,
// and bounds disk usage via LRU/mtime pruning when MaxBytes > 0.
type CachingBlobStore struct {
	Upstream BlobStore
	CacheDir string
	MaxBytes int64

	LocalHits   atomic.Int64
	LocalMisses atomic.Int64
	pruneMu     sync.Mutex
}

func NewCachingBlobStore(upstream BlobStore, cacheDir string, maxBytes int64) *CachingBlobStore {
	return &CachingBlobStore{
		Upstream: upstream,
		CacheDir: cacheDir,
		MaxBytes: maxBytes,
	}
}

func (c *CachingBlobStore) blobPath(digest string) (string, error) {
	hexPart, err := model.SHA256Hex(digest)
	if err != nil {
		return "", err
	}
	return filepath.Join(c.CacheDir, "blobs", "sha256", hexPart[:2], hexPart), nil
}

func (c *CachingBlobStore) readLocal(digest string) ([]byte, bool) {
	p, err := c.blobPath(digest)
	if err != nil {
		return nil, false
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, false
	}
	if model.SHA256Bytes(data) != digest {
		// Corrupted local cache entry: evict and fall through to upstream recovery.
		_ = os.Remove(p)
		return nil, false
	}
	now := time.Now()
	_ = os.Chtimes(p, now, now)
	return data, true
}

func (c *CachingBlobStore) writeLocal(digest string, data []byte) {
	p, err := c.blobPath(digest)
	if err != nil {
		return
	}
	_ = writeAtomicReplace(p, data)
}

func (c *CachingBlobStore) Put(data []byte) (model.BlobRef, error) {
	ref, err := c.Upstream.Put(data)
	if err != nil {
		return model.BlobRef{}, err
	}
	c.writeLocal(ref.Digest, data)
	return ref, nil
}

func (c *CachingBlobStore) Get(digest string) ([]byte, error) {
	if data, ok := c.readLocal(digest); ok {
		c.LocalHits.Add(1)
		return data, nil
	}
	c.LocalMisses.Add(1)
	data, err := c.Upstream.Get(digest)
	if err != nil || data == nil {
		return data, err
	}
	c.writeLocal(digest, data)
	return data, nil
}

func (c *CachingBlobStore) Exists(digest string) (bool, error) {
	if _, ok := c.readLocal(digest); ok {
		return true, nil
	}
	return c.Upstream.Exists(digest)
}

func (c *CachingBlobStore) FindMissing(digests []string) (map[string]bool, error) {
	if bp, ok := c.Upstream.(BatchBlobPresenceStore); ok {
		return bp.FindMissing(digests)
	}
	missing := map[string]bool{}
	for _, d := range digests {
		ok, err := c.Upstream.Exists(d)
		if err != nil {
			return nil, err
		}
		if !ok {
			missing[d] = true
		}
	}
	return missing, nil
}

func (c *CachingBlobStore) PutBatch(blobs map[string][]byte) error {
	if bt, ok := c.Upstream.(BatchBlobTransferStore); ok {
		if err := bt.PutBatch(blobs); err != nil {
			return err
		}
		for d, data := range blobs {
			c.writeLocal(d, data)
		}
		return nil
	}
	for _, data := range blobs {
		if _, err := c.Put(data); err != nil {
			return err
		}
	}
	return nil
}

// GetBatch satisfies all valid locally-cached blobs from disk first, sending only
// missing digests to the upstream BatchBlobTransferStore (or single Get fallback).
func (c *CachingBlobStore) GetBatch(digests []string) (map[string][]byte, error) {
	out := make(map[string][]byte, len(digests))
	var misses []string
	seen := make(map[string]bool, len(digests))
	for _, d := range digests {
		if seen[d] {
			continue
		}
		seen[d] = true
		if data, ok := c.readLocal(d); ok {
			c.LocalHits.Add(1)
			out[d] = data
		} else {
			c.LocalMisses.Add(1)
			misses = append(misses, d)
		}
	}
	if len(misses) == 0 {
		return out, nil
	}
	if bt, ok := c.Upstream.(BatchBlobTransferStore); ok {
		fetched, err := bt.GetBatch(misses)
		if err != nil {
			return nil, err
		}
		for d, data := range fetched {
			c.writeLocal(d, data)
			out[d] = data
		}
		return out, nil
	}
	for _, d := range misses {
		data, err := c.Upstream.Get(d)
		if err != nil {
			return nil, err
		}
		if data != nil {
			c.writeLocal(d, data)
			out[d] = data
		}
	}
	return out, nil
}

// Prune removes the least-recently-used local cache files until total size <= MaxBytes.
// No-op when MaxBytes <= 0.
func (c *CachingBlobStore) Prune() (evictedFiles int, freedBytes int64, err error) {
	if c.MaxBytes <= 0 {
		return 0, 0, nil
	}
	c.pruneMu.Lock()
	defer c.pruneMu.Unlock()

	root := filepath.Join(c.CacheDir, "blobs", "sha256")
	if _, err := os.Stat(root); os.IsNotExist(err) {
		return 0, 0, nil
	}
	type fileEntry struct {
		path    string
		size    int64
		modTime time.Time
	}
	var (
		entries []fileEntry
		total   int64
	)
	walkErr := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil || !info.Mode().IsRegular() {
			return nil
		}
		entries = append(entries, fileEntry{path: p, size: info.Size(), modTime: info.ModTime()})
		total += info.Size()
		return nil
	})
	if walkErr != nil {
		return 0, 0, walkErr
	}
	if total <= c.MaxBytes {
		return 0, 0, nil
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].modTime.Equal(entries[j].modTime) {
			return entries[i].path < entries[j].path
		}
		return entries[i].modTime.Before(entries[j].modTime)
	})
	for _, e := range entries {
		if total <= c.MaxBytes {
			break
		}
		if rmErr := os.Remove(e.path); rmErr == nil {
			total -= e.size
			evictedFiles++
			freedBytes += e.size
		}
	}
	return evictedFiles, freedBytes, nil
}
