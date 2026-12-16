package projectstate

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cdsap/agent-build-reuse/cli/internal/model"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func captureLinkFixture(kind, ws string, bs store.BlobStore) (CaptureReport, error) {
	req := CaptureRequest{WorkspaceDir: ws, AllowedLogicalPaths: []string{"build"}, Compatibility: baseCompat()}
	switch kind {
	case "cas":
		r, err := NewContentAddressedAdapter(bs).Capture(req)
		return r.CaptureReport, err
	case "sharded":
		return NewArchiveProjectStateAdapter(bs).CaptureSharded(req, 1)
	default:
		return NewArchiveProjectStateAdapter(bs).Capture(req)
	}
}

func TestRelativeSymlinkRoundTrip(t *testing.T) {
	for _, kind := range []string{"archive", "sharded", "cas"} {
		t.Run(kind, func(t *testing.T) {
			ws := t.TempDir()
			bs := store.NewLocalFileStore(t.TempDir())
			for _, p := range []string{"build/Foo.framework/Versions/A/Foo", "build/Kit.xcframework/macos/Foo.framework/Versions/A/Foo", "build/.build/arm64-apple-macosx/debug/tool"} {
				mustMkdir(t, filepath.Dir(filepath.Join(ws, p)))
				if err := os.WriteFile(filepath.Join(ws, p), []byte("binary"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			links := map[string]string{
				"build/Foo.framework/Versions/Current": "A", "build/Foo.framework/Foo": "Versions/Current/Foo",
				"build/Kit.xcframework/macos/Foo.framework/Versions/Current": "A", "build/Kit.xcframework/macos/Foo.framework/Foo": "Versions/Current/Foo",
				"build/.build/debug": "arm64-apple-macosx/debug",
			}
			for p, target := range links {
				if err := os.Symlink(target, filepath.Join(ws, p)); err != nil {
					t.Fatal(err)
				}
			}
			cap, err := captureLinkFixture(kind, ws, bs)
			if err != nil {
				t.Fatal(err)
			}
			dst := t.TempDir()
			rep := RestoreMixed(bs, RestoreRequest{WorkspaceDir: dst, Artifacts: cap.Artifacts, CurrentCompatibility: baseCompat()})
			if len(rep.RestoredArtifacts) != 1 {
				t.Fatalf("restore declined: %v", rep.DeclinedReasons)
			}
			for p, target := range links {
				got, err := os.Readlink(filepath.Join(dst, p))
				if err != nil || got != target {
					t.Fatalf("%s: got %q, %v", p, got, err)
				}
			}
			for _, p := range []string{"build/Foo.framework/Foo", "build/Kit.xcframework/macos/Foo.framework/Foo", "build/.build/debug/tool"} {
				got, err := os.ReadFile(filepath.Join(dst, p))
				if err != nil || string(got) != "binary" {
					t.Fatalf("%s: %q, %v", p, got, err)
				}
			}
		})
	}
}

func mustMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0755); err != nil {
		t.Fatal(err)
	}
}

func TestUnsafeSymlinkCapture(t *testing.T) {
	for _, kind := range []string{"archive", "sharded", "cas"} {
		for _, target := range []string{"/tmp/outside", "../outside", "../src", ".git/config", "C:/outside", `..\outside`} {
			t.Run(kind+"/"+target, func(t *testing.T) {
				ws := t.TempDir()
				mustMkdir(t, filepath.Join(ws, "build"))
				if err := os.Symlink(target, filepath.Join(ws, "build/link")); err != nil {
					t.Fatal(err)
				}
				_, err := captureLinkFixture(kind, ws, store.NewLocalFileStore(t.TempDir()))
				if err == nil || !strings.Contains(err.Error(), "UNSAFE_SYMLINK_ESCAPE") {
					t.Fatalf("expected unsafe rejection, got %v", err)
				}
			})
		}
	}
}

func TestUnsafeSymlinkRestore(t *testing.T) {
	cases := []struct {
		name  string
		links map[string]string
		file  string
	}{
		{"absolute", map[string]string{"build/link": "/tmp/outside"}, ""},
		{"escape", map[string]string{"build/link": "../outside"}, ""},
		{"protected", map[string]string{"build/link": ".git/config"}, ""},
		{"chain", map[string]string{"build/link": "dir/alias/../outside", "build/dir/alias": ".."}, ""},
		{"case-chain", map[string]string{"build/link": "dir/alias/../outside", "build/Dir/Alias": ".."}, ""},
		{"protected-case", map[string]string{"build/link": ".GIT/config"}, ""},
		{"cycle", map[string]string{"build/link": "other", "build/other": "link"}, ""},
		{"write-through", map[string]string{"build/link": "dir"}, "build/link/payload"},
		{"cross-root", map[string]string{"build/link": "../other"}, ""},
	}
	for _, kind := range []string{"archive", "sharded", "cas"} {
		for _, tc := range cases {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				bs := store.NewLocalFileStore(t.TempDir())
				art := model.StateArtifact{SchemaVersion: 1, LogicalPath: "build", Compatibility: baseCompat()}
				var data []byte
				if kind == "cas" {
					art.Kind = KindCASFileManifest
					manifest := CASFileManifest{SchemaVersion: 1, LogicalRoot: "build"}
					for p, target := range tc.links {
						manifest.Files = append(manifest.Files, CASFileEntry{Path: p, SymlinkTarget: target})
					}
					if tc.file != "" {
						ref, err := bs.Put([]byte("payload"))
						if err != nil {
							t.Fatal(err)
						}
						manifest.Files = append(manifest.Files, CASFileEntry{Path: tc.file, BlobDigest: ref.Digest, SizeBytes: 7})
					}
					var err error
					data, err = model.CanonicalMarshal(manifest)
					if err != nil {
						t.Fatal(err)
					}
				} else {
					var buf bytes.Buffer
					zw := zip.NewWriter(&buf)
					if kind == "sharded" {
						art.Kind = KindShardedOutputArchive
						w, err := zw.Create(shardManifestEntryName)
						if err != nil {
							t.Fatal(err)
						}
						if _, err = w.Write([]byte(`{"schemaVersion":1,"ownedRoots":["build","other"]}`)); err != nil {
							t.Fatal(err)
						}
					}
					for p, target := range tc.links {
						h := &zip.FileHeader{Name: p}
						h.SetMode(os.ModeSymlink | 0777)
						w, err := zw.CreateHeader(h)
						if err != nil {
							t.Fatal(err)
						}
						if _, err = w.Write([]byte(target)); err != nil {
							t.Fatal(err)
						}
					}
					if tc.file != "" {
						w, err := zw.Create(tc.file)
						if err != nil {
							t.Fatal(err)
						}
						if _, err = w.Write([]byte("payload")); err != nil {
							t.Fatal(err)
						}
					}
					if err := zw.Close(); err != nil {
						t.Fatal(err)
					}
					data = buf.Bytes()
				}
				ref, err := bs.Put(data)
				if err != nil {
					t.Fatal(err)
				}
				art.BlobDigest = ref.Digest
				ws := t.TempDir()
				mustMkdir(t, filepath.Join(ws, "build"))
				if err := os.WriteFile(filepath.Join(ws, "build/old"), []byte("keep"), 0644); err != nil {
					t.Fatal(err)
				}
				rep := RestoreMixed(bs, RestoreRequest{WorkspaceDir: ws, Artifacts: []model.StateArtifact{art}, CurrentCompatibility: baseCompat()})
				if len(rep.RestoredArtifacts) != 0 || !strings.Contains(rep.DeclinedReasons["build"], "UNSAFE_SYMLINK_ESCAPE") {
					t.Fatalf("expected unsafe rejection: %+v", rep)
				}
				if got, err := os.ReadFile(filepath.Join(ws, "build/old")); err != nil || string(got) != "keep" {
					t.Fatalf("existing output changed: %q %v", got, err)
				}
			})
		}
	}
}

