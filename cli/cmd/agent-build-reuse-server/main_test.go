package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServerConfigAndStartupWiring(t *testing.T) {
	// 1. Missing tokens and OIDC disabled -> clean error
	t.Setenv("ABR_TOKENS_JSON", "")
	t.Setenv("ABR_REPOSITORY_ID", "")
	t.Setenv("ABR_PRODUCER_TOKEN", "")
	t.Setenv("ABR_CI_READ_TOKEN", "")
	t.Setenv("ABR_OIDC_ENABLED", "")
	cfg, err := loadConfigFromFlagsAndEnv([]string{"--storage-dir", t.TempDir()})
	if err != nil {
		t.Fatalf("loadConfigFromFlagsAndEnv: %v", err)
	}
	if _, _, err := buildScopedServer(cfg); err == nil {
		t.Fatal("expected error when neither static tokens nor OIDC is configured")
	}

	// 2. Single-repo env configuration with local filesystem backend
	t.Setenv("ABR_REPOSITORY_ID", "cdsap/demo")
	t.Setenv("ABR_PRODUCER_TOKEN", "prod-123")
	t.Setenv("ABR_CI_READ_TOKEN", "ci-456")
	t.Setenv("ABR_SIGNING_SECRET", "hmac-sec")
	cfg, err = loadConfigFromFlagsAndEnv([]string{"--port", "9090", "--storage-dir", t.TempDir()})
	if err != nil {
		t.Fatalf("loadConfigFromFlagsAndEnv single-repo: %v", err)
	}
	if cfg.Port != "9090" || len(cfg.Tokens) != 2 {
		t.Fatalf("unexpected cfg: %+v", cfg)
	}
	srv, desc, err := buildScopedServer(cfg)
	if err != nil || !strings.Contains(desc, "local filesystem") {
		t.Fatalf("buildScopedServer failed: desc=%q err=%v", desc, err)
	}
	srv.Logger = nil
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/v1/health")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("/v1/health failed: resp=%v err=%v", resp, err)
	}
	_ = resp.Body.Close()

	// 3. OIDC-only mode with GCS backend config
	t.Setenv("ABR_PRODUCER_TOKEN", "")
	t.Setenv("ABR_CI_READ_TOKEN", "")
	t.Setenv("ABR_OIDC_ENABLED", "true")
	t.Setenv("ABR_OIDC_AUDIENCE", "https://abr.example.com")
	t.Setenv("ABR_OIDC_ALLOWED_REPOS", "cdsap/repo-a, cdsap/repo-b")
	t.Setenv("ABR_GCS_BUCKET", "gs://my-abr-bucket")
	cfgOIDC, err := loadConfigFromFlagsAndEnv(nil)
	if err != nil {
		t.Fatalf("loadConfigFromFlagsAndEnv OIDC: %v", err)
	}
	srvOIDC, descOIDC, err := buildScopedServer(cfgOIDC)
	if err != nil || srvOIDC.OIDCVerifier == nil || !strings.Contains(descOIDC, "gs://my-abr-bucket/") {
		t.Fatalf("OIDC + GCS server build failed: desc=%q err=%v", descOIDC, err)
	}
	if !srvOIDC.OIDCVerifier.AllowedRepositories["cdsap/repo-b"] {
		t.Fatalf("expected cdsap/repo-b in OIDC allowed repos: %+v", srvOIDC.OIDCVerifier.AllowedRepositories)
	}

	// 4. Multi-repo ABR_TOKENS_JSON
	t.Setenv("ABR_TOKENS_JSON", `[{"token":"multi-tok","subject":"s1","repositoryId":"org/x","namespace":"ci","roles":["CI_READ"]}]`)
	tokens, err := loadTokensFromEnv()
	if err != nil || len(tokens) != 1 || tokens[0].RepositoryID != "org/x" {
		t.Fatalf("ABR_TOKENS_JSON failed: %+v %v", tokens, err)
	}
}
