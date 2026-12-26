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

	_ = os.MkdirAll(filepath.Join(prodRepo, "build/libs"), 0o755)
	_ = os.WriteFile(filepath.Join(prodRepo, "build/libs/app.jar"), []byte("remote-built-jar"), 0o644)

	// Exercise the documented command so missing required options fail this test.
	readme, err := os.ReadFile(filepath.Join("..", "..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, command, found := strings.Cut(string(readme), "```bash\nagent-build-reuse project-state capture")
	if !found {
		t.Fatal("README capture command not found")
	}
	command, _, found = strings.Cut(command, "```")
	if !found {
		t.Fatal("README capture command has no closing fence")
	}
	// Only substitute the walkthrough placeholders; no shell or user environment.
	command = strings.NewReplacer("\\\n", " ", "org/repo", repoID, `"$ABR_SERVER_URL"`, httpSrv.URL).Replace(command)
	captureArgs := append([]string{"project-state", "capture"}, strings.Fields(command)...)
	captureArgs = append(captureArgs,
		"--gradle-version", "9.7.1",
		"--java-major", "21",
		"--java-vendor", "Temurin",
		"--os-family", "linux",
		"--os-arch", "amd64",
		"--token", "prod-tok",
		"--signing-secret", secret,
	)

	var out, errBuf bytes.Buffer
	code := executeCLI(captureArgs, prodRepo, nil, &out, &errBuf)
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
	restoredJar, err := os.ReadFile(filepath.Join(ciRepo, "build/libs/app.jar"))
	if err != nil || string(restoredJar) != "remote-built-jar" {
		t.Fatalf("unexpected restored jar: %q (%v)", string(restoredJar), err)
	}
}

func TestCliCheckpointPromotePropagatesAuthToken(t *testing.T) {
	tmp := t.TempDir()
	repoID := "cdsap/promote-auth"

	srv := server.NewScopedServer(
		store.NewLocalObjectStore(filepath.Join(tmp, "gcs-backing")),
		[]server.ScopedToken{
			{Token: "prod-promote-tok", Subject: "remote-agent", RepositoryID: repoID, Namespace: "default", Roles: []string{server.RoleProducerWrite, server.RoleCIRead}},
		},
		"promote-secret",
	)
	srv.Logger = nil
	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()

	repo := filepath.Join(tmp, "repo")
	_ = os.MkdirAll(repo, 0o755)
	runGit(t, repo, "init")
	runGit(t, repo, "config", "user.email", "agent@example.com")
	runGit(t, repo, "config", "user.name", "Agent")
	_ = os.WriteFile(filepath.Join(repo, "Hello.kt"), []byte("fun hello() = 1\n"), 0o644)
	runGit(t, repo, "add", "Hello.kt")
	runGit(t, repo, "commit", "-m", "init")

	var out, errBuf bytes.Buffer
	if code := executeCLI([]string{"session", "start"}, repo, nil, &out, &errBuf); code != 0 {
		t.Fatalf("session start failed: %d %s %s", code, out.String(), errBuf.String())
	}
	// Run a real trivial invocation via `run` so the journal records a clean SUCCEEDED invocation matching HEAD tree
	out.Reset()
	errBuf.Reset()
	if code := executeCLI([]string{"run", "--", "true"}, repo, nil, &out, &errBuf); code != 0 {
		t.Fatalf("run failed: %d %s %s", code, out.String(), errBuf.String())
	}

	// Stage one native cache entry locally
	stagingStore := store.NewStagingCacheStore(filepath.Join(repo, ".agent-build-reuse", "staging-cache"))
	if _, err := stagingStore.StageBytes("abcdef0123456789abcdef0123456789", []byte("native-gradle-cache-blob"), "LOCAL_AGENT", "inv-1"); err != nil {
		t.Fatalf("StageBytes failed: %v", err)
	}

	cacheURL := httpSrv.URL + "/cache/"

	// 1. Without --token or env var -> 401 -> promote fails cleanly
	out.Reset()
	errBuf.Reset()
	code := executeCLI([]string{
		"checkpoint", "promote",
		"--repo", repoID,
		"--mode", "session-all",
		"--target-cache", cacheURL,
	}, repo, nil, &out, &errBuf)
	if code == 0 {
		t.Fatalf("expected unauthenticated promote to fail, got code=0 stdout=%s", out.String())
	}

	// 2. With --token -> succeeds and uploads blob to authenticated ScopedServer /cache/
	out.Reset()
	errBuf.Reset()
	code = executeCLI([]string{
		"checkpoint", "promote",
		"--repo", repoID,
		"--mode", "session-all",
		"--target-cache", cacheURL,
		"--token", "prod-promote-tok",
	}, repo, nil, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "Promotion success=true") {
		t.Fatalf("authenticated promote failed (code=%d): stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
}

func TestCliBatchedCasTransportDeduplicationAndCiRestore(t *testing.T) {
	tmp := t.TempDir()
	repoID := "cdsap/cas-e2e"
	secret := "cas-e2e-secret"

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

	prodRepo := filepath.Join(tmp, "producer")
	_ = os.MkdirAll(prodRepo, 0o755)
	runGit(t, prodRepo, "init")
	runGit(t, prodRepo, "config", "user.email", "agent@example.com")
	runGit(t, prodRepo, "config", "user.name", "Agent")
	_ = os.WriteFile(filepath.Join(prodRepo, "Main.kt"), []byte("fun main() = 1\n"), 0o644)
	runGit(t, prodRepo, "add", "Main.kt")
	runGit(t, prodRepo, "commit", "-m", "commit 1")

	libsDir := filepath.Join(prodRepo, "app/build/libs")
	_ = os.MkdirAll(libsDir, 0o755)
	_ = os.WriteFile(filepath.Join(libsDir, "a.jar"), []byte("jar-a"), 0o644)
	_ = os.WriteFile(filepath.Join(libsDir, "b.jar"), []byte("jar-b"), 0o644)
	_ = os.WriteFile(filepath.Join(libsDir, "c.jar"), []byte("jar-c"), 0o644)
	_ = os.WriteFile(filepath.Join(libsDir, "d$Inner.class"), []byte("inner-v1"), 0o644)

	baseArgs := []string{
		"project-state", "capture",
		"--repo", repoID,
		"--transport", "cas",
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
	}

	// Commit 1: uploads all 4 unique file blobs, 0 deduplicated
	var out, errBuf bytes.Buffer
	if code := executeCLI(baseArgs, prodRepo, nil, &out, &errBuf); code != 0 {
		t.Fatalf("CAS capture 1 failed (code=%d): stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "transport=cas") || !strings.Contains(out.String(), "uploadedBlobs=4 dedupBlobs=0") {
		t.Fatalf("expected 4 uploaded / 0 dedup on commit 1, got: %s", out.String())
	}

	// Commit 2: modify 1 of 4 files -> uploads ONLY 1 blob, deduplicates 3 via POST /cas/missing
	_ = os.WriteFile(filepath.Join(prodRepo, "Main.kt"), []byte("fun main() = 2\n"), 0o644)
	runGit(t, prodRepo, "add", "Main.kt")
	runGit(t, prodRepo, "commit", "-m", "commit 2")
	_ = os.WriteFile(filepath.Join(libsDir, "d$Inner.class"), []byte("inner-v2"), 0o644)

	out.Reset()
	errBuf.Reset()
	if code := executeCLI(baseArgs, prodRepo, nil, &out, &errBuf); code != 0 {
		t.Fatalf("CAS capture 2 failed (code=%d): stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "uploadedBlobs=1 dedupBlobs=3") {
		t.Fatalf("expected 1 uploaded / 3 dedup on commit 2, got: %s", out.String())
	}

	// Fresh CI clone restores CAS checkpoint transparently via `restore`
	ciRepo := filepath.Join(tmp, "ci-clone")
	runGit(t, tmp, "clone", prodRepo, ciRepo)
	out.Reset()
	errBuf.Reset()
	code := executeCLI([]string{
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
	if code != 0 || !strings.Contains(out.String(), "restored=true") || !strings.Contains(out.String(), "artifacts=1") {
		t.Fatalf("CI CAS restore failed (code=%d): stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	got, err := os.ReadFile(filepath.Join(ciRepo, "app/build/libs/d$Inner.class"))
	if err != nil || string(got) != "inner-v2" {
		t.Fatalf("restored CAS file mismatch: %q (%v)", string(got), err)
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
