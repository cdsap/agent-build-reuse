package checkpoint

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/gitid"
	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

func TestSelectCandidateMultiInvocationAndConservativeInvalidation(t *testing.T) {
	tree := strings.Repeat("a", 40)
	target := model.SourceState{GitTreeSHA: model.StrPtr(tree), ExternalInputsDigest: "sha256:00"}

	// Missing tree rejected
	if res := SelectCandidate(nil, model.SourceState{}, nil); res.Eligible || res.RejectionReason != "MISSING_TARGET_TREE" {
		t.Fatalf("expected MISSING_TARGET_TREE, got %+v", res)
	}

	makeRec := func(seq int64, id, outcome string, eligible bool, reqTasks []string) model.InvocationRecord {
		return model.InvocationRecord{
			Invocation: model.BuildInvocation{
				Sequence:       seq,
				InvocationID:   id,
				Outcome:        outcome,
				SourceBefore:   target,
				SourceAfter:    &target,
				RequestedTasks: reqTasks,
			},
			Completed:             true,
			EligibleForCheckpoint: eligible,
		}
	}

	// Cumulative multi-invocation coverage across inv-1 (:compileJava) + inv-2 (:test)
	invs := []model.InvocationRecord{
		makeRec(1, "inv-1", "SUCCEEDED", true, []string{":compileJava"}),
		makeRec(2, "inv-2", "SUCCEEDED", true, []string{":test"}),
	}
	res := SelectCandidate(invs, target, []string{":compileJava", ":test"})
	if !res.Eligible || len(res.SelectedInvocations) != 2 {
		t.Fatalf("expected eligible 2-invocation selection, got %+v", res)
	}

	// Failure after success invalidates earlier successes conservatively
	invsFailed := append(invs, makeRec(3, "inv-3", "FAILED", false, []string{":test"}))
	if res := SelectCandidate(invsFailed, target, []string{":compileJava"}); res.Eligible || res.RejectionReason != "INVALIDATED_BY_FAILURE" {
		t.Fatalf("expected INVALIDATED_BY_FAILURE, got %+v", res)
	}

	// Recovery invocation after failure must cover required tasks on its own
	invsRecovered := append(invsFailed, makeRec(4, "inv-4", "SUCCEEDED", true, []string{":compileJava"}))
	if res := SelectCandidate(invsRecovered, target, []string{":compileJava", ":test"}); res.Eligible || res.RejectionReason != "MISSING_REQUIRED_TASKS" {
		t.Fatalf("expected MISSING_REQUIRED_TASKS, got %+v", res)
	}
	if res := SelectCandidate(invsRecovered, target, []string{":compileJava"}); !res.Eligible || len(res.SelectedInvocations) != 1 || res.SelectedInvocations[0].Invocation.InvocationID != "inv-4" {
		t.Fatalf("expected only inv-4 after recovery, got %+v", res)
	}
}

func TestSelectAttributedKeysOrFallback(t *testing.T) {
	obs := []model.TaskKeyObservation{
		{InvocationSequence: 1, TaskPath: ":compileJava", NativeKey: "key-old", Origin: "LOCAL_AGENT"},
		{InvocationSequence: 2, TaskPath: ":compileJava", NativeKey: "key-local-1", Origin: "LOCAL_AGENT"},
		{InvocationSequence: 2, TaskPath: ":test", NativeKey: "key-upstream", Origin: "UPSTREAM_REMOTE"},
	}

	// Unsupported Gradle version rejects attribution
	if d := SelectAttributedKeysOrFallback("8.10", []string{":compileJava"}, obs, false); d.CompleteCoverage || !strings.HasPrefix(d.Reason, "UNSUPPORTED_GRADLE_VERSION") {
		t.Fatalf("expected unsupported version fallback, got %+v", d)
	}
	// Incomplete telemetry rejects attribution
	if d := SelectAttributedKeysOrFallback("9.7.1", []string{":compileJava"}, obs, true); d.CompleteCoverage {
		t.Fatalf("expected incomplete telemetry fallback, got %+v", d)
	}
	// Unattributed required task rejects attribution
	if d := SelectAttributedKeysOrFallback("9.7.1", []string{":compileJava", ":check"}, obs, false); d.CompleteCoverage || len(d.Unattributed) != 1 {
		t.Fatalf("expected unattributed task fallback, got %+v", d)
	}
	// Full coverage picks only latest local key and excludes UPSTREAM_REMOTE
	dec := SelectAttributedKeysOrFallback("9.7.1", []string{":compileJava", ":test"}, obs, false)
	if !dec.CompleteCoverage || len(dec.SelectedKeys) != 1 || dec.SelectedKeys[0] != "key-local-1" {
		t.Fatalf("unexpected attribution decision: %+v", dec)
	}
}

