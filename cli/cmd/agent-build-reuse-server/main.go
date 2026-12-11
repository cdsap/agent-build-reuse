package main

import (
	"context"
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/server"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func main() {
	var (
		port          = flag.String("port", envOr("PORT", "8080"), "HTTP listen port")
		gcsBucket     = flag.String("gcs-bucket", os.Getenv("ABR_GCS_BUCKET"), "GCS bucket name (gs://bucket or bucket)")
		gcsPrefix     = flag.String("gcs-prefix", envOr("ABR_GCS_PREFIX", "abr-v1"), "Optional object prefix inside GCS bucket")
		storageDir    = flag.String("storage-dir", envOr("ABR_STORAGE_DIR", "/tmp/abr-server-data"), "Local storage directory when --gcs-bucket is unset")
		signingSecret = flag.String("signing-secret", os.Getenv("ABR_SIGNING_SECRET"), "Optional HMAC-SHA256 manifest signing secret")
	)
	flag.Parse()

	tokens, err := loadTokensFromEnv()
	if err != nil {
		log.Fatalf("failed loading tokens: %v", err)
	}
	if len(tokens) == 0 {
		log.Fatal("no scoped tokens configured: set ABR_TOKENS_JSON or (ABR_REPOSITORY_ID + ABR_PRODUCER_TOKEN / ABR_CI_READ_TOKEN)")
	}

	var objStore store.ObjectStore
	if strings.TrimSpace(*gcsBucket) != "" {
		gcs := store.NewGCSObjectStore(*gcsBucket, *gcsPrefix)
		objStore = gcs
		log.Printf("Using GCS backend: gs://%s/%s", gcs.Bucket, gcs.Prefix)
	} else {
		objStore = store.NewLocalObjectStore(*storageDir)
		log.Printf("Using local filesystem backend: %s", *storageDir)
	}

	srv := server.NewScopedServer(objStore, tokens, *signingSecret)
	httpSrv := &http.Server{
		Addr:              ":" + *port,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
	}

	go func() {
		log.Printf("agent-build-reuse-server listening on :%s (%d scoped token(s), signing=%v)",
			*port, len(tokens), *signingSecret != "")
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server error: %v", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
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
