package testevidence

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestParseGoTestJSON(t *testing.T) {
	for _, tc := range []struct{ name, events, want string }{
		{"pass", `{"Action":"pass","Package":"example/p","Test":"TestOne"}
{"Action":"pass","Package":"example/p"}`, StatusPassed},
		{"truncated", `{"Action":"pass","Package":"example/p","Test":"TestOne"}`, StatusIncomplete},
		{"package failed", `{"Action":"pass","Package":"example/p","Test":"TestOne"}
{"Action":"fail","Package":"example/p"}`, StatusIncomplete},
		{"subtest skipped", `{"Action":"skip","Package":"example/p","Test":"TestOne/sub"}
{"Action":"pass","Package":"example/p","Test":"TestOne"}
{"Action":"pass","Package":"example/p"}`, StatusSkipped},
		{"repeated failure", `{"Action":"fail","Package":"example/p","Test":"TestOne"}
{"Action":"pass","Package":"example/p","Test":"TestOne"}
{"Action":"pass","Package":"example/p"}`, StatusFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "go.json")
			stream := "{\"Action\":\"start\",\"Package\":\"example/p\"}\n{\"Action\":\"run\",\"Package\":\"example/p\",\"Test\":\"TestOne\"}\n" + tc.events
			if err := os.WriteFile(path, []byte(stream), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := ParseGoTestJSON([]string{path}, time.Time{}, 3, "now")
			if err != nil || len(got) != 1 || got[0].Status != tc.want || got[0].ClassName != "example/p::TestOne" || got[0].Sequence != 3 {
				t.Fatalf("got=%+v err=%v", got, err)
			}
			got, err = ParseGoTestJSON([]string{path}, time.Now().Add(time.Hour), 3, "now")
			if err != nil || len(got) != 0 {
				t.Fatalf("stale evidence accepted: %+v %v", got, err)
			}
		})
	}
	path := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(path, []byte(`{"Action":`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseGoTestJSON([]string{path}, time.Time{}, 1, ""); err == nil {
		t.Fatal("malformed JSON accepted")
	}
}

func TestRenderGoTestSkipArgs(t *testing.T) {
	classes := []string{"p::TestZ", "other::TestOther", "p::TestA", "p::TestA", "p::TestA/sub", "p::Test.*"}
	want := []string{"-skip", "^(TestA|TestZ)$"}
	if got := RenderGoTestSkipArgs(classes, "p"); !reflect.DeepEqual(got, want) {
		t.Fatalf("got=%v", got)
	}
	if got := RenderGoTestSkipArgs(classes, "missing"); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestGoTestJSONInterleavingAndTruncatedRerun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.json")
	events := `{"Action":"start","Package":"p"}
{"Action":"start","Package":"q"}
{"Action":"run","Package":"p","Test":"TestOne"}
{"Action":"run","Package":"q","Test":"TestOne"}
{"Action":"pass","Package":"p","Test":"TestOne"}
{"Action":"pass","Package":"q","Test":"TestOne"}
{"Action":"pass","Package":"q"}
{"Action":"pass","Package":"p"}`
	if err := os.WriteFile(path, []byte(events), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := ParseGoTestJSON([]string{path}, time.Time{}, 1, "")
	if err != nil || len(got) != 2 || got[0].Status != StatusPassed || got[1].Status != StatusPassed {
		t.Fatalf("%+v %v", got, err)
	}
	rerun := filepath.Join(t.TempDir(), "rerun.json")
	if err := os.WriteFile(rerun, []byte(`{"Action":"run","Package":"p","Test":"TestOne"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err = ParseGoTestJSON([]string{path, rerun}, time.Time{}, 1, "")
	if err != nil || len(got) != 2 || got[0].Status != StatusIncomplete || got[1].Status != StatusPassed {
		t.Fatalf("truncated rerun: %+v %v", got, err)
	}
}
