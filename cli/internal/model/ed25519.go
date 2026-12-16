package model

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
)

const (
	Ed25519PrivateKeyPrefix = "ed25519-priv:"
	Ed25519PublicKeyPrefix  = "ed25519-pub:"
	Ed25519SignaturePrefix  = "ed25519:"
	ed25519DomainPrefix     = "abr-ed25519-v1"
)

// GenerateEd25519Keypair creates a fresh Ed25519 keypair encoded with explicit prefixes
// (ed25519-priv:<base64url-seed> and ed25519-pub:<base64url-pubkey>).
func GenerateEd25519Keypair() (privateKey string, publicKey string, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	return Ed25519PrivateKeyPrefix + base64.RawURLEncoding.EncodeToString(priv.Seed()),
		Ed25519PublicKeyPrefix + base64.RawURLEncoding.EncodeToString(pub),
		nil
}

func IsEd25519PrivateKey(key string) bool {
	return strings.HasPrefix(strings.TrimSpace(key), Ed25519PrivateKeyPrefix)
}

func IsEd25519PublicKey(key string) bool {
	return strings.HasPrefix(strings.TrimSpace(key), Ed25519PublicKeyPrefix)
}

func IsEd25519Key(key string) bool {
	return IsEd25519PrivateKey(key) || IsEd25519PublicKey(key)
}

func ParseEd25519PrivateKey(encoded string) (ed25519.PrivateKey, error) {
	trimmed := strings.TrimSpace(encoded)
	if !strings.HasPrefix(trimmed, Ed25519PrivateKeyPrefix) {
		return nil, errors.New("missing ed25519-priv: prefix")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(trimmed, Ed25519PrivateKeyPrefix))
	if err != nil {
		return nil, err
	}
	if len(raw) != ed25519.SeedSize {
		return nil, errors.New("invalid ed25519 private key seed length")
	}
	return ed25519.NewKeyFromSeed(raw), nil
}

func ParseEd25519PublicKey(encoded string) (ed25519.PublicKey, error) {
	trimmed := strings.TrimSpace(encoded)
	if !strings.HasPrefix(trimmed, Ed25519PublicKeyPrefix) {
		return nil, errors.New("missing ed25519-pub: prefix")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(trimmed, Ed25519PublicKeyPrefix))
	if err != nil {
		return nil, err
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, errors.New("invalid ed25519 public key length")
	}
	return ed25519.PublicKey(raw), nil
}

func ed25519SigningMessage(repositoryID, namespace string, payload []byte) []byte {
	msg := make([]byte, 0, len(ed25519DomainPrefix)+1+len(repositoryID)+1+len(namespace)+1+len(payload))
	msg = append(msg, ed25519DomainPrefix...)
	msg = append(msg, 0)
	msg = append(msg, repositoryID...)
	msg = append(msg, 0)
	msg = append(msg, namespace...)
	msg = append(msg, 0)
	msg = append(msg, payload...)
	return msg
}

func signManifestEd25519(privateKeyEncoded, repositoryID, namespace string, payload []byte) string {
	priv, err := ParseEd25519PrivateKey(privateKeyEncoded)
	if err != nil {
		return ""
	}
	sig := ed25519.Sign(priv, ed25519SigningMessage(repositoryID, namespace, payload))
	return Ed25519SignaturePrefix + base64.RawURLEncoding.EncodeToString(sig)
}

func verifyManifestEd25519(keyEncoded, repositoryID, namespace string, payload []byte, provided string) bool {
	trimmedSig := strings.TrimSpace(provided)
	if !strings.HasPrefix(trimmedSig, Ed25519SignaturePrefix) {
		return false
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(trimmedSig, Ed25519SignaturePrefix))
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return false
	}
	var pub ed25519.PublicKey
	if IsEd25519PublicKey(keyEncoded) {
		pub, err = ParseEd25519PublicKey(keyEncoded)
		if err != nil {
			return false
		}
	} else if IsEd25519PrivateKey(keyEncoded) {
		priv, pErr := ParseEd25519PrivateKey(keyEncoded)
		if pErr != nil {
			return false
		}
		pub = priv.Public().(ed25519.PublicKey)
	} else {
		return false
	}
	return ed25519.Verify(pub, ed25519SigningMessage(repositoryID, namespace, payload), sigBytes)
}
