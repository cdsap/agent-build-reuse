package model

import (
	"strings"
	"testing"
)

func TestEd25519SignVerifyAndAntiDowngrade(t *testing.T) {
	priv, pub, err := GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	if !IsEd25519PrivateKey(priv) || !IsEd25519PublicKey(pub) {
		t.Fatalf("unexpected key prefixes: priv=%q pub=%q", priv, pub)
	}

	payload := []byte(`{"checkpointId":"cp-1","schemaVersion":1}`)
	sig := SignManifest(priv, "cdsap/demo", "default", payload)
	if !strings.HasPrefix(sig, Ed25519SignaturePrefix) {
		t.Fatalf("expected ed25519: signature prefix, got %q", sig)
	}

	// Public key verifies validly
	if !VerifyManifest(pub, "cdsap/demo", "default", payload, sig) {
		t.Fatalf("expected valid Ed25519 signature to verify with public key")
	}
	// Private key can also verify locally
	if !VerifyManifest(priv, "cdsap/demo", "default", payload, sig) {
		t.Fatalf("expected valid Ed25519 signature to verify with private key")
	}

	// Public key MUST NOT be able to sign
	if pubSig := SignManifest(pub, "cdsap/demo", "default", payload); pubSig != "" {
		t.Fatalf("public key must not sign manifests, got %q", pubSig)
	}

	// Tampered payload rejected
	if VerifyManifest(pub, "cdsap/demo", "default", []byte(`{"checkpointId":"cp-2","schemaVersion":1}`), sig) {
		t.Fatalf("tampered payload must be rejected")
	}

	// Cross-repo / cross-namespace replay rejected
	if VerifyManifest(pub, "cdsap/other", "default", payload, sig) {
		t.Fatalf("cross-repo replay must be rejected")
	}
	if VerifyManifest(pub, "cdsap/demo", "staging", payload, sig) {
		t.Fatalf("cross-namespace replay must be rejected")
	}

	// Different Ed25519 keypair rejected
	_, otherPub, err := GenerateEd25519Keypair()
	if err != nil {
		t.Fatal(err)
	}
	if VerifyManifest(otherPub, "cdsap/demo", "default", payload, sig) {
		t.Fatalf("wrong Ed25519 public key must reject signature")
	}

	// Anti-downgrade: HMAC signature MUST be rejected by Ed25519 public key
	hmacSig := SignManifest("shared-hmac-secret", "cdsap/demo", "default", payload)
	if VerifyManifest(pub, "cdsap/demo", "default", payload, hmacSig) {
		t.Fatalf("HMAC signature must not satisfy Ed25519 public key verification")
	}

	// Anti-downgrade: Ed25519 signature MUST be rejected by HMAC secret
	if VerifyManifest("shared-hmac-secret", "cdsap/demo", "default", payload, sig) {
		t.Fatalf("Ed25519 signature must not satisfy HMAC secret verification")
	}
}
