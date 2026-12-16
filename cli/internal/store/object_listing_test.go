package store

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalListDelete(t *testing.T) {
	s := NewLocalObjectStore(t.TempDir())
	if err := s.PutObject("a/b", []byte("abc"), ""); err != nil {
		t.Fatal(err)
	}
	objects, err := s.ListPrefix("a/")
	if err != nil || len(objects) != 1 || objects[0].Key != "a/b" || objects[0].SizeBytes != 3 || objects[0].UpdatedAt.IsZero() {
		t.Fatalf("%+v %v", objects, err)
	}
	if err := s.DeleteObject("a/b"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteObject("a/b"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(s.RootDir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteObject("link/outside"); err == nil {
		t.Fatal("followed symlink")
	}
	if _, err := s.ListPrefix("../"); err == nil {
		t.Fatal("accepted traversal")
	}
}

func TestCloudListPaginationAndDelete(t *testing.T) {
	for _, backend := range []string{"gcs", "s3"} {
		t.Run(backend, func(t *testing.T) {
			pages := 0
			deletes := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					deletes++
					if !strings.HasSuffix(r.URL.Path, "scope/a b") {
						t.Errorf("delete path %s", r.URL.Path)
					}
					w.WriteHeader(204)
					return
				}
				pages++
				if r.URL.Query().Get("prefix") != "scope/a" {
					t.Errorf("prefix: %s", r.URL.RawQuery)
				}
				if backend == "gcs" {
					if pages == 1 {
						fmt.Fprint(w, `{"items":[{"name":"scope/a b","size":"3","updated":"2026-01-01T00:00:00Z"}],"nextPageToken":"a +/="}`)
					} else {
						if r.URL.Query().Get("pageToken") != "a +/=" {
							t.Error("lost token")
						}
						fmt.Fprint(w, `{"items":[{"name":"scope/abc","size":"2","updated":"2026-01-01T00:00:00Z"}]}`)
					}
				} else {
					if r.URL.Path != "/bucket/" {
						t.Errorf("list path %s", r.URL.Path)
					}
					if pages == 1 {
						fmt.Fprint(w, `<ListBucketResult><Contents><Key>scope/a b</Key><Size>3</Size><LastModified>2026-01-01T00:00:00Z</LastModified></Contents><IsTruncated>true</IsTruncated><NextContinuationToken>a +/=</NextContinuationToken></ListBucketResult>`)
					} else {
						if r.URL.Query().Get("continuation-token") != "a +/=" {
							t.Error("lost token")
						}
						fmt.Fprint(w, `<ListBucketResult><Contents><Key>scope/abc</Key><Size>2</Size><LastModified>2026-01-01T00:00:00Z</LastModified></Contents></ListBucketResult>`)
					}
				}
			}))
			defer srv.Close()
			var s ObjectStore
			if backend == "gcs" {
				s = &GCSObjectStore{Bucket: "bucket", Prefix: "scope", BaseURL: srv.URL, Client: srv.Client()}
			} else {
				s = &S3ObjectStore{Bucket: "bucket", Prefix: "scope", Endpoint: srv.URL, ForcePathStyle: true, Client: srv.Client()}
			}
			objects, err := s.ListPrefix("a")
			if err != nil || len(objects) != 2 || objects[0].Key != "a b" || objects[0].UpdatedAt.IsZero() {
				t.Fatalf("%+v %v", objects, err)
			}
			if err := s.DeleteObject("a b"); err != nil {
				t.Fatal(err)
			}
			if deletes != 1 || pages != 2 {
				t.Fatalf("pages=%d deletes=%d", pages, deletes)
			}
		})
	}
}
