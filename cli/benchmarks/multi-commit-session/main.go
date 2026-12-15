// Command multi-commit-session exposes the production transport adapters to the
// Python session runner. It uses only disposable local state and loopback HTTP.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/projectstate"
	"github.com/cdsap/agent-build-reuse/cli/internal/server"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

type request struct {
	Operation  string   `json:"operation"`
	Variant    string   `json:"variant"`
	Workspace  string   `json:"workspace"`
	Paths      []string `json:"paths"`
	LocalCache string   `json:"local_cache"`
}

type response struct {
	DurationMs      float64        `json:"duration_ms"`
	StorageBytes    int64          `json:"storage_bytes"`
	LocalCacheBytes int64          `json:"local_cache_bytes"`
	Files           int            `json:"files"`
	UploadedBytes   int64          `json:"uploaded_bytes"`
	DedupBytes      int64          `json:"dedup_bytes"`
	UploadedBlobs   int            `json:"uploaded_blobs"`
	DedupBlobs      int            `json:"dedup_blobs"`
	Requests        map[string]int `json:"requests"`
	Error           string         `json:"error,omitempty"`
}

type harness struct {
	root      string
	variant   string
	http      *httptest.Server
	artifacts map[string][]model.StateArtifact
	mu        sync.Mutex
	requests  map[string]int
}

func newHarness(root string) *harness {
	h := &harness{root: root, artifacts: map[string][]model.StateArtifact{}, requests: map[string]int{}}
	// Public, inert fixture value; no environment credentials or secret stores.
	const fixture = "public-local-benchmark-fixture"
	var scopes []server.ScopedToken
	for _, variant := range []string{"archive", "cas", "cas-local"} {
		scopes = append(scopes, server.ScopedToken{Token: fixture + variant, RepositoryID: "benchmark/session", Namespace: variant, Roles: []string{server.RoleProducerWrite, server.RoleCIRead}})
	}
	srv := server.NewScopedServer(store.NewLocalObjectStore(root), scopes, "")
	srv.Logger = log.New(io.Discard, "", 0)
	handler := srv.Handler()
	h.http = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.requests[r.Method+" "+r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]]++
		h.mu.Unlock()
		handler.ServeHTTP(w, r)
	}))
	return h
}

func treeBytes(root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if os.IsNotExist(err) && path == root {
			return nil
		}
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			total += info.Size()
		}
		return nil
	})
	return total, err
}

func (h *harness) run(req request) (response, error) {
	var rep response
	if req.Variant != "archive" && req.Variant != "cas" && req.Variant != "cas-local" {
		return rep, fmt.Errorf("unknown variant %q", req.Variant)
	}
	if h.variant != "" && h.variant != req.Variant {
		return rep, fmt.Errorf("use a separate helper process and empty backend per variant")
	}
	h.variant = req.Variant
	remote, err := store.NewHttpRemoteCheckpointStore(h.http.URL, "benchmark/session", req.Variant, "public-local-benchmark-fixture"+req.Variant, "")
	if err != nil {
		return rep, err
	}
	defer remote.Client.CloseIdleConnections()
	h.mu.Lock()
	h.requests = map[string]int{}
	h.mu.Unlock()
	start := time.Now()
	switch req.Operation {
	case "capture":
		capReq := projectstate.CaptureRequest{WorkspaceDir: req.Workspace, Profile: projectstate.ProfileOutputsOnly, AllowedLogicalPaths: req.Paths}
		var captured projectstate.CaptureReport
		if req.Variant == "archive" {
			captured, err = projectstate.NewArchiveProjectStateAdapter(remote).CaptureSharded(capReq, 16)
		} else {
			var cas projectstate.CASCaptureReport
			cas, err = projectstate.NewContentAddressedAdapter(remote).Capture(capReq)
			captured = cas.CaptureReport
			rep.UploadedBytes, rep.DedupBytes = cas.UploadedBytes, cas.DeduplicatedBytes
			rep.UploadedBlobs, rep.DedupBlobs = cas.UploadedBlobs, cas.DeduplicatedBlobs
		}
		if err != nil {
			return rep, err
		}
		if len(captured.SkippedPaths) > 0 || captured.TotalFiles == 0 {
			return rep, fmt.Errorf("empty or skipped capture: %+v", captured)
		}
		h.artifacts[req.Variant] = captured.Artifacts
		rep.Files = captured.TotalFiles
	case "restore":
		arts := h.artifacts[req.Variant]
		if len(arts) == 0 {
			return rep, fmt.Errorf("capture required before restore")
		}
		var blobs store.BlobStore = remote
		if req.LocalCache != "" {
			blobs = store.NewCachingBlobStore(remote, req.LocalCache, 0)
		}
		restored := projectstate.RestoreMixed(blobs, projectstate.RestoreRequest{WorkspaceDir: req.Workspace, Artifacts: arts})
		if len(restored.DeclinedReasons) > 0 || len(restored.RestoredArtifacts) != len(arts) {
			return rep, fmt.Errorf("incomplete restore: %+v", restored)
		}
		rep.Files = restored.RestoredFiles
	default:
		return rep, fmt.Errorf("unknown operation %q", req.Operation)
	}
	rep.DurationMs = float64(time.Since(start).Nanoseconds()) / 1e6
	// Each helper process has its own backend; blobs are globally addressed.
	rep.StorageBytes, err = treeBytes(h.root)
	if err != nil {
		return rep, err
	}
	if req.LocalCache != "" {
		rep.LocalCacheBytes, err = treeBytes(req.LocalCache)
		if err != nil {
			return rep, err
		}
	}
	h.mu.Lock()
	rep.Requests = h.requests
	h.mu.Unlock()
	return rep, nil
}

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: multi-commit-session <empty storage directory>")
	}
	h := newHarness(os.Args[1])
	defer h.http.Close()
	scanner := bufio.NewScanner(os.Stdin)
	encoder := json.NewEncoder(os.Stdout)
	for scanner.Scan() {
		var req request
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			log.Fatal(err)
		}
		rep, err := h.run(req)
		if err != nil {
			rep.Error = err.Error()
		}
		if err := encoder.Encode(rep); err != nil {
			log.Fatal(err)
		}
	}
	if err := scanner.Err(); err != nil {
		log.Fatal(err)
	}
}
