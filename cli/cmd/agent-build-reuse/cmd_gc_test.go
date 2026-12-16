package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	storagegc "github.com/cdsap/agent-build-reuse/cli/internal/gc"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func TestGCCommand(t *testing.T) {
	wd := t.TempDir()
	root := filepath.Join(wd, ".agent-build-reuse", "store")
	local := store.NewLocalFileStore(root)
	ref, err := local.Put([]byte("orphan"))
	if err != nil {
		t.Fatal(err)
	}
	path, _ := local.BlobPath(ref.Digest)
	old := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	for _, dry := range []bool{true, false} {
		args := []string{"gc", "--json", "--older-than", "7d"}
		if dry {
			args = append(args, "--dry-run")
		}
		var out, stderr bytes.Buffer
		if code := executeCLI(args, wd, bytes.NewReader(nil), &out, &stderr); code != 0 {
			t.Fatalf("%d: %s", code, &stderr)
		}
		var report storagegc.Report
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		if len(report.Candidates) != 1 || report.DryRun != dry {
			t.Fatalf("%+v", report)
		}
		if exists, _ := local.Exists(ref.Digest); exists != dry {
			t.Fatalf("exists=%t dry=%t", exists, dry)
		}
	}
	for _, args := range [][]string{{"--older-than", "0d"}, {"--older-than", "-1h"}, {"--older-than", "nope"}, {"--older-than"}, {"--unknown"}, {"extra"}, {"--remote", "https://example.com"}} {
		var out, stderr bytes.Buffer
		if code := executeCLI(append([]string{"gc"}, args...), wd, bytes.NewReader(nil), &out, &stderr); code == 0 {
			t.Fatalf("accepted %v", args)
		}
	}
}
