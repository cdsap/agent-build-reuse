package main

import (
	"bytes"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/server"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func TestCliVersionSessionAndAgentEvent(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := executeCLI([]string{"version"}, t.TempDir(), nil, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "agent-build-reuse") || !strings.Contains(out.String(), "schema v1") {
		t.Fatalf("unexpected version output (code=%d): %q", code, out.String())
	}

	repo := t.TempDir()
	runGit(t, repo, "init")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "config", "user.name", "Test")
	_ = os.WriteFile(filepath.Join(repo, "A.txt"), []byte("hello\n"), 0o644)
	runGit(t, repo, "add", "A.txt")
	runGit(t, repo, "commit", "-m", "init")

	out.Reset()
	if code := executeCLI([]string{"session", "start"}, repo, nil, &out, &errBuf); code != 0 {
		t.Fatalf("session start failed: %d %s %s", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "Started session ") {
		t.Fatalf("unexpected start output: %q", out.String())
	}

	out.Reset()
	if code := executeCLI([]string{"agent-event", "--adapter", "claude-code", "--event", "STOP"}, repo, nil, &out, &errBuf); code != 0 {
		t.Fatalf("agent-event failed: %d %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "isFinal=false") {
		t.Fatalf("expected isFinal=false, got %q", out.String())
	}
}

func TestCliRemoteCapturePublishBindAndCiRestoreEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	repoID := "cdsap/e2e-cli-gcp"
	secret := "e2e-hmac-secret"

	srv := server.NewScopedServer(
		store.NewLocalObjectStore(filepath.Join(tmp, "gcs-backing")),
		[]server.ScopedToken{
			{Token: "prod-tok", Subject: "remote-agent", RepositoryID: repoID, Namespace: "default", Roles: []string{server.RoleProducerWrite, server.RolePromoterBind, server.RoleCIRead}},
			{Token: "ci-tok", Subject: "github-actions", RepositoryID: repoID, Namespace: "default", Roles: []string{server.RoleCIRead}},
		},
		secret,
	)
	srv.Logger = nil
	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()

	// Remote dev agent repo
	prodRepo := filepath.Join(tmp, "producer-repo")
	_ = os.MkdirAll(prodRepo, 0o755)
	runGit(t, prodRepo, "init")
	runGit(t, prodRepo, "config", "user.email", "agent@example.com")
	runGit(t, prodRepo, "config", "user.name", "Agent")
	_ = os.WriteFile(filepath.Join(prodRepo, "Main.kt"), []byte("fun main() {}\n"), 0o644)
	runGit(t, prodRepo, "add", "Main.kt")
	runGit(t, prodRepo, "commit", "-m", "agent commit")

	_ = os.MkdirAll(filepath.Join(prodRepo, "app/build/libs"), 0o755)
	_ = os.WriteFile(filepath.Join(prodRepo, "app/build/libs/app.jar"), []byte("remote-built-jar"), 0o644)

	var out, errBuf bytes.Buffer
	code := executeCLI([]string{
		"project-state", "capture",
		"--repo", repoID,
		"--profile", "outputs-only",
		"--path", "app/build/libs",
		"--gradle-version", "9.7.1",
		"--java-major", "21",
		"--java-vendor", "Temurin",
		"--os-family", "linux",
		"--os-arch", "amd64",
		"--remote", httpSrv.URL,
		"--token", "prod-tok",
		"--signing-secret", secret,
		"--publish-checkpoint",
		"--bind-commit", "HEAD",
	}, prodRepo, nil, &out, &errBuf)
	if code != 0 {
		t.Fatalf("remote capture/publish failed (code=%d): stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "Published checkpoint ") || !strings.Contains(out.String(), "Bound commit ") {
		t.Fatalf("expected publish + bind output, got: %s", out.String())
	}

	// Fresh CI clone restores using read-only CI token
	ciRepo := filepath.Join(tmp, "ci-repo")
	runGit(t, tmp, "clone", prodRepo, ciRepo)

	out.Reset()
	errBuf.Reset()
	code = executeCLI([]string{
		"restore",
		"--repo", repoID,
		"--commit", "HEAD",
		"--remote", httpSrv.URL,
		"--token", "ci-tok",
		"--signing-secret", secret,
		"--profile", "outputs-only",
		"--gradle-version", "9.7.1",
		"--java-major", "21",
		"--java-vendor", "Temurin",
		"--os-family", "linux",
		"--os-arch", "amd64",
	}, ciRepo, nil, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "restored=true") {
		t.Fatalf("CI restore failed (code=%d): %s %s", code, out.String(), errBuf.String())
	}
	restoredJar, err := os.ReadFile(filepath.Join(ciRepo, "app/build/libs/app.jar"))
	if err != nil || string(restoredJar) != "remote-built-jar" {
		t.Fatalf("unexpected restored jar: %q (%v)", string(restoredJar), err)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}
