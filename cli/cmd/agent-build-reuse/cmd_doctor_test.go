package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

func TestDoctorCommandTextAndJSON(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "CMakeLists.txt"), []byte("cmake_minimum_required(VERSION 3.20)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, pub, err := model.GenerateEd25519Keypair()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := executeCLI([]string{"doctor", "--remote", srv.URL, "--signing-public-key", pub, "--json"}, ws, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("doctor --json exited %d: %s", code, stderr.String())
	}
	var rep doctorReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, stdout.String())
	}
	if rep.BuildSystem != "ninja" {
		t.Fatalf("expected buildSystem=ninja, got %q", rep.BuildSystem)
	}
	if rep.SigningMode != "ed25519-pub (zero-secret verifier)" {
		t.Fatalf("unexpected signingMode: %q", rep.SigningMode)
	}
	if !strings.Contains(rep.RemoteStatus, "healthy") {
		t.Fatalf("expected healthy remoteStatus, got %q", rep.RemoteStatus)
	}

	stdout.Reset()
	stderr.Reset()
	code = executeCLI([]string{"doctor"}, ws, strings.NewReader(""), &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), "agent-build-reuse doctor") {
		t.Fatalf("doctor text output failed (code=%d): %s", code, stdout.String())
	}
}
