package store_test

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func TestBuildGCSV4SignedURLFormatAndRSASignature(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer := &store.RSAPrivateKeyBlobSigner{
		Email: "abr-srv@cache-node.iam.gserviceaccount.com",
		Key:   priv,
	}
	fixedNow := time.Date(2026, 12, 13, 15, 0, 0, 0, time.UTC)

	signedURL, err := store.BuildGCSV4SignedURL(
		signer,
		"abr-test-cache",
		"abr-v1/blobs/sha256/ab/abcdef0123456789",
		http.MethodGet,
		5*time.Minute,
		fixedNow,
	)
	if err != nil {
		t.Fatalf("BuildGCSV4SignedURL failed: %v", err)
	}
	u, err := url.Parse(signedURL)
	if err != nil {
		t.Fatalf("invalid signed URL: %v", err)
	}
	if u.Scheme != "https" || u.Host != "storage.googleapis.com" {
		t.Fatalf("unexpected scheme/host: %s://%s", u.Scheme, u.Host)
	}
	if u.Path != "/abr-test-cache/abr-v1/blobs/sha256/ab/abcdef0123456789" {
		t.Fatalf("unexpected path: %s", u.Path)
	}
	q := u.Query()
	if q.Get("X-Goog-Algorithm") != "GOOG4-RSA-SHA256" ||
		q.Get("X-Goog-Date") != "20261213T150000Z" ||
		q.Get("X-Goog-Expires") != "300" ||
		q.Get("X-Goog-SignedHeaders") != "host" ||
		!strings.HasPrefix(q.Get("X-Goog-Credential"), "abr-srv@cache-node.iam.gserviceaccount.com/20261213/auto/storage/goog4_request") {
		t.Fatalf("unexpected query params: %v", q)
	}

	// Recompute canonical string-to-sign and verify RSA-SHA256 signature mathematically.
	sigHex := q.Get("X-Goog-Signature")
	sigBytes, err := hex.DecodeString(sigHex)
	if err != nil || len(sigBytes) == 0 {
		t.Fatalf("invalid hex signature: %v", err)
	}
	rawQueryNoSig := strings.Split(u.RawQuery, "&X-Goog-Signature=")[0]
	canonicalReq := strings.Join([]string{
		"GET",
		u.Path,
		rawQueryNoSig,
		"host:storage.googleapis.com\n",
		"host",
		"UNSIGNED-PAYLOAD",
	}, "\n")
	crHash := sha256.Sum256([]byte(canonicalReq))
	sts := strings.Join([]string{
		"GOOG4-RSA-SHA256",
		"20261213T150000Z",
		"20261213/auto/storage/goog4_request",
		hex.EncodeToString(crHash[:]),
	}, "\n")
	stsHash := sha256.Sum256([]byte(sts))
	if err := rsa.VerifyPKCS1v15(&priv.PublicKey, crypto.SHA256, stsHash[:], sigBytes); err != nil {
		t.Fatalf("RSA V4 signature verification failed: %v", err)
	}
}