func TestCoordinatorPromoteKeyAttributedFallbackConflictsAndBindCommit(t *testing.T) {
	repo := t.TempDir()
	runGit(t, repo, "init")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "config", "user.name", "Test")
	_ = os.WriteFile(filepath.Join(repo, "App.kt"), []byte("fun main() = Unit\n"), 0o644)
	runGit(t, repo, "add", "App.kt")
	runGit(t, repo, "commit", "-m", "initial")

	id := gitid.NewWorkingTreeIdentity(repo)
	srcState, err := id.ComputeSourceState(nil)
	if err != nil {
		t.Fatalf("ComputeSourceState: %v", err)
	}

	stateDir := filepath.Join(repo, ".agent-build-reuse")
	coord := NewCheckpointCoordinator(repo, stateDir)

	// Record an eligible invocation on HEAD tree
	if err := coord.JournalStore.SaveInvocation(model.InvocationRecord{
		Invocation: model.BuildInvocation{
			SessionID:      "sess-1",
			InvocationID:   "inv-1",
			Sequence:       1,
			Outcome:        "SUCCEEDED",
			SourceBefore:   srcState,
			SourceAfter:    &srcState,
			RequestedTasks: []string{":compileKotlin"},
		},
		Completed:             true,
		EligibleForCheckpoint: true,
	}); err != nil {
		t.Fatalf("SaveInvocation: %v", err)
	}

	// Stage 3 entries: 1 attributed local, 1 obsolete local, 1 upstream
	kLocal := "11111111111111111111111111111111"
	kObsolete := "22222222222222222222222222222222"
	kUpstream := "33333333333333333333333333333333"
	_, _ = coord.StagingStore.StageBytes(kLocal, []byte("compiled-output-v1"), "LOCAL_AGENT", "inv-1")
	_, _ = coord.StagingStore.StageBytes(kObsolete, []byte("obsolete-output"), "LOCAL_AGENT", "inv-0")
	_, _ = coord.StagingStore.StageBytes(kUpstream, []byte("upstream-output"), "UPSTREAM_REMOTE", "inv-1")

	// Append complete key observation for :compileKotlin
	_ = coord.JournalStore.AppendKeyObservation("sess-1", model.TaskKeyObservation{
		InvocationSequence: 1,
		TaskPath:           ":compileKotlin",
		NativeKey:          kLocal,
		Origin:             "LOCAL_AGENT",
		SourceTreeSHA:      *srcState.GitTreeSHA,
		Provenance:         "BUILD_OP_LISTENER",
	})

	// Mock authenticated HTTP build cache server
	var mu sync.Mutex
	cacheBlobs := map[string][]byte{}
	cacheSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer promote-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/cache/")
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			b, ok := cacheBlobs[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(b)
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			cacheBlobs[key] = b
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer cacheSrv.Close()
	coord.HTTPClient = cacheSrv.Client()

	// 1. Key-attributed promotion uploads ONLY kLocal (not obsolete, not upstream)
	rep, err := coord.Promote(PromoteOptions{
		SessionID:            "sess-1",
		RepositoryID:         "org/app",
		Namespace:            "default",
		RequiredTasks:        []string{":compileKotlin"},
		TargetScopedCacheURL: cacheSrv.URL + "/cache/",
		AuthHeader:           "Bearer promote-secret",
		Mode:                 ModeKeyAttributedOptIn,
		GradleVersion:        "9.7.1",
	})
	if err != nil || !rep.Success {
		t.Fatalf("key-attributed Promote failed: rep=%+v err=%v", rep, err)
	}
	if rep.Mode != ModeKeyAttributedOptIn || rep.UploadedCount != 1 || rep.SelectedEntriesCount != 1 {
		t.Fatalf("expected 1 attributed key uploaded, got %+v", rep)
	}
	if _, ok := cacheBlobs[kObsolete]; ok {
		t.Fatalf("obsolete key must not be uploaded")
	}

	// 2. Re-promoting identical content skips already-present entry idempotently
	rep2, err := coord.Promote(PromoteOptions{
		SessionID:            "sess-1",
		RepositoryID:         "org/app",
		Namespace:            "default",
		RequiredTasks:        []string{":compileKotlin"},
		TargetScopedCacheURL: cacheSrv.URL + "/cache/",
		AuthHeader:           "Bearer promote-secret",
		Mode:                 ModeKeyAttributedOptIn,
		GradleVersion:        "9.7.1",
	})
	if err != nil || !rep2.Success || rep2.SkippedAlreadyPresent != 1 || rep2.UploadedCount != 0 {
		t.Fatalf("expected idempotent skip, got rep=%+v err=%v", rep2, err)
	}

	// 3. Conflicting payload on remote cache is rejected without overwriting
	mu.Lock()
	cacheBlobs[kLocal] = []byte("different-payload-on-remote")
	mu.Unlock()
	repConflict, err := coord.Promote(PromoteOptions{
		SessionID:            "sess-1",
		RepositoryID:         "org/app",
		Namespace:            "default",
		RequiredTasks:        []string{":compileKotlin"},
		TargetScopedCacheURL: cacheSrv.URL + "/cache/",
		AuthHeader:           "Bearer promote-secret",
		Mode:                 ModeKeyAttributedOptIn,
		GradleVersion:        "9.7.1",
	})
	if err != nil || repConflict.Success || repConflict.FailedKeys[kLocal] != "CONFLICT_DIFFERENT_PAYLOAD" {
		t.Fatalf("expected CONFLICT_DIFFERENT_PAYLOAD, got rep=%+v err=%v", repConflict, err)
	}

	// 4. Incomplete attribution falls back cleanly to ModeFinalValidation and invokes ValidationRunner on exported tree
	valCalled := false
	repFallback, err := coord.Promote(PromoteOptions{
		SessionID:            "sess-1",
		RepositoryID:         "org/app",
		Namespace:            "default",
		RequiredTasks:        []string{":compileKotlin"},
		TargetScopedCacheURL: cacheSrv.URL + "/cache/",
		AuthHeader:           "Bearer promote-secret",
		Mode:                 ModeKeyAttributedOptIn,
		GradleVersion:        "8.10", // unsupported -> forces fallback to FINAL_VALIDATION
		DryRun:               true,
		ValidationRunner: func(freshWs, valSessionID, valInvocationID string) int {
			valCalled = true
			if _, err := os.Stat(filepath.Join(freshWs, "App.kt")); err != nil {
				t.Errorf("exported workspace missing App.kt: %v", err)
				return 1
			}
			return 0
		},
	})
	if err != nil || !repFallback.Success || !valCalled || repFallback.Mode != ModeFinalValidation {
		t.Fatalf("expected fallback to ModeFinalValidation, got valCalled=%v rep=%+v err=%v", valCalled, repFallback, err)
	}

	// 5. BindCommit succeeds for matching HEAD and rejects a later commit with a different tree
	binding, err := coord.BindCommit("org/app", "default", rep.Checkpoint.CheckpointID, "HEAD")
	if err != nil || binding.CheckpointID != rep.Checkpoint.CheckpointID {
		t.Fatalf("BindCommit HEAD failed: %+v %v", binding, err)
	}

	_ = os.WriteFile(filepath.Join(repo, "App.kt"), []byte("fun main() = println(2)\n"), 0o644)
	runGit(t, repo, "add", "App.kt")
	runGit(t, repo, "commit", "-m", "second commit with different tree")
	if _, err := coord.BindCommit("org/app", "default", rep.Checkpoint.CheckpointID, "HEAD"); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("expected tree-mismatch rejection on BindCommit, got %v", err)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}
