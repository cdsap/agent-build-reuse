package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/server"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

type ServerConfig struct {
	Port          string
	GCSBucket     string
	GCSPrefix     string
	StorageDir    string
	SigningSecret string

	Tokens           []server.ScopedToken
	OIDCEnabled      bool
	OIDCIssuer       string
	OIDCJWKSURL      string
	OIDCAudience     string
	OIDCAllowedRepos []string
	OIDCNamespace    string

	DirectGCSThresholdBytes int64
	SignerServiceAccount    string
}

func main() {
	cfg, err := loadConfigFromFlagsAndEnv(os.Args[1:])
	if err != nil {
		log.Fatalf("invalid configuration: %v", err)
	}
	srv, backendDesc, err := buildScopedServer(cfg)
	if err != nil {
		log.Fatalf("server initialization failed: %v", err)
	}
	log.Printf("Using %s", backendDesc)

	httpSrv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	go func() {
		log.Printf("agent-build-reuse-server listening on :%s (%d scoped token(s), oidc=%v, signing=%v)",
			cfg.Port, len(cfg.Tokens), cfg.OIDCEnabled, cfg.SigningSecret != "")
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server error: %v", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(ctx); err != nil {
		log.Printf("graceful shutdown error: %v", err)
	}
}

func loadConfigFromFlagsAndEnv(args []string) (ServerConfig, error) {
	fs := flag.NewFlagSet("agent-build-reuse-server", flag.ContinueOnError)
	var (
		port             = fs.String("port", envOr("PORT", "8080"), "HTTP listen port")
		gcsBucket        = fs.String("gcs-bucket", os.Getenv("ABR_GCS_BUCKET"), "GCS bucket name (gs://bucket or bucket)")
		gcsPrefix        = fs.String("gcs-prefix", envOr("ABR_GCS_PREFIX", "abr-v1"), "Optional object prefix inside GCS bucket")
		storageDir       = fs.String("storage-dir", envOr("ABR_STORAGE_DIR", "/tmp/abr-server-data"), "Local storage directory when --gcs-bucket is unset")
		signingSecret    = fs.String("signing-secret", os.Getenv("ABR_SIGNING_SECRET"), "Optional HMAC-SHA256 manifest signing secret")
		signingPublicKey = fs.String("signing-public-key", os.Getenv("ABR_SIGNING_PUBLIC_KEY"), "Optional Ed25519 public key (ed25519-pub:...) for zero-trust manifest verification")
		oidcEnabled      = fs.Bool("oidc", strings.EqualFold(strings.TrimSpace(os.Getenv("ABR_OIDC_ENABLED")), "true"), "Enable GitHub Actions OIDC JWT authentication for CI_READ")
		oidcAudience     = fs.String("oidc-audience", strings.TrimSpace(os.Getenv("ABR_OIDC_AUDIENCE")), "Expected OIDC JWT aud claim")
		oidcIssuer       = fs.String("oidc-issuer", envOr("ABR_OIDC_ISSUER", server.DefaultGitHubOIDCIssuer), "Expected OIDC JWT iss claim")
		oidcJWKSURL      = fs.String("oidc-jwks-url", envOr("ABR_OIDC_JWKS_URL", server.DefaultGitHubOIDCJWKSURL), "OIDC JWKS URL")
	)
	if err := fs.Parse(args); err != nil {
		return ServerConfig{}, err
	}

	tokens, err := loadTokensFromEnv()
	if err != nil {
		return ServerConfig{}, fmt.Errorf("loading tokens: %w", err)
	}

	var allowedRepos []string
	if raw := strings.TrimSpace(os.Getenv("ABR_OIDC_ALLOWED_REPOS")); raw != "" {
		for _, r := range strings.Split(raw, ",") {
			if trimmed := strings.TrimSpace(r); trimmed != "" {
				allowedRepos = append(allowedRepos, trimmed)
			}
		}
	} else if repoID := strings.TrimSpace(os.Getenv("ABR_REPOSITORY_ID")); repoID != "" {
		allowedRepos = append(allowedRepos, repoID)
	}

	var directThreshold int64
	if raw := strings.TrimSpace(os.Getenv("ABR_DIRECT_GCS_THRESHOLD_BYTES")); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v > 0 {
			directThreshold = v
		}
	}

	effectiveSigningKey := strings.TrimSpace(*signingSecret)
	if pub := strings.TrimSpace(*signingPublicKey); pub != "" {
		effectiveSigningKey = pub
	}

	return ServerConfig{
		Port:                    *port,
		GCSBucket:               strings.TrimSpace(*gcsBucket),
		GCSPrefix:               *gcsPrefix,
		StorageDir:              *storageDir,
		SigningSecret:           effectiveSigningKey,
		Tokens:                  tokens,
		OIDCEnabled:             *oidcEnabled,
		OIDCIssuer:              *oidcIssuer,
		OIDCJWKSURL:             *oidcJWKSURL,
		OIDCAudience:            *oidcAudience,
		OIDCAllowedRepos:        allowedRepos,
		OIDCNamespace:           envOr("ABR_NAMESPACE", "default"),
		DirectGCSThresholdBytes: directThreshold,
		SignerServiceAccount:    strings.TrimSpace(os.Getenv("ABR_SIGNER_SERVICE_ACCOUNT")),
	}, nil
}

