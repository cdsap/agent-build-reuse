package testevidence

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ParseGoTestJSON reads go test -json streams. A top-level test is reusable only
// after both it and its package complete successfully. Failed/skipped subtests,
// interrupted streams and failures in repeated runs never produce passing evidence.
// Producers must use a full run (no -run/-skip selection) with -count=1.
func ParseGoTestJSON(paths []string, minModTime time.Time, sequence int64, recordedAt string) ([]ClassEvidence, error) {
	if recordedAt == "" {
		recordedAt = time.Now().UTC().Format(time.RFC3339)
	}
	type testState struct {
		ran, passed, incomplete bool
		failures, skipped       int
		elapsed                 float64
	}
	type packageState struct {
		passed, bad bool
		tests       map[string]*testState
	}
	packages := map[string]*packageState{}
	for _, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		info, err := f.Stat()
		if err != nil {
			f.Close()
			return nil, err
		}
		if !minModTime.IsZero() && info.ModTime().Before(minModTime) {
			f.Close()
			continue
		}
		// Keep file completion separate: a prior complete stream must not mask a
		// truncated later invocation of the same package.
		active := map[string]bool{}
		decoder := json.NewDecoder(f)
		for {
			var event struct {
				Action, Package, Test string
				Elapsed               float64
			}
			err := decoder.Decode(&event)
			if err == io.EOF {
				break
			}
			if err != nil {
				f.Close()
				return nil, fmt.Errorf("invalid go test JSON in %s: %w", path, err)
			}
			if event.Package == "" || event.Action == "" {
				f.Close()
				return nil, fmt.Errorf("go test event requires Package and Action")
			}
			pkg := packages[event.Package]
			if pkg == nil {
				pkg = &packageState{tests: map[string]*testState{}}
				packages[event.Package] = pkg
			}
			active[event.Package] = true
			if event.Test == "" {
				switch event.Action {
				case "start":
					pkg.passed = false
				case "pass":
					pkg.passed = true
					active[event.Package] = false
				case "fail", "skip":
					pkg.bad = true
					active[event.Package] = false
				}
				continue
			}
			name := strings.SplitN(event.Test, "/", 2)[0]
			test := pkg.tests[name]
			if test == nil {
				test = &testState{}
				pkg.tests[name] = test
			}
			switch event.Action {
			case "run":
				if event.Test == name {
					if test.ran && !test.passed {
						test.incomplete = true
					}
					test.ran = true
					test.passed = false
				}
			case "pass":
				if event.Test == name {
					test.passed = true
					test.elapsed += event.Elapsed
				}
			case "fail":
				test.failures++
			case "skip":
				test.skipped++
			}
		}
		f.Close()
		for name, unfinished := range active {
			if unfinished {
				packages[name].bad = true
			}
		}
	}
	var result []ClassEvidence
	for packageName, pkg := range packages {
		for name, test := range pkg.tests {
			status := StatusPassed
			switch {
			case test.failures > 0:
				status = StatusFailed
			case test.skipped > 0:
				status = StatusSkipped
			case pkg.bad || !pkg.passed || !test.ran || !test.passed || test.incomplete:
				status = StatusIncomplete
			}
			result = append(result, ClassEvidence{
				ClassName:  packageName + "::" + name,
				Status:     status,
				Scope:      ScopeFullClass,
				Sequence:   sequence,
				Tests:      1,
				Failures:   test.failures,
				Skipped:    test.skipped,
				DurationMs: int64(test.elapsed * 1000),
				RecordedAt: recordedAt,
			})
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ClassName < result[j].ClassName })
	return result, nil
}

var goTestName = regexp.MustCompile(`^(Test|Example|Fuzz)[A-Za-z0-9_]*$`)

// RenderGoTestSkipArgs exports an anchored -skip expression for exactly one
// package. Pass the returned argv to go test for that package only.
func RenderGoTestSkipArgs(reusedClasses []string, packageName string) []string {
	seen := map[string]bool{}
	for _, class := range reusedClasses {
		pkg, name, ok := strings.Cut(class, "::")
		if ok && pkg == packageName && goTestName.MatchString(name) {
			seen[name] = true
		}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, regexp.QuoteMeta(name))
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil
	}
	return []string{"-skip", "^(" + strings.Join(names, "|") + ")$"}
}
