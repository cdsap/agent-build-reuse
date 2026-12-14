package projectstate

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func baseCompat() model.CompatibilityRequirements {
	return model.CompatibilityRequirements{
		GradleVersion:    "9.7.1",
		JavaMajorVersion: "21",
		JavaVendor:       "Temurin",
		OSFamily:         "linux",
		OSArch:           "amd64",
		PluginVersions:   map[string]string{},
	}
}

func TestKotlinICTrimmingAndOutputsOnlyRestore(t *testing.T) {
	tmp := t.TempDir()
	ls := store.NewLocalFileStore(filepath.Join(tmp, "store"))
	adapter := NewArchiveProjectStateAdapter(ls)

	prodWs := filepath.Join(tmp, "producer")
	_ = os.MkdirAll(filepath.Join(prodWs, "app/build/libs"), 0o755)
	_ = os.MkdirAll(filepath.Join(prodWs, "app/build/kotlin/compileKotlin"), 0o755)
	_ = os.WriteFile(filepath.Join(prodWs, "app/build/libs/app.jar"), []byte("jar-v1"), 0o644)
	_ = os.WriteFile(filepath.Join(prodWs, "app/build/kotlin/compileKotlin/lookups.bin"), bytes.Repeat([]byte{7}, 65536), 0o644)

	// Default OUTPUTS_ONLY trims */build/kotlin
	capRep, err := adapter.Capture(CaptureRequest{
		WorkspaceDir:        prodWs,
		Profile:             ProfileOutputsOnly,
		Compatibility:       baseCompat(),
		AllowedLogicalPaths: []string{"app/build", "app/build/kotlin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(capRep.Artifacts) != 1 || capRep.TotalFiles != 1 {
		t.Fatalf("expected 1 artifact and 1 file after trimming kotlin IC, got %d/%d", len(capRep.Artifacts), capRep.TotalFiles)
	}
	if capRep.SkippedPaths["app/build/kotlin"] != "KOTLIN_IC_EXCLUDED_IN_OUTPUTS_ONLY" {
		t.Fatalf("unexpected skip reason: %v", capRep.SkippedPaths)
	}

	// Consumer workspace restore cleans stale files inside owned root
	consWs := filepath.Join(tmp, "consumer")
	_ = os.MkdirAll(filepath.Join(consWs, "app/build/libs"), 0o755)
	_ = os.WriteFile(filepath.Join(consWs, "app/build/libs/stale.jar"), []byte("stale"), 0o644)

	restRep := adapter.Restore(RestoreRequest{
		WorkspaceDir:         consWs,
		Artifacts:            capRep.Artifacts,
		CurrentCompatibility: baseCompat(),
	})
	if len(restRep.RestoredArtifacts) != 1 {
		t.Fatalf("expected 1 restored artifact, declined=%v", restRep.DeclinedReasons)
	}
	if _, err := os.Stat(filepath.Join(consWs, "app/build/libs/stale.jar")); !os.IsNotExist(err) {
		t.Fatal("stale file should have been removed during transactional restore")
	}
	data, _ := os.ReadFile(filepath.Join(consWs, "app/build/libs/app.jar"))
	if string(data) != "jar-v1" {
		t.Fatalf("unexpected jar content: %q", string(data))
	}
}

func TestQuiescenceLockValidationAndZipSlipRejection(t *testing.T) {
	tmp := t.TempDir()
	ls := store.NewLocalFileStore(filepath.Join(tmp, "store"))
	adapter := NewArchiveProjectStateAdapter(ls)
	adapter.Limits.MaxUncompressedBytesPerArtifact = 1024

	ws := filepath.Join(tmp, "ws")
	histDir := filepath.Join(ws, ".gradle/9.7.1/executionHistory")
	_ = os.MkdirAll(histDir, 0o755)
	_ = os.WriteFile(filepath.Join(histDir, "executionHistory.bin"), []byte("hist"), 0o644)

	// Missing .lock -> rejected
	repMissing, _ := adapter.Capture(CaptureRequest{
		WorkspaceDir:           ws,
		Profile:                ProfileIncrementalExperimental,
		Compatibility:          baseCompat(),
		AllowedLogicalPaths:    []string{".gradle/9.7.1/executionHistory"},
		RequireQuiescedHistory: true,
	})
	if len(repMissing.Artifacts) != 0 || !strings.HasPrefix(repMissing.SkippedPaths[".gradle/9.7.1/executionHistory"], "INVALID_HISTORY_LOCK") {
		t.Fatalf("expected INVALID_HISTORY_LOCK, got %v", repMissing.SkippedPaths)
	}

	// Active OS lock -> rejected with DAEMON_NOT_QUIESCED
	lockPath := filepath.Join(histDir, "executionHistory.lock")
	_ = os.WriteFile(lockPath, bytes.Repeat([]byte{1}, 17), 0o644)
	lf, err := os.OpenFile(lockPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		repLocked, _ := adapter.Capture(CaptureRequest{
			WorkspaceDir:           ws,
			Profile:                ProfileIncrementalExperimental,
			Compatibility:          baseCompat(),
			AllowedLogicalPaths:    []string{".gradle/9.7.1/executionHistory"},
			RequireQuiescedHistory: true,
		})
		_ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)
		if len(repLocked.Artifacts) != 0 || !strings.HasPrefix(repLocked.SkippedPaths[".gradle/9.7.1/executionHistory"], "DAEMON_NOT_QUIESCED") {
			t.Fatalf("expected DAEMON_NOT_QUIESCED, got %v", repLocked.SkippedPaths)
		}
	}
	_ = lf.Close()

	// Path traversal zip rejected
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("app/build/../../evil.txt")
	_, _ = w.Write([]byte("pwned"))
	_ = zw.Close()
	ref, _ := ls.Put(buf.Bytes())

	res := adapter.Restore(RestoreRequest{
		WorkspaceDir: ws,
		Artifacts: []model.StateArtifact{{
			SchemaVersion: 1,
			Kind:          "OUTPUT_ARCHIVE",
			Profile:       ProfileOutputsOnly,
			LogicalPath:   "app/build",
			BlobDigest:    ref.Digest,
			SizeBytes:     ref.SizeBytes,
			Compatibility: baseCompat(),
		}},
		CurrentCompatibility: baseCompat(),
	})
	if len(res.RestoredArtifacts) != 0 || !strings.Contains(res.DeclinedReasons["app/build"], "PATH_TRAVERSAL") {
		t.Fatalf("expected PATH_TRAVERSAL rejection, got %v", res.DeclinedReasons)
	}

	// Cost/benefit estimator check
	estSkip := EvaluateSelectiveRestore(10*1024*1024, 10*1024*1024, 500, 1000, true, 500)
	if estSkip.Recommendation != RecommendSkipRestore {
		t.Fatalf("expected skip, got %+v", estSkip)
	}
	estGo := EvaluateSelectiveRestore(10*1024*1024, 10*1024*1024, 500, 5000, true, 500)
	if estGo.Recommendation != RecommendRestoreFullProfile {
		t.Fatalf("expected restore, got %+v", estGo)
	}
}

func TestProtectedSourcePolicyAllowsGeneratedSrcInsideBuildButBlocksRealSources(t *testing.T) {
	allowed := []string{
		"core/datastore-proto/build/extracted-include-protos/main/src",
		"core/datastore-proto/build/extracted-include-protos/main/src/proto/user.proto",
		"build-logic/convention/build/generated-sources/kotlin-dsl-plugins/kotlin/Nia.gradle.kts",
		"build/generated/src/main/Foo.kt",
		".gradle/9.7.1/executionHistory",
	}
	for _, p := range allowed {
		if isProtectedSourceRoot(p) {
			t.Errorf("expected generated output path %q to be allowed, got protected=true", p)
		}
	}

	blocked := []string{
		"src",
		"src/main/kotlin/App.kt",
		"core/model/src",
		"core/model/src/main/kotlin/Model.kt",
		"core/model/src/main/build/fake.jar",
		"app/build.gradle.kts",
		"settings.gradle.kts",
		".git/HEAD",
		"app/build/.git/config",
		"app/build/signing.pem",
		"app/build/release.key",
		"app/build/.env",
		"app/.gradle",
	}
	for _, p := range blocked {
		if !isProtectedSourceRoot(p) {
			t.Errorf("expected protected source/secret path %q to be blocked, got protected=false", p)
		}
	}

	// End-to-end sharded capture + restore containing Protobuf's `.../build/extracted-include-protos/main/src`
	tmp := t.TempDir()
	ls := store.NewLocalFileStore(filepath.Join(tmp, "store"))
	adapter := NewArchiveProjectStateAdapter(ls)

	prodWs := filepath.Join(tmp, "producer")
	protoSrcDir := filepath.Join(prodWs, "core/datastore-proto/build/extracted-include-protos/main/src")
	_ = os.MkdirAll(protoSrcDir, 0o755)
	_ = os.WriteFile(filepath.Join(protoSrcDir, "prefs.proto"), []byte("syntax = \"proto3\";"), 0o644)

	capRep, err := adapter.CaptureSharded(CaptureRequest{
		WorkspaceDir:        prodWs,
		Profile:             ProfileOutputsOnly,
		Compatibility:       baseCompat(),
		AllowedLogicalPaths: []string{"core/datastore-proto/build"},
	}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(capRep.Artifacts) != 1 {
		t.Fatalf("expected 1 sharded artifact, got %d (skipped=%v)", len(capRep.Artifacts), capRep.SkippedPaths)
	}

	consWs := filepath.Join(tmp, "consumer")
	restRep := adapter.RestoreSharded(RestoreRequest{
		WorkspaceDir:         consWs,
		Artifacts:            capRep.Artifacts,
		CurrentCompatibility: baseCompat(),
	})
	if len(restRep.RestoredArtifacts) != 1 || len(restRep.DeclinedReasons) != 0 {
		t.Fatalf("expected sharded protobuf restore to succeed, restored=%d declined=%v", len(restRep.RestoredArtifacts), restRep.DeclinedReasons)
	}
	got, err := os.ReadFile(filepath.Join(consWs, "core/datastore-proto/build/extracted-include-protos/main/src/prefs.proto"))
	if err != nil || string(got) != "syntax = \"proto3\";" {
		t.Fatalf("unexpected restored proto content: %q err=%v", string(got), err)
	}
}
