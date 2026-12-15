package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

const DefaultMaxAuditEntries = 1000

type AuditRecord struct {
	Timestamp  string `json:"timestamp"`
	Subject    string `json:"subject"`
	Method     string `json:"method"`
	Path       string `json:"path"`
	StatusCode int    `json:"statusCode"`
}

// ScopedServer is the Cloud Run HTTP service implementing BOTH:
//  1. Scoped checkpoint + CAS REST API (`/v1/repos/{repoKey}/{ns}/{blobs,cas/missing,cas/blobs,checkpoints,bindings}`)
//  2. Scoped native Gradle HTTP Build Cache (`/cache/{repoKey}/{ns}/{nativeKey}` and `/cache/{nativeKey}`)
//
// Backed by GCS (production) or local disk (development/testing).
type ScopedServer struct {
	Objects                      store.ObjectStore
	Tokens                       []ScopedToken
	OIDCVerifier                 *GitHubOIDCVerifier
	SigningSecret                string
	MaxBodyBytes                 int64
	BlobSpoolThresholdBytes      int64         // payloads larger than this spool to disk while hashing (default 4 MiB)
	DirectDownloadThresholdBytes int64         // if > 0 and ObjectStore supports SignedURLObjectStore, 307 redirect GETs >= threshold directly to GCS
	DirectDownloadTTL            time.Duration // signed URL validity window (default 5m)
	MaxCasMissingDigests         int           // max digests accepted per POST /cas/missing request (default 50,000)
	MaxAuditEntries              int           // <= 0 streams to Logger without retaining entries in memory
	Logger                       *log.Logger
	Metrics                      ServerMetrics

	knownBlobs *knownBlobSet
	mu         sync.Mutex
	auditLog   []AuditRecord
}

func NewScopedServer(objects store.ObjectStore, tokens []ScopedToken, signingSecret string) *ScopedServer {
	return &ScopedServer{
		Objects:              objects,
		Tokens:               tokens,
		SigningSecret:        signingSecret,
		MaxBodyBytes:         512 * 1024 * 1024, // 512 MiB
		MaxCasMissingDigests: defaultMaxCasMissingDigests,
		MaxAuditEntries:      DefaultMaxAuditEntries,
		Logger:               log.Default(),
		knownBlobs:           newKnownBlobSet(DefaultMaxKnownBlobs),
	}
}

// blobExists checks the bounded positive presence cache before querying the underlying
// ObjectStore. Because content-addressed SHA-256 blobs are immutable, positive hits are
// permanently valid; negative (404) results are never cached.
func (s *ScopedServer) blobExists(objKey string) (bool, error) {
	if s.knownBlobs != nil && s.knownBlobs.Has(objKey) {
		return true, nil
	}
	exists, err := s.Objects.ExistsObject(objKey)
	if err == nil && exists && s.knownBlobs != nil {
		s.knownBlobs.Add(objKey)
	}
	return exists, err
}

func (s *ScopedServer) markBlobExists(objKey string) {
	if s.knownBlobs != nil {
		s.knownBlobs.Add(objKey)
	}
}

func (s *ScopedServer) AuditLogSnapshot() []AuditRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]AuditRecord, len(s.auditLog))
	copy(out, s.auditLog)
	return out
}

func (s *ScopedServer) Handler() http.Handler {
	mux := http.NewServeMux()
	healthHandler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}
	mux.HandleFunc("/healthz", healthHandler)
	mux.HandleFunc("/health", healthHandler)
	mux.HandleFunc("/v1/health", healthHandler)
	mux.HandleFunc("/v1/metrics", s.handleMetrics)
	mux.HandleFunc("/v1/repos/", s.handleRepos)
	mux.HandleFunc("/cache/", s.handleGradleCache)
	return mux
}

func (s *ScopedServer) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.respondText(w, r, "anonymous", http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	tok := s.authenticate(r, false)
	if tok == nil {
		s.respondText(w, r, "anonymous", http.StatusUnauthorized, "Missing or invalid bearer token")
		return
	}
	payload, err := json.Marshal(s.Metrics.Snapshot())
	if err != nil {
		s.respondText(w, r, tok.Subject, http.StatusInternalServerError, err.Error())
		return
	}
	s.respondBytes(w, r, tok.Subject, http.StatusOK, payload, "application/json")
}