func buildScopedServer(cfg ServerConfig) (*server.ScopedServer, string, error) {
	if len(cfg.Tokens) == 0 && !cfg.OIDCEnabled {
		return nil, "", errors.New("no scoped tokens or OIDC verifier configured: set ABR_TOKENS_JSON, ABR_OIDC_ENABLED=true, or (ABR_REPOSITORY_ID + ABR_PRODUCER_TOKEN / ABR_CI_READ_TOKEN)")
	}
	var objStore store.ObjectStore
	var backendDesc string
	if cfg.GCSBucket != "" {
		gcs := store.NewGCSObjectStore(cfg.GCSBucket, cfg.GCSPrefix)
		if cfg.DirectGCSThresholdBytes > 0 && cfg.SignerServiceAccount != "" {
			gcs.Signer = store.NewIAMCredentialsBlobSigner(cfg.SignerServiceAccount, gcs.TokenProvider)
		}
		objStore = gcs
		backendDesc = fmt.Sprintf("GCS backend: gs://%s/%s", gcs.Bucket, gcs.Prefix)
	} else {
		objStore = store.NewLocalObjectStore(cfg.StorageDir)
		backendDesc = fmt.Sprintf("local filesystem backend: %s", cfg.StorageDir)
	}

	srv := server.NewScopedServer(objStore, cfg.Tokens, cfg.SigningSecret)
	if cfg.DirectGCSThresholdBytes > 0 {
		srv.DirectDownloadThresholdBytes = cfg.DirectGCSThresholdBytes
	}
	if cfg.OIDCEnabled {
		verifier := server.NewGitHubOIDCVerifier(cfg.OIDCAudience, cfg.OIDCAllowedRepos, cfg.OIDCNamespace)
		if cfg.OIDCIssuer != "" {
			verifier.Issuer = cfg.OIDCIssuer
		}
		if cfg.OIDCJWKSURL != "" {
			verifier.JWKSURL = cfg.OIDCJWKSURL
		}
		srv.OIDCVerifier = verifier
	}
	return srv, backendDesc, nil
}

func loadTokensFromEnv() ([]server.ScopedToken, error) {
	if raw := strings.TrimSpace(os.Getenv("ABR_TOKENS_JSON")); raw != "" {
		var tokens []server.ScopedToken
		if err := json.Unmarshal([]byte(raw), &tokens); err != nil {
			return nil, err
		}
		return tokens, nil
	}
	repoID := strings.TrimSpace(os.Getenv("ABR_REPOSITORY_ID"))
	ns := envOr("ABR_NAMESPACE", "default")
	var out []server.ScopedToken
	if prod := strings.TrimSpace(os.Getenv("ABR_PRODUCER_TOKEN")); prod != "" && repoID != "" {
		out = append(out, server.ScopedToken{
			Token:        prod,
			Subject:      "remote-dev-agent",
			RepositoryID: repoID,
			Namespace:    ns,
			Roles:        []string{server.RoleProducerWrite, server.RolePromoterBind, server.RoleCIRead},
		})
	}
	if ci := strings.TrimSpace(os.Getenv("ABR_CI_READ_TOKEN")); ci != "" && repoID != "" {
		out = append(out, server.ScopedToken{
			Token:        ci,
			Subject:      "github-actions-ci",
			RepositoryID: repoID,
			Namespace:    ns,
			Roles:        []string{server.RoleCIRead},
		})
	}
	return out, nil
}

func envOr(k, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return fallback
}
