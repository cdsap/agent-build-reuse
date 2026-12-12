package server

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

// handleGradleCache serves the scoped native Gradle HTTP Build Cache protocol:
//   - /cache/{repoKey}/{namespace}/{nativeKey}
//   - /cache/{nativeKey} (uses token's own repoKey + namespace)
//
// Accepts both `Authorization: Bearer <token>` and HTTP Basic Auth (password = <token>)
// so unmodified Gradle `HttpBuildCache` clients authenticate cleanly.
func (s *ScopedServer) handleGradleCache(w http.ResponseWriter, r *http.Request) {
	tok := s.authenticate(r, true)
	if tok == nil {
		s.respondText(w, r, "anonymous", http.StatusUnauthorized, "Missing or invalid credentials")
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
			s.Metrics.CacheMisses.Add(1)
			s.respondText(w, r, tok.Subject, http.StatusNotFound, "Not found")
			return
		}
		s.Metrics.CacheHits.Add(1)
		s.Metrics.CacheBytesDownloaded.Add(int64(len(data)))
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
		s.Metrics.CacheUploads.Add(1)
		s.Metrics.CacheBytesUploaded.Add(int64(len(data)))
		s.respondText(w, r, tok.Subject, http.StatusCreated, nativeKey)

	default:
		s.respondText(w, r, tok.Subject, http.StatusMethodNotAllowed, "Method not allowed")
	}
}
