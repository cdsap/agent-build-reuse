package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

func TestKeygenCommandTextAndJSON(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := executeCLI([]string{"keygen"}, t.TempDir(), strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("keygen exited %d: %s", code, stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, model.Ed25519PrivateKeyPrefix) || !strings.Contains(out, model.Ed25519PublicKeyPrefix) {
		t.Fatalf("expected ed25519 key prefixes in output:\n%s", out)
	}

	stdout.Reset()
	stderr.Reset()
	code = executeCLI([]string{"keygen", "--json"}, t.TempDir(), strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("keygen --json exited %d: %s", code, stderr.String())
	}
	var parsed map[string]string
	if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, stdout.String())
	}
	if parsed["algorithm"] != "ed25519" || !model.IsEd25519PrivateKey(parsed["privateKey"]) || !model.IsEd25519PublicKey(parsed["publicKey"]) {
		t.Fatalf("unexpected keygen json: %v", parsed)
	}
}
