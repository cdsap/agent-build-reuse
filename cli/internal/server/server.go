package server

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

const (
	RoleProducerWrite = "PRODUCER_WRITE"
	RolePromoterBind  = "PROMOTER_BIND"
	RoleCIRead        = "CI_READ"
)

type ScopedToken struct {
	Token        string   `json:"token"`
	Subject      string   `json:"subject"`
	RepositoryID string   `json:"repositoryId"`
	Namespace    string   `json:"namespace"`
	Roles        []string `json:"roles"`
}

func (t ScopedToken) HasRole(role string) bool {
	for _, r := range t.Roles {
		if r == role {
			return true
		}
	}
	return false
}

type AuditRecord struct {
	Timestamp  string `json:"timestamp"`
	Subject    string `json:"subject"`
	Method     string `json:"method"`
	Path       string `json:"path"`
	StatusCode int    `json:"statusCode"`
}

// ScopedServer is the Cloud Run HTTP service implementing BOTH:
//   1. Scoped checkpoint + CAS REST API (`/v1/repos/{repoKey}/{ns}/{blobs,cas/missing,cas/blobs,checkpoints,bindings}`)
//   2. Scoped native Gradle HTTP Build Cache (`/cache/{repoKey}/{ns}/{nativeKey}` and `/cache/{nativeKey}`)
// backed by GCS (production) or local disk (development/testing).
type ScopedServer struct {
	Objects       store.ObjectStore
	Tokens        []ScopedToken
	SigningSecret string
	MaxBodyBytes  int64
	Logger        *log.Logger

	mu       sync.Mutex
	auditLog []AuditRecord
}

