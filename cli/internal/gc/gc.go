// Package gc plans and applies offline garbage collection of checkpoint stores.
package gc

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/projectstate"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

type Report struct {
	DryRun     bool               `json:"dryRun"`
	Cutoff     time.Time          `json:"cutoff"`
	Inspected  int                `json:"inspected"`
	Candidates []store.ObjectInfo `json:"candidates"`
	Deleted    []string           `json:"deleted"`
}

// Collect requires exclusive access: stop all readers and writers for this store.
// It validates the complete reference graph before the first deletion. The age
// grace period also protects recently uploaded, not-yet-published blobs.
func Collect(s store.ObjectStore, cutoff time.Time, dryRun bool) (Report, error) {
	report := Report{DryRun: dryRun, Cutoff: cutoff, Candidates: []store.ObjectInfo{}, Deleted: []string{}}
	objects, err := s.ListPrefix("")
	if err != nil {
		return report, err
	}
	report.Inspected = len(objects)
	inventory := map[string]store.ObjectInfo{}
	remove := map[string]bool{}
	live := map[string]bool{}
	expired := map[string]bool{}
	for _, o := range objects {
		inventory[o.Key] = o
	}
	read := func(key string) ([]byte, error) {
		b, e := s.GetObject(key)
		if e != nil {
			return nil, e
		}
		if b == nil {
			return nil, fmt.Errorf("object disappeared: %s", key)
		}
		return b, nil
	}
	mark := func(digest string) error {
		hex, err := model.SHA256Hex(digest)
		if err != nil {
			return err
		}
		live["blobs/sha256/"+hex[:2]+"/"+hex] = true
		return nil
	}
	for _, o := range objects {
		if !strings.HasPrefix(o.Key, "manifests/") || strings.HasSuffix(o.Key, ".sig") {
			continue
		}
		b, err := read(o.Key)
		if err != nil {
			return report, err
		}
		cp, err := model.DecodeVersioned[model.Checkpoint](b, model.SchemaVersionV1)
		if err != nil {
			return report, fmt.Errorf("checkpoint %s: %w", o.Key, err)
		}
		rk, err := model.RepoKey(cp.RepositoryID)
		if err != nil {
			return report, err
		}
		if err := model.RequireValidNamespace(cp.Namespace); err != nil {
			return report, err
		}
		if err := model.RequireValidID("checkpointId", cp.CheckpointID); err != nil {
			return report, err
		}
		expected := fmt.Sprintf("manifests/v1/%s/%s/checkpoints/%s.json", rk, cp.Namespace, cp.CheckpointID)
		if o.Key != expected {
			return report, fmt.Errorf("checkpoint path mismatch: %s", o.Key)
		}
		created, err := time.Parse(time.RFC3339Nano, cp.CreatedAt)
		if err != nil {
			return report, fmt.Errorf("checkpoint %s: invalid createdAt", o.Key)
		}
		if created.Before(cutoff) && !o.UpdatedAt.IsZero() && o.UpdatedAt.Before(cutoff) {
			expired[o.Key] = true
			remove[o.Key] = true
			if _, ok := inventory[strings.TrimSuffix(o.Key, ".json")+".sig"]; ok {
				remove[strings.TrimSuffix(o.Key, ".json")+".sig"] = true
			}
			continue
		}
		for _, entry := range cp.CacheEntries {
			if err := mark(entry.PayloadDigest); err != nil {
				return report, err
			}
		}
		for _, art := range cp.StateArtifacts {
			if err := mark(art.BlobDigest); err != nil {
				return report, err
			}
			if projectstate.IsCASArtifact(art) {
				hex, _ := model.SHA256Hex(art.BlobDigest)
				data, err := read("blobs/sha256/" + hex[:2] + "/" + hex)
				if err != nil {
					return report, err
				}
				if model.SHA256Bytes(data) != art.BlobDigest {
					return report, fmt.Errorf("corrupt CAS manifest %s", art.BlobDigest)
				}
				manifest, err := model.DecodeVersioned[projectstate.CASFileManifest](data, model.SchemaVersionV1)
				if err != nil {
					return report, err
				}
				if manifest.Files == nil {
					return report, fmt.Errorf("CAS manifest %s has no files array", art.BlobDigest)
				}
				for _, file := range manifest.Files {
					if file.SymlinkTarget != "" {
						continue
					}
					if err := mark(file.BlobDigest); err != nil {
						return report, err
					}
				}
			}
		}
	}
	for _, o := range objects {
		if strings.HasPrefix(o.Key, "bindings/") {
			b, err := read(o.Key)
			if err != nil {
				return report, err
			}
			binding, err := model.DecodeVersioned[model.CommitBinding](b, model.SchemaVersionV1)
			if err != nil {
				return report, err
			}
			rk, err := model.RepoKey(binding.RepositoryID)
			if err != nil {
				return report, err
			}
			if err := model.RequireValidNamespace(binding.Namespace); err != nil {
				return report, err
			}
			if err := model.RequireValidID("checkpointId", binding.CheckpointID); err != nil {
				return report, err
			}
			if err := model.RequireValidGitObjectID("commitSha", binding.CommitSHA); err != nil {
				return report, err
			}
			if err := model.RequireValidGitObjectID("treeSha", binding.TreeSHA); err != nil {
				return report, err
			}
			bindingPrefix := fmt.Sprintf("bindings/v1/%s/%s/", rk, binding.Namespace)
			if o.Key != bindingPrefix+"commits/"+binding.CommitSHA+".json" && o.Key != bindingPrefix+"trees/"+binding.TreeSHA+".json" {
				return report, fmt.Errorf("binding path mismatch: %s", o.Key)
			}
			cpKey := fmt.Sprintf("manifests/v1/%s/%s/checkpoints/%s.json", rk, binding.Namespace, binding.CheckpointID)
			if expired[cpKey] {
				remove[o.Key] = true
			}
		}
		if strings.HasPrefix(o.Key, "blobs/sha256/") && !live[o.Key] && !o.UpdatedAt.IsZero() && o.UpdatedAt.Before(cutoff) {
			parts := strings.Split(o.Key, "/")
			if len(parts) == 4 {
				if hex, err := model.SHA256Hex("sha256:" + parts[3]); err == nil && parts[2] == hex[:2] {
					remove[o.Key] = true
				}
			}
		}
	}
	for key := range remove {
		report.Candidates = append(report.Candidates, inventory[key])
	}
	// Delete bindings first, checkpoints next, blobs last. Stop immediately on error.
	rank := func(key string) int {
		if strings.HasPrefix(key, "bindings/") {
			return 0
		}
		if strings.HasPrefix(key, "manifests/") {
			return 1
		}
		return 2
	}
	sort.Slice(report.Candidates, func(i, j int) bool {
		a, b := report.Candidates[i].Key, report.Candidates[j].Key
		if rank(a) != rank(b) {
			return rank(a) < rank(b)
		}
		return a < b
	})
	if !dryRun {
		for _, o := range report.Candidates {
			if err := s.DeleteObject(o.Key); err != nil {
				return report, fmt.Errorf("delete %s: %w", o.Key, err)
			}
			report.Deleted = append(report.Deleted, o.Key)
		}
	}
	return report, nil
}
