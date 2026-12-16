package testevidence

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
)

func TestParseXCResultJSONAndRenderAppleSkipArgs(t *testing.T) {
	sample := `{
	  "testNodes": [
	    {
	      "name": "AppTestPlan",
	      "nodeType": "Test Plan",
	      "children": [
	        {
	          "name": "CoreKitTests.xctest",
	          "nodeType": "Unit test bundle",
	          "children": [
	            {
	              "name": "ParserTests",
	              "nodeType": "Test Suite",
	              "children": [
	                {"name": "testTokenize()", "nodeType": "Test Case", "result": "Passed", "duration": "0.015s"},
	                {"name": "testFormat()", "nodeType": "Test Case", "result": "Passed", "duration": "0.025s"}
	              ]
	            },
	            {
	              "name": "FlakySuite",
	              "nodeType": "Test Suite",
	              "children": [
	                {"name": "testPass()", "nodeType": "Test Case", "result": "Passed", "duration": "0.010s"},
	                {"name": "testFail()", "nodeType": "Test Case", "result": "Failed", "duration": "0.020s"}
	              ]
	            },
	            {
	              "name": "SkippedSuite",
	              "nodeType": "Test Suite",
	              "children": [
	                {"name": "testSkip()", "nodeType": "Test Case", "result": "Skipped", "duration": "0.001s"}
	              ]
	            }
	          ]
	        }
	      ]
	    }
	  ]
	}`
	tmp := t.TempDir()
	jsonPath := filepath.Join(tmp, "tests.json")
	if err := os.WriteFile(jsonPath, []byte(sample), 0o644); err != nil {
		t.Fatal(err)
	}

	entries, err := ParseXCResultJSON([]string{jsonPath}, time.Time{}, 1, "2026-12-16T00:00:00Z")
	if err != nil {
		t.Fatalf("ParseXCResultJSON: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 suites, got %d: %+v", len(entries), entries)
	}

	tree := "sha256:apple-tree"
	manifest := Manifest{
		SchemaVersion: model.SchemaVersionV1,
		RepositoryID:  "acme/ios-app",
		Namespace:     "xcode",
		TaskPath:      "CoreKitTests",
		SourceState:   model.SourceState{GitTreeSHA: &tree},
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
		Tests:         entries,
	}
	if err := manifest.Sign("top-secret"); err != nil {
		t.Fatalf("Sign: %v", err)
	}
	res := Resolve(manifest, ResolveOptions{
		RepositoryID:  "acme/ios-app",
		Namespace:     "xcode",
		TaskPath:      "CoreKitTests",
		SourceState:   manifest.SourceState,
		SigningSecret: "top-secret",
		MaxAge:        time.Hour,
	})
	if res.Mode != "REUSE" || len(res.ReusedClasses) != 1 || res.ReusedClasses[0] != "CoreKitTests.ParserTests" {
		t.Fatalf("unexpected resolution: %+v", res)
	}
	if res.RejectedClasses["CoreKitTests.FlakySuite"] != "FAILED" || res.RejectedClasses["CoreKitTests.SkippedSuite"] != "SKIPPED" {
		t.Fatalf("expected failed/skipped suites rejected, got %+v", res.RejectedClasses)
	}

	xcArgs := RenderXcodeSkipArgs(res.ReusedClasses)
	wantXC := []string{"-skip-testing:CoreKitTests/ParserTests"}
	if !reflect.DeepEqual(xcArgs, wantXC) {
		t.Fatalf("RenderXcodeSkipArgs=%v want=%v", xcArgs, wantXC)
	}

	spmArgs := RenderSwiftTestSkipArgs(res.ReusedClasses)
	wantSPM := []string{"--skip", "CoreKitTests.ParserTests"}
	if !reflect.DeepEqual(spmArgs, wantSPM) {
		t.Fatalf("RenderSwiftTestSkipArgs=%v want=%v", spmArgs, wantSPM)
	}
}

func TestSwiftTestXUnitXMLToAppleSkipArgs(t *testing.T) {
	xunit := `<?xml version="1.0" encoding="UTF-8"?>
<testsuites>
  <testsuite name="AppTests.AuthTests" tests="2" failures="0">
    <testcase classname="AppTests.AuthTests" name="testLogin" time="0.02"/>
    <testcase classname="AppTests.AuthTests" name="testLogout" time="0.01"/>
  </testsuite>
</testsuites>`
	tmp := t.TempDir()
	xmlPath := filepath.Join(tmp, "xunit.xml")
	if err := os.WriteFile(xmlPath, []byte(xunit), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err := ParseFreshJUnitXML([]string{xmlPath}, time.Time{}, 1, "2026-12-16T00:00:00Z")
	if err != nil {
		t.Fatalf("ParseFreshJUnitXML: %v", err)
	}
	if len(entries) != 1 || entries[0].ClassName != "AppTests.AuthTests" || entries[0].Status != StatusPassed {
		t.Fatalf("unexpected entries: %+v", entries)
	}
	if got := RenderXcodeSkipArgs([]string{entries[0].ClassName}); !reflect.DeepEqual(got, []string{"-skip-testing:AppTests/AuthTests"}) {
		t.Fatalf("unexpected xcode skip args: %v", got)
	}
}