func TestSymlinkOnlyCASAndSchemaCompatibility(t *testing.T) {
	bs := store.NewLocalFileStore(t.TempDir())
	ws := t.TempDir()
	mustMkdir(t, filepath.Join(ws, "build"))
	if err := os.Symlink("missing", filepath.Join(ws, "build/link")); err != nil {
		t.Fatal(err)
	}
	cap, err := captureLinkFixture("cas", ws, bs)
	if err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	rep := RestoreMixed(bs, RestoreRequest{WorkspaceDir: dst, Artifacts: cap.Artifacts, CurrentCompatibility: baseCompat()})
	if len(rep.RestoredArtifacts) != 1 {
		t.Fatalf("restore declined: %+v", rep)
	}
	if target, err := os.Readlink(filepath.Join(dst, "build/link")); err != nil || target != "missing" {
		t.Fatalf("link: %q %v", target, err)
	}
	data, err := model.CanonicalMarshal(CASFileEntry{Path: "build/file", BlobDigest: "digest", SizeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "symlinkTarget") {
		t.Fatalf("regular entry changed schema: %s", data)
	}
	manifest, err := model.DecodeVersioned[CASFileManifest]([]byte(`{"schemaVersion":1,"logicalRoot":"build","files":[{"path":"build/file","blobDigest":"digest","sizeBytes":1}]}`), 1)
	if err != nil || manifest.Files[0].SymlinkTarget != "" {
		t.Fatalf("legacy manifest: %+v %v", manifest, err)
	}
}

func TestCopyRecursivePreservesSymlink(t *testing.T) {
	src := t.TempDir()
	if err := os.Symlink("missing", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "copied")
	if err := copyRecursive(src, dst); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(filepath.Join(dst, "link")); err != nil || target != "missing" {
		t.Fatalf("link: %q %v", target, err)
	}
}

func TestSymlinkWorkspaceParentRejected(t *testing.T) {
	for _, kind := range []string{"archive", "sharded", "cas"} {
		t.Run(kind, func(t *testing.T) {
			bs := store.NewLocalFileStore(t.TempDir())
			producer := t.TempDir()
			mustMkdir(t, filepath.Join(producer, "module/build"))
			if err := os.WriteFile(filepath.Join(producer, "module/build/file"), []byte("new"), 0644); err != nil {
				t.Fatal(err)
			}
			req := CaptureRequest{WorkspaceDir: producer, AllowedLogicalPaths: []string{"module/build"}, Compatibility: baseCompat()}
			var cap CaptureReport
			var err error
			switch kind {
			case "archive":
				cap, err = NewArchiveProjectStateAdapter(bs).Capture(req)
			case "sharded":
				cap, err = NewArchiveProjectStateAdapter(bs).CaptureSharded(req, 1)
			case "cas":
				r, e := NewContentAddressedAdapter(bs).Capture(req)
				cap, err = r.CaptureReport, e
			}
			if err != nil {
				t.Fatal(err)
			}
			ws := t.TempDir()
			outside := t.TempDir()
			mustMkdir(t, filepath.Join(outside, "build"))
			if err := os.WriteFile(filepath.Join(outside, "build/old"), []byte("keep"), 0644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(ws, "module")); err != nil {
				t.Fatal(err)
			}
			rep := RestoreMixed(bs, RestoreRequest{WorkspaceDir: ws, Artifacts: cap.Artifacts, CurrentCompatibility: baseCompat()})
			if len(rep.RestoredArtifacts) != 0 || !strings.Contains(rep.DeclinedReasons[cap.Artifacts[0].LogicalPath], "UNSAFE_SYMLINK_ESCAPE") {
				t.Fatalf("expected unsafe rejection: %+v", rep)
			}
			if got, err := os.ReadFile(filepath.Join(outside, "build/old")); err != nil || string(got) != "keep" {
				t.Fatalf("outside output changed: %q %v", got, err)
			}
			_, _, _, _, reason := validateCaptureRoot(ws, "module/build", ProfileOutputsOnly, req)
			if !strings.Contains(reason, "UNSAFE_SYMLINK_ESCAPE") {
				t.Fatalf("capture accepted parent alias: %s", reason)
			}
		})
	}
}

func TestSymlinkFilesystemNormalizationEscape(t *testing.T) {
	// Some Apple filesystems treat composed and decomposed Unicode names as aliases.
	probe := t.TempDir()
	mustMkdir(t, filepath.Join(probe, "caf\u00e9"))
	if _, err := os.Stat(filepath.Join(probe, "cafe\u0301")); os.IsNotExist(err) {
		t.Skip("filesystem does not normalize Unicode names")
	}
	ws := t.TempDir()
	mustMkdir(t, filepath.Join(ws, "build/caf\u00e9"))
	links := map[string]string{"build/link": "cafe\u0301/alias/../outside", "build/caf\u00e9/alias": ".."}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(ws, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, kind := range []string{"archive", "sharded", "cas"} {
		t.Run(kind, func(t *testing.T) {
			if _, err := captureLinkFixture(kind, ws, store.NewLocalFileStore(t.TempDir())); err == nil || !strings.Contains(err.Error(), "UNSAFE_SYMLINK_ESCAPE") {
				t.Fatalf("accepted normalized escape: %v", err)
			}
		})
	}
	// The same validation runs on staged links received from untrusted artifacts.
	stage := t.TempDir()
	mustMkdir(t, filepath.Join(stage, "build/caf\u00e9"))
	if reason := installSymlinks(stage, []string{"build"}, links); !strings.Contains(reason, "UNSAFE_SYMLINK_ESCAPE") {
		t.Fatalf("accepted normalized restore: %s", reason)
	}
}
