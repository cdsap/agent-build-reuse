package server

import (
	"fmt"
	"net/http"
	"sort"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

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
		s.Metrics.BlobUploads.Add(1)
		s.Metrics.BlobBytesUploaded.Add(int64(len(data)))
		s.respondText(w, r, tok.Subject, http.StatusCreated, digest)

	case http.MethodGet:
		data, err := s.Objects.GetObject(objKey)
		if err != nil {
			s.mapError(w, r, tok.Subject, err)
			return
		}
		if data == nil {
			s.Metrics.BlobMisses.Add(1)
			s.respondText(w, r, tok.Subject, http.StatusNotFound, "Not found")
			return
		}
		if actual := model.SHA256Bytes(data); actual != digest {
			s.respondText(w, r, tok.Subject, http.StatusUnprocessableEntity, fmt.Sprintf("Corrupted blob %s (actual %s)", digest, actual))
			return
		}
		s.Metrics.BlobHits.Add(1)
		s.Metrics.BlobBytesDownloaded.Add(int64(len(data)))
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
				s.Metrics.CasMissingMisses.Add(1)
			} else {
				s.Metrics.CasMissingHits.Add(1)
			}
		}
		s.Metrics.CasMissingQueries.Add(1)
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
