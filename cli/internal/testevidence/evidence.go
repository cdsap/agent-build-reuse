package testevidence

import (
	"encoding/xml"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

const (
	StatusPassed     = "PASSED"
	StatusFailed     = "FAILED"
	StatusSkipped    = "SKIPPED"
	StatusIncomplete = "INCOMPLETE"

	ScopeFullClass    = "FULL_CLASS"
	ScopePartialClass = "PARTIAL_CLASS"
)

// ClassEvidence records one test class's execution result from a fresh JUnit XML report.
type ClassEvidence struct {
	ClassName  string `json:"className"`
	Status     string `json:"status"`
	Scope      string `json:"scope"`
	Sequence   int64  `json:"sequence"`
	Tests      int    `json:"tests"`
	Failures   int    `json:"failures"`
	Errors     int    `json:"errors"`
	Skipped    int    `json:"skipped"`
	DurationMs int64  `json:"durationMs"`
	RecordedAt string `json:"recordedAt"`
}

// Manifest is the versioned, HMAC-signable test attestation payload compatible with
// HardenedTestEvidenceManager and cdsap/agent-test-reuse.
type Manifest struct {
	SchemaVersion          int               `json:"schemaVersion"`
	RepositoryID           string            `json:"repositoryId"`
	Namespace              string            `json:"namespace"`
	TaskPath               string            `json:"taskPath"`
	SourceState            model.SourceState `json:"sourceState"`
	ContextFingerprint     string            `json:"contextFingerprint"`
	EnvironmentFingerprint string            `json:"environmentFingerprint"`
	CreatedAt              string            `json:"createdAt"`
	Signature              string            `json:"signature,omitempty"`
	Tests                  []ClassEvidence   `json:"tests"`
}

// ResolveOptions configures conservative fail-closed skip evaluation on CI.
type ResolveOptions struct {
	RepositoryID              string
	Namespace                 string
	TaskPath                  string
	SourceState               model.SourceState
	ContextFingerprint        string
	EnvironmentFingerprint    string
	SigningSecret             string
	MaxAge                    time.Duration
	AllowNestedClasses        bool
	ExplicitConsumerSelection bool
	ForceRun                  bool
	DryRun                    bool
	Now                       time.Time
}

// Resolution describes which test classes may safely be skipped and why any others were rejected.
type Resolution struct {
	Mode                 string            `json:"mode"`
	ReusedClasses        []string          `json:"reusedClasses"`
	WouldReuseClasses    []string          `json:"wouldReuseClasses"`
	RejectedClasses      map[string]string `json:"rejectedClasses"`
	DisableTaskCachePush bool              `json:"disableTaskCachePush"`
	GlobalRejectReason   string            `json:"globalRejectReason,omitempty"`
}

type junitTestSuite struct {
	XMLName   xml.Name         `xml:"testsuite"`
	TestCases []junitTestCase  `xml:"testcase"`
	Suites    []junitTestSuite `xml:"testsuite"`
}

type junitTestSuites struct {
	XMLName xml.Name         `xml:"testsuites"`
	Suites  []junitTestSuite `xml:"testsuite"`
}

type junitTestCase struct {
	ClassName string          `xml:"classname,attr"`
	Class     string          `xml:"class,attr"`
	Time      string          `xml:"time,attr"`
	Failures  []junitElemStub `xml:"failure"`
	Errors    []junitElemStub `xml:"error"`
	Skipped   []junitElemStub `xml:"skipped"`
}

type junitElemStub struct {
	Message string `xml:"message,attr"`
}

// ParseFreshJUnitXML walks one or more JUnit XML directories (or individual XML files),
// ignoring any file whose modification time is older than minModTime so stale XML reports
// from prior invocations can never forge passing test attestations.
func ParseFreshJUnitXML(paths []string, minModTime time.Time, sequence int64, recordedAt string) ([]ClassEvidence, error) {
	if recordedAt == "" {
		recordedAt = time.Now().UTC().Format(time.RFC3339)
	}
	type agg struct {
		tests, failures, errors, skipped int
		durationMs                       int64
	}
	byClass := map[string]*agg{}

	parseCases := func(cases []junitTestCase) {
		for _, tc := range cases {
			cn := strings.TrimSpace(tc.ClassName)
			if cn == "" {
				cn = strings.TrimSpace(tc.Class)
			}
			if cn == "" {
				continue
			}
			a := byClass[cn]
			if a == nil {
				a = &agg{}
				byClass[cn] = a
			}
			a.tests++
			if sec, err := strconv.ParseFloat(strings.TrimSpace(tc.Time), 64); err == nil && sec > 0 {
				a.durationMs += int64(sec * 1000.0)
			}
			switch {
			case len(tc.Failures) > 0:
				a.failures++
			case len(tc.Errors) > 0:
				a.errors++
			case len(tc.Skipped) > 0:
				a.skipped++
			}
		}
	}

	var walkSuite func(s junitTestSuite)
	walkSuite = func(s junitTestSuite) {
		parseCases(s.TestCases)
		for _, child := range s.Suites {
			walkSuite(child)
		}
	}

	for _, root := range paths {
		if strings.TrimSpace(root) == "" {
			continue
		}
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() || !strings.HasSuffix(strings.ToLower(d.Name()), ".xml") {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if !minModTime.IsZero() && info.ModTime().Before(minModTime) {
				return nil
			}
			raw, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			var single junitTestSuite
			if err := xml.Unmarshal(raw, &single); err == nil && single.XMLName.Local == "testsuite" {
				walkSuite(single)
				return nil
			}
			var multi junitTestSuites
			if err := xml.Unmarshal(raw, &multi); err == nil && multi.XMLName.Local == "testsuites" {
				for _, s := range multi.Suites {
					walkSuite(s)
				}
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("scan JUnit XML path %s: %w", root, err)
		}
	}

	out := make([]ClassEvidence, 0, len(byClass))
	for cn, a := range byClass {
		status := StatusPassed
		switch {
		case a.failures > 0 || a.errors > 0:
			status = StatusFailed
		case a.skipped > 0:
			status = StatusSkipped
		case a.tests == 0:
			status = StatusIncomplete
		}
		out = append(out, ClassEvidence{
			ClassName:  cn,
			Status:     status,
			Scope:      ScopeFullClass,
			Sequence:   sequence,
			Tests:      a.tests,
			Failures:   a.failures,
			Errors:     a.errors,
			Skipped:    a.skipped,
			DurationMs: a.durationMs,
			RecordedAt: recordedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ClassName < out[j].ClassName })
	return out, nil
}

// Merge applies correctness-first merge semantics: higher monotonic sequence wins,
// and on equal sequence any non-PASSED status conservatively overrides PASSED.
func Merge(existing, incoming Manifest) Manifest {
	byClass := make(map[string]ClassEvidence, len(existing.Tests)+len(incoming.Tests))
	for _, t := range existing.Tests {
		byClass[t.ClassName] = t
	}
	for _, next := range incoming.Tests {
		prev, ok := byClass[next.ClassName]
		if !ok {
			byClass[next.ClassName] = next
			continue
		}
		switch {
		case next.Sequence > prev.Sequence:
			byClass[next.ClassName] = next
		case next.Sequence < prev.Sequence:
			// keep prev
		case next.Status != StatusPassed:
			byClass[next.ClassName] = next
		case prev.Status != StatusPassed:
			// keep prev non-passing status
		default:
			if next.RecordedAt >= prev.RecordedAt {
				byClass[next.ClassName] = next
			}
		}
	}
	merged := incoming
	if existing.CreatedAt > merged.CreatedAt {
		merged.CreatedAt = existing.CreatedAt
	}
	merged.Tests = make([]ClassEvidence, 0, len(byClass))
	for _, v := range byClass {
		merged.Tests = append(merged.Tests, v)
	}
	sort.Slice(merged.Tests, func(i, j int) bool { return merged.Tests[i].ClassName < merged.Tests[j].ClassName })
	merged.Signature = ""
	return merged
}

// CanonicalUnsignedBytes marshals the manifest with Signature cleared for deterministic HMAC signing.
func (m Manifest) CanonicalUnsignedBytes() ([]byte, error) {
	cp := m
	if cp.SchemaVersion == 0 {
		cp.SchemaVersion = model.SchemaVersionV1
	}
	cp.Signature = ""
	if cp.Tests == nil {
		cp.Tests = []ClassEvidence{}
	}
	if cp.SourceState.ExternalInputKeys == nil {
		cp.SourceState.ExternalInputKeys = []string{}
	}
	return model.CanonicalMarshal(cp)
}

// Sign computes and attaches an HMAC-SHA256 signature over the canonical unsigned manifest.
func (m *Manifest) Sign(secret string) error {
	if secret == "" {
		return nil
	}
	raw, err := m.CanonicalUnsignedBytes()
	if err != nil {
		return err
	}
	m.Signature = model.SignManifest(secret, m.RepositoryID, m.Namespace, raw)
	return nil
}

// Verify checks the manifest's HMAC-SHA256 signature against secret.
func (m Manifest) Verify(secret string) bool {
	if secret == "" {
		return true
	}
	if strings.TrimSpace(m.Signature) == "" {
		return false
	}
	raw, err := m.CanonicalUnsignedBytes()
	if err != nil {
		return false
	}
	return model.VerifyManifest(secret, m.RepositoryID, m.Namespace, raw, m.Signature)
}

// Resolve evaluates which attested test classes can safely be skipped.
// Whenever at least one class is reused, DisableTaskCachePush is set to true so partial
// test execution can never pollute the shared native Gradle Build Cache.
func Resolve(m Manifest, opts ResolveOptions) Resolution {
	res := Resolution{
		Mode:              "RUN_ALL",
		ReusedClasses:     []string{},
		WouldReuseClasses: []string{},
		RejectedClasses:   map[string]string{},
	}
	if opts.ForceRun {
		res.GlobalRejectReason = "FORCE_RUN"
		return res
	}
	if opts.ExplicitConsumerSelection {
		res.GlobalRejectReason = "EXPLICIT_CONSUMER_TEST_SELECTION"
		return res
	}
	if opts.Namespace == "" {
		opts.Namespace = "default"
	}
	if m.SchemaVersion != model.SchemaVersionV1 {
		res.GlobalRejectReason = "UNSUPPORTED_SCHEMA"
		return res
	}
	if opts.SigningSecret != "" && !m.Verify(opts.SigningSecret) {
		res.GlobalRejectReason = "INVALID_SIGNATURE"
		return res
	}
	if (opts.RepositoryID != "" && m.RepositoryID != opts.RepositoryID) ||
		(opts.Namespace != "" && m.Namespace != opts.Namespace) {
		res.GlobalRejectReason = "UNTRUSTED_SCOPE"
		return res
	}
	if opts.TaskPath != "" && m.TaskPath != opts.TaskPath {
		res.GlobalRejectReason = "TASK_MISMATCH"
		return res
	}
	if opts.SourceState.GitTreeSHA != nil {
		if m.SourceState.GitTreeSHA == nil || *m.SourceState.GitTreeSHA != *opts.SourceState.GitTreeSHA ||
			m.SourceState.ExternalInputsDigest != opts.SourceState.ExternalInputsDigest {
			res.GlobalRejectReason = "SOURCE_MISMATCH"
			return res
		}
	}
	if opts.ContextFingerprint != "" && m.ContextFingerprint != opts.ContextFingerprint {
		res.GlobalRejectReason = "CONTEXT_MISMATCH"
		return res
	}
	if opts.EnvironmentFingerprint != "" && m.EnvironmentFingerprint != opts.EnvironmentFingerprint {
		res.GlobalRejectReason = "ENVIRONMENT_MISMATCH"
		return res
	}
	if opts.MaxAge > 0 {
		now := opts.Now
		if now.IsZero() {
			now = time.Now().UTC()
		}
		created, err := time.Parse(time.RFC3339, m.CreatedAt)
		if err != nil || now.After(created.Add(opts.MaxAge)) {
			res.GlobalRejectReason = "EXPIRED"
			return res
		}
	}

	var eligible []string
	for _, entry := range m.Tests {
		var reason string
		switch {
		case entry.Status == StatusFailed:
			reason = "FAILED"
		case entry.Status == StatusSkipped:
			reason = "SKIPPED"
		case entry.Status == StatusIncomplete:
			reason = "INCOMPLETE"
		case entry.Status != StatusPassed || entry.Failures > 0 || entry.Errors > 0 || entry.Skipped > 0 || entry.Tests <= 0:
			reason = "INCOMPLETE"
		case entry.Scope != ScopeFullClass:
			reason = "PARTIAL_CLASS"
		case !opts.AllowNestedClasses && strings.Contains(entry.ClassName, "$"):
			reason = "NESTED_CLASS"
		}
		if reason != "" {
			res.RejectedClasses[entry.ClassName] = reason
		} else {
			eligible = append(eligible, entry.ClassName)
		}
	}
	sort.Strings(eligible)
	res.WouldReuseClasses = eligible
	if opts.DryRun {
		res.Mode = "DRY_RUN"
		return res
	}
	if len(eligible) == 0 {
		return res
	}
	res.Mode = "REUSE"
	res.ReusedClasses = eligible
	res.DisableTaskCachePush = true
	return res
}

// RenderGradleInitScript generates a Gradle Kotlin init script that excludes verified
// passing test classes for taskPath and disables Build Cache push for partial runs.
func RenderGradleInitScript(taskPath string, skipClasses []string) string {
	var b strings.Builder
	b.WriteString("// Generated by agent-build-reuse test-evidence (compatible with cdsap/agent-test-reuse)\n")
	b.WriteString("import org.gradle.api.tasks.testing.Test\n\n")
	if len(skipClasses) == 0 {
		b.WriteString("// No eligible test classes to skip; all tests will execute normally.\n")
		return b.String()
	}
	b.WriteString("val abrSkippedClasses = setOf(\n")
	for _, c := range skipClasses {
		fmt.Fprintf(&b, "    %q,\n", c)
	}
	b.WriteString(")\n\n")
	b.WriteString("gradle.projectsEvaluated {\n")
	b.WriteString("    allprojects {\n")
	b.WriteString("        tasks.withType<Test>().configureEach {\n")
	if taskPath != "" {
		fmt.Fprintf(&b, "            if (path == %q) {\n", taskPath)
	} else {
		b.WriteString("            run {\n")
	}
	b.WriteString("                // Prevent partial test executions from polluting shared Build Cache.\n")
	b.WriteString("                outputs.doNotCacheIf(\"agent-build-reuse partial test-evidence reuse\") { true }\n")
	b.WriteString("                filter {\n")
	b.WriteString("                    abrSkippedClasses.forEach { excludeTestsMatching(it) }\n")
	b.WriteString("                    isFailOnNoMatchingTests = false\n")
	b.WriteString("                }\n")
	b.WriteString("            }\n")
	b.WriteString("        }\n")
	b.WriteString("    }\n")
	b.WriteString("}\n")
	return b.String()
}
