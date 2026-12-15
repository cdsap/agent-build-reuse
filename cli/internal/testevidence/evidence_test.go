package testevidence

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

func TestParseFreshJUnitXMLAndStaleFiltering(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()

	stalePath := filepath.Join(dir, "TEST-com.example.StaleTest.xml")
	if err := os.WriteFile(stalePath, []byte(`<testsuite name="com.example.StaleTest"><testcase classname="com.example.StaleTest" name="oldPass" time="0.1"/></testsuite>`), 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := now.Add(-10 * time.Minute)
	_ = os.Chtimes(stalePath, oldTime, oldTime)

	freshPath := filepath.Join(dir, "TEST-com.example.FreshTest.xml")
	xmlData := `<testsuites>
	  <testsuite name="com.example.PassTest">
	    <testcase classname="com.example.PassTest" name="t1" time="0.25"/>
	    <testcase classname="com.example.PassTest" name="t2" time="0.15"/>
	  </testsuite>
	  <testsuite name="com.example.FailTest">
	    <testcase classname="com.example.FailTest" name="t1" time="0.05"><failure message="boom"/></testcase>
	  </testsuite>
	  <testsuite name="com.example.SkipTest">
	    <testcase classname="com.example.SkipTest" name="t1" time="0.01"><skipped/></testcase>
	  </testsuite>
	</testsuites>`
	if err := os.WriteFile(freshPath, []byte(xmlData), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := ParseFreshJUnitXML([]string{dir}, now.Add(-1*time.Minute), 1, now.Format(time.RFC3339))
	if err != nil {
		t.Fatalf("ParseFreshJUnitXML: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 fresh classes (stale ignored), got %d: %+v", len(got), got)
	}
	byName := map[string]ClassEvidence{}
	for _, e := range got {
		byName[e.ClassName] = e
	}
	if byName["com.example.PassTest"].Status != StatusPassed || byName["com.example.PassTest"].Tests != 2 {
		t.Fatalf("unexpected PassTest: %+v", byName["com.example.PassTest"])
	}
	if byName["com.example.FailTest"].Status != StatusFailed || byName["com.example.FailTest"].Failures != 1 {
		t.Fatalf("unexpected FailTest: %+v", byName["com.example.FailTest"])
	}
	if byName["com.example.SkipTest"].Status != StatusSkipped || byName["com.example.SkipTest"].Skipped != 1 {
		t.Fatalf("unexpected SkipTest: %+v", byName["com.example.SkipTest"])
	}
}

func TestMergeSignVerifyAndResolve(t *testing.T) {
	tree := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	src := model.SourceState{
		GitTreeSHA:           &tree,
		ExternalInputsDigest: "sha256:0000000000000000000000000000000000000000000000000000000000000000",
	}
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	m1 := Manifest{
		SchemaVersion:          model.SchemaVersionV1,
		RepositoryID:           "cdsap/agent-build-reuse",
		Namespace:              "default",
		TaskPath:               ":app:testDemoDebugUnitTest",
		SourceState:            src,
		ContextFingerprint:     "sha256:ctx1",
		EnvironmentFingerprint: "jdk21-linux",
		CreatedAt:              now.Format(time.RFC3339),
		Tests: []ClassEvidence{
			{ClassName: "com.example.AlphaTest", Status: StatusPassed, Scope: ScopeFullClass, Sequence: 1, Tests: 3, RecordedAt: now.Format(time.RFC3339)},
			{ClassName: "com.example.BetaTest", Status: StatusPassed, Scope: ScopeFullClass, Sequence: 1, Tests: 2, RecordedAt: now.Format(time.RFC3339)},
			{ClassName: "com.example.Outer$NestedTest", Status: StatusPassed, Scope: ScopeFullClass, Sequence: 1, Tests: 1, RecordedAt: now.Format(time.RFC3339)},
		},
	}
	// Later failure on BetaTest MUST invalidate earlier pass!
	m2 := m1
	m2.Tests = []ClassEvidence{
		{ClassName: "com.example.BetaTest", Status: StatusFailed, Scope: ScopeFullClass, Sequence: 2, Tests: 2, Failures: 1, RecordedAt: now.Add(time.Minute).Format(time.RFC3339)},
	}
	merged := Merge(m1, m2)
	if err := merged.Sign("hmac-secret-1"); err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if !merged.Verify("hmac-secret-1") {
		t.Fatal("expected valid signature")
	}
	if merged.Verify("wrong-secret") {
		t.Fatal("expected wrong secret to fail Verify")
	}

	res := Resolve(merged, ResolveOptions{
		RepositoryID:           "cdsap/agent-build-reuse",
		Namespace:              "default",
		TaskPath:               ":app:testDemoDebugUnitTest",
		SourceState:            src,
		ContextFingerprint:     "sha256:ctx1",
		EnvironmentFingerprint: "jdk21-linux",
		SigningSecret:          "hmac-secret-1",
		MaxAge:                 24 * time.Hour,
		Now:                    now.Add(10 * time.Minute),
	})
	if res.Mode != "REUSE" || !res.DisableTaskCachePush {
		t.Fatalf("expected REUSE with DisableTaskCachePush=true, got %+v", res)
	}
	if len(res.ReusedClasses) != 1 || res.ReusedClasses[0] != "com.example.AlphaTest" {
		t.Fatalf("expected only AlphaTest reused, got %+v", res.ReusedClasses)
	}
	if res.RejectedClasses["com.example.BetaTest"] != "FAILED" {
		t.Fatalf("expected BetaTest rejected as FAILED, got %+v", res.RejectedClasses)
	}
	if res.RejectedClasses["com.example.Outer$NestedTest"] != "NESTED_CLASS" {
		t.Fatalf("expected NestedTest rejected as NESTED_CLASS, got %+v", res.RejectedClasses)
	}

	// Expired manifest fails closed
	expired := Resolve(merged, ResolveOptions{
		RepositoryID:  "cdsap/agent-build-reuse",
		Namespace:     "default",
		TaskPath:      ":app:testDemoDebugUnitTest",
		SigningSecret: "hmac-secret-1",
		MaxAge:        time.Hour,
		Now:           now.Add(2 * time.Hour),
	})
	if expired.Mode != "RUN_ALL" || expired.GlobalRejectReason != "EXPIRED" {
		t.Fatalf("expected EXPIRED fail-closed, got %+v", expired)
	}

	// Init script contains exclusion and doNotCacheIf guard
	script := RenderGradleInitScript(":app:testDemoDebugUnitTest", res.ReusedClasses)
	if !strings.Contains(script, `excludeTestsMatching(it)`) ||
		!strings.Contains(script, `"com.example.AlphaTest"`) ||
		!strings.Contains(script, `outputs.doNotCacheIf`) {
		t.Fatalf("unexpected generated init script:\n%s", script)
	}
}