func NewScopedServer(objects store.ObjectStore, tokens []ScopedToken, signingSecret string) *ScopedServer {
	return &ScopedServer{
		Objects:       objects,
		Tokens:        tokens,
		SigningSecret: signingSecret,
		MaxBodyBytes:  512 * 1024 * 1024, // 512 MiB
		Logger:        log.Default(),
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
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("/v1/repos/", s.handleRepos)
	mux.HandleFunc("/cache/", s.handleGradleCache)
	return mux
}

func (s *ScopedServer) authenticate(r *http.Request) *ScopedToken {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(auth, "Bearer ") {
		return nil
	}
	provided := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	if provided == "" {
		return nil
	}
	for i := range s.Tokens {
		if subtle.ConstantTimeCompare([]byte(s.Tokens[i].Token), []byte(provided)) == 1 {
			tok := s.Tokens[i]
			return &tok
		}
	}
	return nil
}

// Scoped native Gradle HTTP Build Cache:
//   - /cache/{repoKey}/{namespace}/{nativeKey}
//   - /cache/{nativeKey} (uses token's own repoKey + namespace)
func (s *ScopedServer) handleGradleCache(w http.ResponseWriter, r *http.Request) {
	tok := s.authenticate(r)
	if tok == nil {
		s.respondText(w, r, "anonymous", http.StatusUnauthorized, "Missing or invalid bearer token")
		return
	}
	expectedRepoKey, err := model.RepoKey(tok.RepositoryID)
	if err != nil {
		s.respondText(w, r, tok.Subject, http.StatusForbidden, "Invalid token repository scope")
		return
	}

	tail := strings.TrimPrefix(r.URL.Path, "/cache/")
	parts := strings.Split(tail, "/")
	var repoKey, ns, nativeKey string
	switch len(parts) {
	case 1:
		repoKey, ns, nativeKey = expectedRepoKey, tok.Namespace, parts[0]
	case 3:
		repoKey, ns, nativeKey = parts[0], parts[1], parts[2]
		if repoKey != expectedRepoKey || ns != tok.Namespace {
			s.respondText(w, r, tok.Subject, http.StatusForbidden, "Token scope mismatch for Gradle cache")
			return
		}
	default:
		s.respondText(w, r, tok.Subject, http.StatusNotFound, "Invalid Gradle cache path")
		return
	}

	if err := model.RequireValidCacheKey(nativeKey); err != nil {
		s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
		return
	}
	objKey := fmt.Sprintf("gradle-cache/%s/%s/%s", repoKey, ns, nativeKey)

	switch r.Method {
	case http.MethodGet:
		data, err := s.Objects.GetObject(objKey)
		if err != nil {
			s.respondText(w, r, tok.Subject, http.StatusInternalServerError, err.Error())
			return
		}
		if data == nil {
			s.respondText(w, r, tok.Subject, http.StatusNotFound, "Not found")
			return
		}
		s.respondBytes(w, r, tok.Subject, http.StatusOK, data, "application/octet-stream")

	case http.MethodHead:
		exists, err := s.Objects.ExistsObject(objKey)
		if err != nil {
			s.respondText(w, r, tok.Subject, http.StatusInternalServerError, err.Error())
			return
		}
		status := http.StatusNotFound
		if exists {
			status = http.StatusOK
		}
		s.recordAudit(tok.Subject, r.Method, r.URL.Path, status)
		w.WriteHeader(status)

	case http.MethodPut:
		if !tok.HasRole(RoleProducerWrite) && !tok.HasRole(RolePromoterBind) {
			s.respondText(w, r, tok.Subject, http.StatusForbidden, "Write role required for Gradle cache PUT")
			return
		}
		data, err := s.readBodyLimited(r)
		if err != nil {
			s.respondText(w, r, tok.Subject, http.StatusRequestEntityTooLarge, err.Error())
			return
		}
		if err := s.Objects.PutObject(objKey, data, "application/octet-stream"); err != nil {
			s.respondText(w, r, tok.Subject, http.StatusInternalServerError, err.Error())
			return
		}
		s.respondText(w, r, tok.Subject, http.StatusCreated, nativeKey)

	default:
		s.respondText(w, r, tok.Subject, http.StatusMethodNotAllowed, "Method not allowed")
	}
}

func (s *ScopedServer) handleRepos(w http.ResponseWriter, r *http.Request) {
	tok := s.authenticate(r)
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

func (s *ScopedServer) handleBlob(w http.ResponseWriter, r *http.Request, tok *ScopedToken, segments []string) {
	if len(segments) != 5 || segments[3] != "sha256" {
		s.respondText(w, r, tok.Subject, http.StatusNotFound, "Invalid blob path")
		return
	}
	digest := model.SHA256Prefix + segments[4]
	hexPart, err := model.SHA256Hex(digest)
	if err != nil {
		s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
		return
	}
	objKey := blobObjectKey(hexPart)

	switch r.Method {
	case http.MethodPut:
		if !tok.HasRole(RoleProducerWrite) && !tok.HasRole(RolePromoterBind) {
			s.respondText(w, r, tok.Subject, http.StatusForbidden, "Write role required")
			return
		}
		data, err := s.readBodyLimited(r)
		if err != nil {
			s.respondText(w, r, tok.Subject, http.StatusRequestEntityTooLarge, err.Error())
			return
		}
		actual := model.SHA256Bytes(data)
		if actual != digest {
			s.respondText(w, r, tok.Subject, http.StatusBadRequest, fmt.Sprintf("Digest mismatch: expected %s got %s", digest, actual))
			return
		}
		if err := s.Objects.PutObjectIfAbsent(objKey, data, "application/octet-stream"); err != nil {
			s.mapError(w, r, tok.Subject, err)
			return
		}
		s.respondText(w, r, tok.Subject, http.StatusCreated, digest)

	case http.MethodGet:
		data, err := s.Objects.GetObject(objKey)
		if err != nil {
			s.mapError(w, r, tok.Subject, err)
			return
		}
		if data == nil {
			s.respondText(w, r, tok.Subject, http.StatusNotFound, "Not found")
			return
		}
		if actual := model.SHA256Bytes(data); actual != digest {
			s.respondText(w, r, tok.Subject, http.StatusUnprocessableEntity, fmt.Sprintf("Corrupted blob %s (actual %s)", digest, actual))
			return
		}
		s.respondBytes(w, r, tok.Subject, http.StatusOK, data, "application/octet-stream")

	case http.MethodHead:
		exists, err := s.Objects.ExistsObject(objKey)
		if err != nil {
			s.mapError(w, r, tok.Subject, err)
			return
		}
		status := http.StatusNotFound
		if exists {
			status = http.StatusOK
		}
		s.recordAudit(tok.Subject, r.Method, r.URL.Path, status)
		w.WriteHeader(status)

	default:
		s.respondText(w, r, tok.Subject, http.StatusMethodNotAllowed, "Method not allowed")
	}
}

func (s *ScopedServer) handleCas(w http.ResponseWriter, r *http.Request, tok *ScopedToken, segments []string) {
	if len(segments) == 4 && segments[3] == "missing" {
		if r.Method != http.MethodPost {
			s.respondText(w, r, tok.Subject, http.StatusMethodNotAllowed, "Method not allowed")
			return
		}
		body, err := s.readBodyLimited(r)
		if err != nil {
			s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
			return
		}
		req, err := model.DecodeVersioned[model.BatchMissingRequest](body, model.SchemaVersionV1)
		if err != nil {
			s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
			return
		}
		seen := map[string]bool{}
		missing := []string{}
		for _, d := range req.Digests {
			if seen[d] {
				continue
			}
			seen[d] = true
			hexPart, err := model.SHA256Hex(d)
			if err != nil {
				s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
				return
			}
			exists, err := s.Objects.ExistsObject(blobObjectKey(hexPart))
			if err != nil {
				s.mapError(w, r, tok.Subject, err)
				return
			}
			if !exists {
				missing = append(missing, d)
			}
		}
		sort.Strings(missing)
		respBytes, err := model.CanonicalMarshal(model.BatchMissingResponse{
			SchemaVersion:  model.SchemaVersionV1,
			MissingDigests: missing,
		})
		if err != nil {
			s.respondText(w, r, tok.Subject, http.StatusInternalServerError, err.Error())
			return
		}
		s.respondBytes(w, r, tok.Subject, http.StatusOK, respBytes, "application/json")
		return
	}
	if len(segments) == 6 && segments[3] == "blobs" && segments[4] == "sha256" {
		s.handleBlob(w, r, tok, []string{segments[0], segments[1], "blobs", "sha256", segments[5]})
		return
	}
	s.respondText(w, r, tok.Subject, http.StatusNotFound, "Invalid CAS path")
}

func (s *ScopedServer) handleCheckpoint(w http.ResponseWriter, r *http.Request, tok *ScopedToken, repoKey string, segments []string) {
	if len(segments) != 4 {
		s.respondText(w, r, tok.Subject, http.StatusNotFound, "Invalid checkpoint path")
		return
	}
	cpID := segments[3]
	if err := model.RequireValidID("checkpointId", cpID); err != nil {
		s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
		return
	}
	objKey := checkpointObjectKey(repoKey, tok.Namespace, cpID)
	sigKey := checkpointSigObjectKey(repoKey, tok.Namespace, cpID)

	switch r.Method {
	case http.MethodPut:
		if !tok.HasRole(RoleProducerWrite) && !tok.HasRole(RolePromoterBind) {
			s.respondText(w, r, tok.Subject, http.StatusForbidden, "Publish role required")
			return
		}
		body, err := s.readBodyLimited(r)
		if err != nil {
			s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
			return
		}
		cp, err := model.DecodeVersioned[model.Checkpoint](body, model.SchemaVersionV1)
		if err != nil {
			s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
			return
		}
		if cp.RepositoryID != tok.RepositoryID || cp.Namespace != tok.Namespace || cp.CheckpointID != cpID {
			s.respondText(w, r, tok.Subject, http.StatusForbidden, "Checkpoint identity does not match scoped path")
			return
		}
		// Complete-before-publish: every referenced stateArtifact blob must already exist
		var missingBlobs []string
		for _, art := range cp.StateArtifacts {
			hexPart, err := model.SHA256Hex(art.BlobDigest)
			if err != nil {
				s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
				return
			}
			exists, err := s.Objects.ExistsObject(blobObjectKey(hexPart))
			if err != nil {
				s.mapError(w, r, tok.Subject, err)
				return
			}
			if !exists {
				missingBlobs = append(missingBlobs, art.BlobDigest)
			}
		}
		if len(missingBlobs) > 0 {
			s.respondText(w, r, tok.Subject, http.StatusPreconditionFailed, "Missing referenced blobs: "+strings.Join(missingBlobs, ","))
			return
		}

		canonical, err := model.CanonicalMarshal(cp)
		if err != nil {
			s.respondText(w, r, tok.Subject, http.StatusInternalServerError, err.Error())
			return
		}
		if s.SigningSecret != "" {
			providedSig := strings.TrimSpace(r.Header.Get(model.SignatureHeader))
			verifiedSig := providedSig
			if providedSig != "" {
				if !model.VerifyManifest(s.SigningSecret, cp.RepositoryID, cp.Namespace, canonical, providedSig) {
					s.respondText(w, r, tok.Subject, http.StatusForbidden, "Invalid manifest signature")
					return
				}
			} else {
				verifiedSig = model.SignManifest(s.SigningSecret, cp.RepositoryID, cp.Namespace, canonical)
			}
			if err := s.Objects.PutObject(sigKey, []byte(verifiedSig), "text/plain"); err != nil {
				s.mapError(w, r, tok.Subject, err)
				return
			}
		}

		if err := s.Objects.PutObjectIfAbsent(objKey, canonical, "application/json"); err != nil {
			s.mapError(w, r, tok.Subject, err)
			return
		}
		s.respondText(w, r, tok.Subject, http.StatusCreated, model.SHA256Bytes(canonical))

	case http.MethodGet:
		data, err := s.Objects.GetObject(objKey)
		if err != nil {
			s.mapError(w, r, tok.Subject, err)
			return
		}
		if data == nil {
			s.respondText(w, r, tok.Subject, http.StatusNotFound, "Not found")
			return
		}
		if sigBytes, err := s.Objects.GetObject(sigKey); err == nil && len(sigBytes) > 0 {
			w.Header().Set(model.SignatureHeader, strings.TrimSpace(string(sigBytes)))
		}
		s.respondBytes(w, r, tok.Subject, http.StatusOK, data, "application/json")

	default:
		s.respondText(w, r, tok.Subject, http.StatusMethodNotAllowed, "Method not allowed")
	}
}

func (s *ScopedServer) handleBinding(w http.ResponseWriter, r *http.Request, tok *ScopedToken, repoKey string, segments []string) {
	if len(segments) != 5 {
		s.respondText(w, r, tok.Subject, http.StatusNotFound, "Invalid binding path")
		return
	}
	kind := segments[3]
	sha := segments[4]
	if err := model.RequireValidGitObjectID(kind, sha); err != nil {
		s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
		return
	}

	switch r.Method {
	case http.MethodPut:
		if kind != "commits" {
			s.respondText(w, r, tok.Subject, http.StatusMethodNotAllowed, "Only commit bindings are writable")
			return
		}
		if !tok.HasRole(RolePromoterBind) {
			s.respondText(w, r, tok.Subject, http.StatusForbidden, "Promoter role required to bind commits")
			return
		}
		body, err := s.readBodyLimited(r)
		if err != nil {
			s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
			return
		}
		binding, err := model.DecodeVersioned[model.CommitBinding](body, model.SchemaVersionV1)
		if err != nil {
			s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
			return
		}
		if binding.RepositoryID != tok.RepositoryID || binding.Namespace != tok.Namespace || binding.CommitSHA != sha {
			s.respondText(w, r, tok.Subject, http.StatusForbidden, "Binding identity mismatch")
			return
		}
		cpBytes, err := s.Objects.GetObject(checkpointObjectKey(repoKey, tok.Namespace, binding.CheckpointID))
		if err != nil {
			s.mapError(w, r, tok.Subject, err)
			return
		}
		if cpBytes == nil || model.SHA256Bytes(cpBytes) != binding.CheckpointDigest {
			s.respondText(w, r, tok.Subject, http.StatusPreconditionFailed, "Referenced checkpoint missing or digest mismatch")
			return
		}

		cKey := commitBindingObjectKey(repoKey, tok.Namespace, sha)
		tKey := treeBindingObjectKey(repoKey, tok.Namespace, binding.TreeSHA)
		if existingBytes, err := s.Objects.GetObject(cKey); err == nil && existingBytes != nil {
			if existing, decErr := model.DecodeVersioned[model.CommitBinding](existingBytes, model.SchemaVersionV1); decErr == nil {
				if existing.CheckpointID == binding.CheckpointID && existing.CheckpointDigest == binding.CheckpointDigest && existing.TreeSHA == binding.TreeSHA {
					s.respondText(w, r, tok.Subject, http.StatusOK, binding.CheckpointID)
					return
				}
				ifMatch := strings.TrimSpace(r.Header.Get("If-Match"))
				expectedPrev, pErr := strconv.ParseInt(ifMatch, 10, 64)
				if pErr != nil || expectedPrev != existing.Revision {
					s.respondText(w, r, tok.Subject, http.StatusConflict, fmt.Sprintf("Commit already bound at revision %d", existing.Revision))
					return
				}
				binding.Revision = existing.Revision + 1
			}
		}

		canonical, err := model.CanonicalMarshal(binding)
		if err != nil {
			s.respondText(w, r, tok.Subject, http.StatusInternalServerError, err.Error())
			return
		}
		if err := s.Objects.PutObject(cKey, canonical, "application/json"); err != nil {
			s.mapError(w, r, tok.Subject, err)
			return
		}
		if err := s.Objects.PutObject(tKey, canonical, "application/json"); err != nil {
			s.mapError(w, r, tok.Subject, err)
			return
		}
		s.respondText(w, r, tok.Subject, http.StatusCreated, binding.CheckpointID)

	case http.MethodGet:
		var objKey string
		switch kind {
		case "commits":
			objKey = commitBindingObjectKey(repoKey, tok.Namespace, sha)
		case "trees":
			objKey = treeBindingObjectKey(repoKey, tok.Namespace, sha)
		default:
			s.respondText(w, r, tok.Subject, http.StatusNotFound, "Invalid binding kind")
			return
		}
		data, err := s.Objects.GetObject(objKey)
		if err != nil {
			s.mapError(w, r, tok.Subject, err)
			return
		}
		if data == nil {
			s.respondText(w, r, tok.Subject, http.StatusNotFound, "Not found")
			return
		}
		s.respondBytes(w, r, tok.Subject, http.StatusOK, data, "application/json")

	default:
		s.respondText(w, r, tok.Subject, http.StatusMethodNotAllowed, "Method not allowed")
	}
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
	s.mu.Lock()
	s.auditLog = append(s.auditLog, rec)
	s.mu.Unlock()
	if s.Logger != nil {
		if b, err := json.Marshal(rec); err == nil {
			s.Logger.Println(string(b))
		}
	}
}
