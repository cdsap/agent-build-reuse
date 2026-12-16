package server

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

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
		// Complete-before-publish: every referenced stateArtifact blob must already exist (verified concurrently).
		type blobCheckJob struct {
			digest  string
			hexPart string
		}
		checkJobs := make([]blobCheckJob, 0, len(cp.StateArtifacts))
		seenCheck := map[string]bool{}
		for _, art := range cp.StateArtifacts {
			hexPart, err := model.SHA256Hex(art.BlobDigest)
			if err != nil {
				s.respondText(w, r, tok.Subject, http.StatusBadRequest, err.Error())
				return
			}
			if !seenCheck[art.BlobDigest] {
				seenCheck[art.BlobDigest] = true
				checkJobs = append(checkJobs, blobCheckJob{digest: art.BlobDigest, hexPart: hexPart})
			}
		}
		var missingBlobs []string
		if len(checkJobs) > 0 {
			workers := defaultCasMissingConcurrency
			if len(checkJobs) < workers {
				workers = len(checkJobs)
			}
			jobCh := make(chan blobCheckJob, len(checkJobs))
			for _, j := range checkJobs {
				jobCh <- j
			}
			close(jobCh)
			var (
				mu       sync.Mutex
				firstErr error
				wg       sync.WaitGroup
			)
			for i := 0; i < workers; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for j := range jobCh {
						mu.Lock()
						failed := firstErr != nil
						mu.Unlock()
						if failed {
							return
						}
						exists, err := s.blobExists(blobObjectKey(j.hexPart))
						if err != nil {
							mu.Lock()
							if firstErr == nil {
								firstErr = err
							}
							mu.Unlock()
							return
						}
						if !exists {
							mu.Lock()
							missingBlobs = append(missingBlobs, j.digest)
							mu.Unlock()
						}
					}
				}()
			}
			wg.Wait()
			if firstErr != nil {
				s.mapError(w, r, tok.Subject, firstErr)
				return
			}
		}
		if len(missingBlobs) > 0 {
			sort.Strings(missingBlobs)
			s.respondText(w, r, tok.Subject, http.StatusPreconditionFailed, "Missing referenced blobs: "+strings.Join(missingBlobs, ","))
			return
		}

		canonical, err := model.CanonicalMarshal(cp)
		if err != nil {
			s.respondText(w, r, tok.Subject, http.StatusInternalServerError, err.Error())
			return
		}

		var verifiedSig string
		if s.SigningSecret != "" {
			providedSig := strings.TrimSpace(r.Header.Get(model.SignatureHeader))
			if providedSig != "" {
				if !model.VerifyManifest(s.SigningSecret, cp.RepositoryID, cp.Namespace, canonical, providedSig) {
					s.respondText(w, r, tok.Subject, http.StatusForbidden, "Invalid manifest signature")
					return
				}
				verifiedSig = providedSig
			} else if model.IsEd25519PublicKey(s.SigningSecret) {
				s.respondText(w, r, tok.Subject, http.StatusForbidden, "Missing Ed25519 manifest signature")
				return
			} else {
				verifiedSig = model.SignManifest(s.SigningSecret, cp.RepositoryID, cp.Namespace, canonical)
			}
		}

		// Write immutable checkpoint object FIRST so a 409 conflict can never overwrite an existing .sig!
		if err := s.Objects.PutObjectIfAbsent(objKey, canonical, "application/json"); err != nil {
			s.mapError(w, r, tok.Subject, err)
			return
		}
		if verifiedSig != "" {
			if err := s.Objects.PutObjectIfAbsent(sigKey, []byte(verifiedSig), "text/plain"); err != nil {
				s.mapError(w, r, tok.Subject, err)
				return
			}
		}
		s.Metrics.CheckpointPublishes.Add(1)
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
		s.Metrics.CheckpointReads.Add(1)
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
		s.Metrics.BindingWrites.Add(1)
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
		s.Metrics.BindingReads.Add(1)
		s.respondBytes(w, r, tok.Subject, http.StatusOK, data, "application/json")

	default:
		s.respondText(w, r, tok.Subject, http.StatusMethodNotAllowed, "Method not allowed")
	}
}
