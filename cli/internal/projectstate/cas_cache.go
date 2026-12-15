package projectstate

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

type restoreBlobPool struct {
	mu          sync.Mutex
	maxMemBytes int64
	memUsed     int64
	spillDir    string
	memBlobs    map[string][]byte
	spillFiles  map[string]string
	blobSizes   map[string]int64
	blobErrs    map[string]error
	refCounts   map[string]int
	spilledCnt  atomic.Int64
}

func newRestoreBlobPool(wsAbs string, maxMemBytes int64) (*restoreBlobPool, func(), error) {
	dir, cleanup, err := workspaceTempDir(wsAbs, "abr-cas-pool-*")
	if err != nil {
		return nil, func() {}, err
	}
	return &restoreBlobPool{
		maxMemBytes: maxMemBytes,
		spillDir:    dir,
		memBlobs:    map[string][]byte{},
		spillFiles:  map[string]string{},
		blobSizes:   map[string]int64{},
		blobErrs:    map[string]error{},
		refCounts:   map[string]int{},
	}, cleanup, nil
}

func (p *restoreBlobPool) SetRefCounts(counts map[string]int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refCounts = counts
}

func (p *restoreBlobPool) Put(digest string, data []byte, err error) {
	if err != nil {
		p.mu.Lock()
		p.blobErrs[digest] = err
		p.mu.Unlock()
		return
	}
	if data == nil {
		return
	}
	sz := int64(len(data))
	p.mu.Lock()
	if p.memUsed+sz <= p.maxMemBytes {
		p.memBlobs[digest] = data
		p.blobSizes[digest] = sz
		p.memUsed += sz
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()

	hexPart, herr := model.SHA256Hex(digest)
	if herr != nil {
		hexPart = model.SHA256String(digest)
	}
	spillPath := filepath.Join(p.spillDir, hexPart)
	if werr := os.WriteFile(spillPath, data, 0o600); werr != nil {
		p.mu.Lock()
		p.blobErrs[digest] = werr
		p.mu.Unlock()
		return
	}
	p.spilledCnt.Add(1)
	p.mu.Lock()
	p.spillFiles[digest] = spillPath
	p.blobSizes[digest] = sz
	p.mu.Unlock()
}

func (p *restoreBlobPool) WriteToFile(digest, dest string, mode os.FileMode) (int64, string) {
	p.mu.Lock()
	if err, hasErr := p.blobErrs[digest]; hasErr {
		p.mu.Unlock()
		if errors.Is(err, model.ErrCorruptedBlob) {
			return 0, "CORRUPTED_BLOB: " + err.Error()
		}
		return 0, "BLOB_READ_ERROR: " + err.Error()
	}
	memData, inMem := p.memBlobs[digest]
	spillPath, inSpill := p.spillFiles[digest]
	sz := p.blobSizes[digest]
	p.mu.Unlock()

	if !inMem && !inSpill {
		return 0, "BLOB_MISSING: " + digest
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return 0, "MKDIR_FAILED: " + err.Error()
	}
	if inMem {
		if err := os.WriteFile(dest, memData, mode); err != nil {
			return 0, "WRITE_FAILED: " + err.Error()
		}
	} else {
		in, err := os.Open(spillPath)
		if err != nil {
			return 0, "BLOB_READ_ERROR: " + err.Error()
		}
		out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			_ = in.Close()
			return 0, "WRITE_FAILED: " + err.Error()
		}
		_, copyErr := io.Copy(out, in)
		closeErr := out.Close()
		_ = in.Close()
		if copyErr != nil {
			return 0, "WRITE_FAILED: " + copyErr.Error()
		}
		if closeErr != nil {
			return 0, "WRITE_FAILED: " + closeErr.Error()
		}
	}

	p.release(digest)
	return sz, ""
}

func (p *restoreBlobPool) release(digest string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.refCounts[digest] > 0 {
		p.refCounts[digest]--
	}
	if p.refCounts[digest] == 0 {
		if b, ok := p.memBlobs[digest]; ok {
			p.memUsed -= int64(len(b))
			delete(p.memBlobs, digest)
		}
		if sp, ok := p.spillFiles[digest]; ok {
			_ = os.Remove(sp)
			delete(p.spillFiles, digest)
		}
	}
}
