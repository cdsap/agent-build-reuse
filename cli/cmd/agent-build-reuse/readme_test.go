package main

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/server"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func TestReadmeCaptureAndRestore(t *testing.T) {
	readme, err := os.ReadFile(filepath.Join("..", "..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	privateKey, publicKey, err := model.GenerateEd25519Keypair()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_BUILD_REUSE_SIGNING_PRIVATE_KEY", privateKey)
	t.Setenv("AGENT_BUILD_REUSE_SIGNING_PUBLIC_KEY", publicKey)
	t.Setenv("AGENT_BUILD_REUSE_PRODUCER_TOKEN", "readme-producer")
	t.Setenv("AGENT_BUILD_REUSE_CI_TOKEN", "readme-reader")

	srv := server.NewScopedServer(store.NewLocalObjectStore(t.TempDir()), []server.ScopedToken{
		{Token: "readme-producer", RepositoryID: "org/repo", Namespace: "default", Roles: []string{server.RoleProducerWrite, server.RolePromoterBind}},
		{Token: "readme-reader", RepositoryID: "org/repo", Namespace: "default", Roles: []string{server.RoleCIRead}},
	}, publicKey)
	srv.Logger = nil
	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()

	repo := t.TempDir()
	runGit(t, repo, "init")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "source.txt"), []byte("source\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "source.txt")
	runGit(t, repo, "commit", "-m", "fixture")
	outputDir := filepath.Join(repo, "build", "bin")
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outputDir, "app"), []byte("built-output"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Execute the documented commands, substituting only the remote and CI commit.
	runExample := func(command string) string {
		t.Helper()
		_, block, ok := strings.Cut(string(readme), "```bash\nagent-build-reuse "+command)
		if !ok {
			t.Fatalf("README is missing the %s example", command)
		}
		block, _, ok = strings.Cut(block, "```")
		if !ok {
			t.Fatal("README example has no closing code fence")
		}
		block = strings.NewReplacer("\\\n", "", `"$ABR_SERVER_URL"`, httpSrv.URL, `"$GITHUB_SHA"`, "HEAD").Replace(block)
		args := append(strings.Fields(command), strings.Fields(block)...)
		var stdout, stderr bytes.Buffer
		if code := executeCLI(args, repo, nil, &stdout, &stderr); code != 0 {
			t.Fatalf("README %s exited %d: %s %s", command, code, stdout.String(), stderr.String())
		}
		return stdout.String()
	}
	if out := runExample("project-state capture"); !strings.Contains(out, "Published checkpoint ") || !strings.Contains(out, "Bound commit ") {
		t.Fatalf("README capture did not publish and bind: %s", out)
	}
	if err := os.RemoveAll(outputDir); err != nil {
		t.Fatal(err)
	}
	// CI has only the public verification key.
	t.Setenv("AGENT_BUILD_REUSE_SIGNING_PRIVATE_KEY", "")
	t.Setenv("AGENT_BUILD_REUSE_PRODUCER_TOKEN", "")
	if out := runExample("restore"); !strings.Contains(out, "restored=true") || !strings.Contains(out, "matchMode=EXACT_COMMIT") {
		t.Fatalf("README restore did not restore the checkpoint: %s", out)
	}
	if got, err := os.ReadFile(filepath.Join(outputDir, "app")); err != nil || string(got) != "built-output" {
		t.Fatalf("restored output = %q, err = %v", got, err)
	}
}