func (s *ScopedServer) handleRepos(w http.ResponseWriter, r *http.Request) {
	tok := s.authenticate(r, false)
	if tok == nil {
		s.respondText(w, r, "anonymous", http.StatusUnauthorized, "Missing or invalid bearer token")
		return
	}
	segments := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/repos/"), "/")
	if len(segments) < 4 {
		s.respondText(w, r, tok.Subject, http.StatusNotFound, "Not found")
		return
	}
	reqRepoKey := segments[0]
	reqNS := segments[1]
	expectedRepoKey, err := model.RepoKey(tok.RepositoryID)
	if err != nil || reqRepoKey != expectedRepoKey || reqNS != tok.Namespace {
		s.respondText(w, r, tok.Subject, http.StatusForbidden, "Token scope mismatch for repository/namespace")
		return
	}

	switch segments[2] {
	case "blobs":
		s.handleBlob(w, r, tok, segments)
	case "cas":
		s.handleCas(w, r, tok, segments)
	case "checkpoints":
		s.handleCheckpoint(w, r, tok, reqRepoKey, segments)
	case "bindings":
		s.handleBinding(w, r, tok, reqRepoKey, segments)
	default:
		s.respondText(w, r, tok.Subject, http.StatusNotFound, "Unknown resource")
	}
}

func blobObjectKey(hexPart string) string {
	return fmt.Sprintf("blobs/sha256/%s/%s", hexPart[:2], hexPart)
}

func checkpointObjectKey(repoKey, ns, cpID string) string {
	return fmt.Sprintf("manifests/v%d/%s/%s/checkpoints/%s.json", model.SchemaVersionV1, repoKey, ns, cpID)
}

func checkpointSigObjectKey(repoKey, ns, cpID string) string {
	return fmt.Sprintf("manifests/v%d/%s/%s/checkpoints/%s.sig", model.SchemaVersionV1, repoKey, ns, cpID)
}

func commitBindingObjectKey(repoKey, ns, commitSHA string) string {
	return fmt.Sprintf("bindings/v%d/%s/%s/commits/%s.json", model.SchemaVersionV1, repoKey, ns, commitSHA)
}

func treeBindingObjectKey(repoKey, ns, treeSHA string) string {
	return fmt.Sprintf("bindings/v%d/%s/%s/trees/%s.json", model.SchemaVersionV1, repoKey, ns, treeSHA)
}

func (s *ScopedServer) readBodyLimited(r *http.Request) ([]byte, error) {
	limit := s.MaxBodyBytes
	if limit <= 0 {
		limit = 512 * 1024 * 1024
	}
	lr := io.LimitReader(r.Body, limit+1)
	b, err := io.ReadAll(lr)
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("request body exceeds limit of %d bytes", limit)
	}
	return b, nil
}

func (s *ScopedServer) mapError(w http.ResponseWriter, r *http.Request, subject string, err error) {
	switch {
	case errors.Is(err, model.ErrConflict):
		s.respondText(w, r, subject, http.StatusConflict, err.Error())
	case errors.Is(err, model.ErrCorruptedBlob):
		s.respondText(w, r, subject, http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, model.ErrInvalidID):
		s.respondText(w, r, subject, http.StatusBadRequest, err.Error())
	default:
		s.respondText(w, r, subject, http.StatusInternalServerError, err.Error())
	}
}

func (s *ScopedServer) respondText(w http.ResponseWriter, r *http.Request, subject string, status int, text string) {
	s.respondBytes(w, r, subject, status, []byte(text), "text/plain")
}

func (s *ScopedServer) respondBytes(w http.ResponseWriter, r *http.Request, subject string, status int, body []byte, contentType string) {
	s.recordAudit(subject, r.Method, r.URL.Path, status)
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (s *ScopedServer) recordAudit(subject, method, path string, status int) {
	rec := AuditRecord{
		Timestamp:  time.Now().UTC().Format(time.RFC3339Nano),
		Subject:    subject,
		Method:     method,
		Path:       path,
		StatusCode: status,
	}
	if s.MaxAuditEntries > 0 {
		s.mu.Lock()
		if len(s.auditLog) >= s.MaxAuditEntries {
			// Bounded FIFO retention to prevent unbounded RAM growth on long-lived containers.
			drop := len(s.auditLog) - s.MaxAuditEntries + 1
			copy(s.auditLog, s.auditLog[drop:])
			s.auditLog = s.auditLog[:len(s.auditLog)-drop]
		}
		s.auditLog = append(s.auditLog, rec)
		s.mu.Unlock()
	}
	if s.Logger != nil {
		if b, err := json.Marshal(rec); err == nil {
			s.Logger.Println(string(b))
		}
	}
}
