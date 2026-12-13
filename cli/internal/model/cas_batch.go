package model

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"
)

const (
	CASBatchContentType      = "application/x-abr-cas-batch-v1"
	DefaultCASBatchMaxBlobs  = 512
	DefaultCASBatchMaxBytes  = 32 * 1024 * 1024 // 32 MiB uncompressed per batch
	casBatchHeaderRecordSize = 32 + 4           // 32-byte raw SHA-256 + 4-byte uint32 length
)

// EncodeCASBatch encodes blobs (digest -> bytes) in deterministic sorted digest order
// into compact binary framing (32-byte raw SHA-256 + 4-byte uint32 big-endian length + data),
// optionally gzip-compressed.
func EncodeCASBatch(blobs map[string][]byte, useGzip bool) ([]byte, error) {
	digests := make([]string, 0, len(blobs))
	for d := range blobs {
		digests = append(digests, d)
	}
	sort.Strings(digests)

	var buf bytes.Buffer
	var out io.Writer = &buf
	var gw *gzip.Writer
	if useGzip {
		gw, _ = gzip.NewWriterLevel(&buf, gzip.BestSpeed)
		out = gw
	}

	var hdr [casBatchHeaderRecordSize]byte
	for _, d := range digests {
		hexPart, err := SHA256Hex(d)
		if err != nil {
			return nil, err
		}
		rawHash, err := hex.DecodeString(hexPart)
		if err != nil || len(rawHash) != 32 {
			return nil, fmt.Errorf("%w: invalid sha256 digest %q", ErrInvalidID, d)
		}
		data := blobs[d]
		copy(hdr[:32], rawHash)
		binary.BigEndian.PutUint32(hdr[32:36], uint32(len(data)))
		if _, err := out.Write(hdr[:]); err != nil {
			return nil, err
		}
		if len(data) > 0 {
			if _, err := out.Write(data); err != nil {
				return nil, err
			}
		}
	}
	if gw != nil {
		if err := gw.Close(); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

// DecodeCASBatch decodes a binary-framed CAS batch payload (gzip-decompressed when isGzip=true),
// enforcing maxBlobs and maxTotalBytes limits and verifying every blob's SHA-256 digest.
func DecodeCASBatch(raw []byte, isGzip bool, maxBlobs int, maxTotalBytes int64) (map[string][]byte, error) {
	if maxBlobs <= 0 {
		maxBlobs = DefaultCASBatchMaxBlobs
	}
	if maxTotalBytes <= 0 {
		maxTotalBytes = DefaultCASBatchMaxBytes
	}
	var rd io.Reader = bytes.NewReader(raw)
	if isGzip {
		gr, err := gzip.NewReader(rd)
		if err != nil {
			return nil, fmt.Errorf("invalid gzip CAS batch: %w", err)
		}
		defer gr.Close()
		rd = gr
	}

	result := make(map[string][]byte)
	var (
		hdr        [casBatchHeaderRecordSize]byte
		totalBytes int64
	)
	for {
		_, err := io.ReadFull(rd, hdr[:])
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("truncated CAS batch record header: %w", err)
		}
		if len(result) >= maxBlobs {
			return nil, fmt.Errorf("CAS batch exceeds max blobs limit (%d)", maxBlobs)
		}
		digest := SHA256Prefix + hex.EncodeToString(hdr[:32])
		length := int64(binary.BigEndian.Uint32(hdr[32:36]))
		totalBytes += length
		if totalBytes > maxTotalBytes {
			return nil, fmt.Errorf("CAS batch exceeds max uncompressed bytes (%d)", maxTotalBytes)
		}
		data := make([]byte, length)
		if length > 0 {
			if _, err := io.ReadFull(rd, data); err != nil {
				return nil, fmt.Errorf("truncated CAS batch payload for %s: %w", digest, err)
			}
		}
		actual := SHA256Bytes(data)
		if actual != digest {
			return nil, fmt.Errorf("%w: CAS batch digest mismatch for %s (actual %s)", ErrCorruptedBlob, digest, actual)
		}
		result[digest] = data
	}
	return result, nil
}
