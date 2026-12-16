package testevidence

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
)

type xcResultRoot struct {
	TestNodes []xcTestNode `json:"testNodes"`
}

type xcTestNode struct {
	NodeIdentifier string       `json:"nodeIdentifier"`
	Name           string       `json:"name"`
	NodeType       string       `json:"nodeType"`
	Result         string       `json:"result"`
	Duration       string       `json:"duration"`
	Children       []xcTestNode `json:"children"`
}

// ParseXCResultBundle invokes `xcrun xcresulttool get test-results tests --path <bundlePath>`
// and converts the returned JSON test tree into ClassEvidence records.
func ParseXCResultBundle(bundlePath string, minModTime time.Time, sequence int64, recordedAt string) ([]ClassEvidence, error) {
	info, err := os.Stat(bundlePath)
	if err != nil {
		return nil, fmt.Errorf("stat xcresult bundle %s: %w", bundlePath, err)
	}
	if !minModTime.IsZero() && info.ModTime().Before(minModTime) {
		return nil, nil
	}
	out, err := exec.Command("xcrun", "xcresulttool", "get", "test-results", "tests", "--path", bundlePath).Output()
	if err != nil {
		return nil, fmt.Errorf("xcresulttool get test-results tests: %w", err)
	}
	return ParseXCResultJSONBytes(out, sequence, recordedAt)
}

// ParseXCResultJSON reads one or more JSON files produced by
// `xcrun xcresulttool get test-results tests --path <bundle.xcresult>` and aggregates
// suite-level ClassEvidence entries named "<Target>.<Suite>".
func ParseXCResultJSON(paths []string, minModTime time.Time, sequence int64, recordedAt string) ([]ClassEvidence, error) {
	var all []ClassEvidence
	for _, p := range paths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		info, err := os.Stat(p)
		if err != nil {
			return nil, fmt.Errorf("stat xcresult JSON %s: %w", p, err)
		}
		if !minModTime.IsZero() && info.ModTime().Before(minModTime) {
			continue
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("read xcresult JSON %s: %w", p, err)
		}
		entries, err := ParseXCResultJSONBytes(raw, sequence, recordedAt)
		if err != nil {
			return nil, fmt.Errorf("parse xcresult JSON %s: %w", p, err)
		}
		all = append(all, entries...)
	}
	return all, nil
}

// ParseXCResultJSONBytes parses the JSON output of `xcresulttool get test-results tests`.
func ParseXCResultJSONBytes(raw []byte, sequence int64, recordedAt string) ([]ClassEvidence, error) {
	if recordedAt == "" {
		recordedAt = time.Now().UTC().Format(time.RFC3339)
	}
	var root xcResultRoot
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, err
	}

	type agg struct {
		tests, failures, errors, skipped int
		durationMs                       int64
	}
	bySuite := map[string]*agg{}

	var walk func(node xcTestNode, targetName, suiteName string)
	walk = func(node xcTestNode, targetName, suiteName string) {
		nt := strings.ToLower(strings.TrimSpace(node.NodeType))
		switch nt {
		case "unit test bundle", "ui test bundle", "test bundle":
			targetName = strings.TrimSuffix(strings.TrimSpace(node.Name), ".xctest")
		case "test suite":
			if strings.TrimSpace(node.Name) != "" {
				suiteName = strings.TrimSpace(node.Name)
			}
		case "test case":
			key := suiteName
			if targetName != "" && suiteName != "" {
				key = targetName + "." + suiteName
			} else if key == "" {
				// Fallback to nodeIdentifier like "Target/Suite/testMethod()"
				parts := strings.Split(strings.TrimSpace(node.NodeIdentifier), "/")
				if len(parts) >= 2 {
					key = parts[0] + "." + parts[1]
				}
			}
			if key == "" {
				return
			}
			a := bySuite[key]
			if a == nil {
				a = &agg{}
				bySuite[key] = a
			}
			a.tests++
			a.durationMs += parseAppleDurationMs(node.Duration)
			switch strings.ToLower(strings.TrimSpace(node.Result)) {
			case "passed", "expected failure":
				// passed
			case "skipped":
				a.skipped++
			default:
				a.failures++
			}
			return
		}
		for _, child := range node.Children {
			walk(child, targetName, suiteName)
		}
	}

	for _, n := range root.TestNodes {
		walk(n, "", "")
	}

	out := make([]ClassEvidence, 0, len(bySuite))
	for suite, a := range bySuite {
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
			ClassName:  suite,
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

func parseAppleDurationMs(raw string) int64 {
	s := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), "s"))
	if s == "" {
		return 0
	}
	// Handle comma decimal separators (e.g. "0,012")
	s = strings.ReplaceAll(s, ",", ".")
	if sec, err := strconv.ParseFloat(s, 64); err == nil && sec > 0 {
		return int64(sec * 1000.0)
	}
	return 0
}

// RenderXcodeSkipArgs formats verified passing test suites as `xcodebuild test`
// `-skip-testing:<Target>/<Suite>` arguments.
func RenderXcodeSkipArgs(reusedClasses []string) []string {
	var args []string
	seen := map[string]bool{}
	for _, raw := range reusedClasses {
		spec := toXcodeTestIdentifier(raw)
		if spec == "" || seen[spec] {
			continue
		}
		seen[spec] = true
		args = append(args, "-skip-testing:"+spec)
	}
	sort.Strings(args)
	return args
}

// RenderSwiftTestSkipArgs formats verified passing test suites as `swift test`
// `--skip <Target.Suite>` argument pairs.
func RenderSwiftTestSkipArgs(reusedClasses []string) []string {
	var suites []string
	seen := map[string]bool{}
	for _, raw := range reusedClasses {
		spec := toSwiftTestIdentifier(raw)
		if spec == "" || seen[spec] {
			continue
		}
		seen[spec] = true
		suites = append(suites, spec)
	}
	sort.Strings(suites)
	args := make([]string, 0, len(suites)*2)
	for _, s := range suites {
		args = append(args, "--skip", s)
	}
	return args
}

func toXcodeTestIdentifier(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, " \t\r\n") {
		return ""
	}
	if strings.Contains(s, "/") {
		return s
	}
	if idx := strings.IndexByte(s, '.'); idx > 0 && idx < len(s)-1 {
		return s[:idx] + "/" + s[idx+1:]
	}
	return s
}

func toSwiftTestIdentifier(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, " \t\r\n") {
		return ""
	}
	return strings.ReplaceAll(s, "/", ".")
}
