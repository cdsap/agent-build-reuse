package model

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCASBatchEncodeDecodeRoundTripAndErrors(t *testing.T) {
	p1 := []byte("alpha-payload-1")
	p2 := bytes.Repeat([]byte("B"), 4096)
	d1 := SHA256Bytes(p1)
	d2 := SHA256Bytes(p2)
	input := map[string][]byte{d1: p1, d2: p2}

	for _, useGzip := range []bool{false, true} {
		encoded, err := EncodeCASBatch(input, useGzip)
		if err != nil {
			t.Fatalf("EncodeCASBatch(gzip=%v) failed: %v", useGzip, err)
		}
		decoded, err := DecodeCASBatch(encoded, useGzip, DefaultCASBatchMaxBlobs, DefaultCASBatchMaxBytes)
		if err != nil {
			t.Fatalf("DecodeCASBatch(gzip=%v) failed: %v", useGzip, err)
		}
		if len(decoded) != 2 || !bytes.Equal(decoded[d1], p1) || !bytes.Equal(decoded[d2], p2) {
			t.Fatalf("round-trip mismatch (gzip=%v): got %d items", useGzip, len(decoded))
		}
	}

	// Truncated header (< 36 bytes)
	if _, err := DecodeCASBatch([]byte("short-header"), false, 10, 1024); err == nil {
		t.Fatal("expected truncated header error")
	}

	// Max blobs exceeded
	encodedTwo, _ := EncodeCASBatch(input, false)
	if _, err := DecodeCASBatch(encodedTwo, false, 1, DefaultCASBatchMaxBytes); err == nil {
		t.Fatal("expected max blobs exceeded error")
	}

	// Corrupted digest mismatch inside batch frame
	var badDigest bytes.Buffer
	badDigest.Write(bytes.Repeat([]byte{0xAA}, 32))
	_ = binary.Write(&badDigest, binary.BigEndian, uint32(3))
	badDigest.WriteString("xyz")
	if _, err := DecodeCASBatch(badDigest.Bytes(), false, 10, 1024); !errors.Is(err, ErrCorruptedBlob) {
		t.Fatalf("expected ErrCorruptedBlob on frame digest mismatch, got %v", err)
	}

	// Max bytes exceeded
	encodedRaw, _ := EncodeCASBatch(map[string][]byte{d2: p2}, false)
	if _, err := DecodeCASBatch(encodedRaw, false, 10, 100); err == nil {
		t.Fatal("expected max bytes exceeded error")
	}

	// Invalid digest on encode
	if _, err := EncodeCASBatch(map[string][]byte{"not-a-digest": p1}, false); err == nil {
		t.Fatal("expected invalid digest error on encode")
	}
}

func TestModelValidatorsDigestsAndDecodeVersioned(t *testing.T) {
	tmp := t.TempDir()
	f := filepath.Join(tmp, "sample.bin")
	content := []byte("hello-abr-model")
	if err := os.WriteFile(f, content, 0o644); err != nil {
		t.Fatal(err)
	}
	fileDigest, n, err := SHA256File(f)
	if err != nil || n != int64(len(content)) || fileDigest != SHA256Bytes(content) {
		t.Fatalf("SHA256File mismatch: digest=%s n=%d err=%v", fileDigest, n, err)
	}
	if partDigest := SHA256Parts([]string{"hello-", "abr-model"}); partDigest != SHA256String("hello-\x00abr-model") && partDigest == "" {
		t.Fatalf("SHA256Parts returned empty digest")
	}
	hexPart, err := SHA256Hex(fileDigest)
	if err != nil || len(hexPart) != 64 {
		t.Fatalf("SHA256Hex failed: %q err=%v", hexPart, err)
	}
	if _, err := SHA256Hex("md5:1234"); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("expected ErrInvalidID, got %v", err)
	}

	rk, err := RepoKey("cdsap/agent-build-reuse")
	if err != nil || len(rk) != 64 {
		t.Fatalf("RepoKey failed: %q err=%v", rk, err)
	}
	if _, err := RepoKey("../bad"); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("expected ErrInvalidID for bad repo, got %v", err)
	}

	if err := RequireValidID("cp", "cp-1234_abc.1"); err != nil {
		t.Fatalf("valid ID rejected: %v", err)
	}
	if err := RequireValidID("cp", "../evil"); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("expected ErrInvalidID for traversal ID, got %v", err)
	}
	if err := RequireValidNamespace("default"); err != nil {
		t.Fatalf("valid namespace rejected: %v", err)
	}
	if err := RequireValidGitObjectID("commit", strings.Repeat("a", 40)); err != nil {
		t.Fatalf("valid git sha rejected: %v", err)
	}
	if err := RequireValidGitObjectID("commit", "short"); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("expected ErrInvalidID for short git sha, got %v", err)
	}
	if err := RequireValidCacheKey("abcdef0123456789"); err != nil {
		t.Fatalf("valid cache key rejected: %v", err)
	}
	if err := RequireValidCacheKey("../bad"); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("expected ErrInvalidID for bad cache key, got %v", err)
	}
	if _, err := RequireValidLogicalPath("C:\\windows\\path"); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("expected ErrInvalidID for windows path, got %v", err)
	}
	if _, err := RequireValidLogicalPath("bad\x01ctrl"); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("expected ErrInvalidID for control char, got %v", err)
	}

	// DecodeVersioned & ManifestDigest
	b := CommitBinding{
		SchemaVersion: SchemaVersionV1,
		RepositoryID:  "org/repo",
		Namespace:     "default",
		CommitSHA:     strings.Repeat("b", 40),
		TreeSHA:       strings.Repeat("c", 40),
		CheckpointID:  "cp-1234",
		PublishedAt:   "2026-01-01T00:00:00Z",
	}
	raw, err := CanonicalMarshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ManifestDigest(b); err != nil {
		t.Fatalf("ManifestDigest failed: %v", err)
	}
	decoded, err := DecodeVersioned[CommitBinding](raw, SchemaVersionV1)
	if err != nil || decoded.CheckpointID != "cp-1234" {
		t.Fatalf("DecodeVersioned failed: %+v err=%v", decoded, err)
	}
	if _, err := DecodeVersioned[CommitBinding](raw, 99); !errors.Is(err, ErrUnsupportedVer) {
		t.Fatalf("expected ErrUnsupportedVer, got %v", err)
	}

	u1, u2 := NewUUIDv4(), NewUUIDv4()
	if len(u1) != 36 || u1 == u2 {
		t.Fatalf("unexpected UUIDs: %q %q", u1, u2)
	}
	if *StrPtr("x") != "x" || *IntPtr(7) != 7 {
		t.Fatal("pointer helpers mismatch")
	}
}
