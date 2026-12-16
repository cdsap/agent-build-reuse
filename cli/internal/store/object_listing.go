package store

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ObjectInfo describes a key relative to the configured store root/prefix.
type ObjectInfo struct {
	Key       string    `json:"key"`
	SizeBytes int64     `json:"sizeBytes"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// ListPrefix returns every matching object, including all service pages.
func (l *LocalObjectStore) ListPrefix(prefix string) ([]ObjectInfo, error) {
	if _, err := l.resolvePath(prefix); err != nil {
		return nil, err
	}
	objects := []ObjectInfo{}
	err := filepath.WalkDir(l.RootDir, func(path string, entry fs.DirEntry, err error) error {
		if os.IsNotExist(err) && path == l.RootDir {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink in object store: %s", path)
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("non-regular object: %s", path)
		}
		rel, err := filepath.Rel(l.RootDir, path)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if !strings.HasPrefix(key, prefix) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		objects = append(objects, ObjectInfo{Key: key, SizeBytes: info.Size(), UpdatedAt: info.ModTime().UTC()})
		return nil
	})
	return objects, err
}

// DeleteObject is idempotent. Symlink components and directories are rejected.
func (l *LocalObjectStore) DeleteObject(key string) error {
	if key == "" || strings.HasPrefix(key, "/") || strings.Contains(key, "\\") || filepath.ToSlash(filepath.Clean(key)) != key {
		return fmt.Errorf("unsafe deletion key %q", key)
	}
	p, err := l.resolvePath(key)
	if err != nil {
		return err
	}
	// Check the root and every component before removing anything.
	current := filepath.Clean(l.RootDir)
	parts := append([]string{""}, strings.Split(filepath.Clean(filepath.FromSlash(key)), string(filepath.Separator))...)
	for _, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink: %s", current)
		}
	}
	info, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("not a regular object: %s", key)
	}
	err = os.Remove(p)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func (g *GCSObjectStore) ListPrefix(prefix string) ([]ObjectInfo, error) {
	objects := []ObjectInfo{}
	token := ""
	seen := map[string]bool{}
	for {
		q := url.Values{"prefix": {g.fullKey(prefix)}}
		if token != "" {
			q.Set("pageToken", token)
		}
		endpoint := fmt.Sprintf("%s/storage/v1/b/%s/o?%s", strings.TrimRight(g.BaseURL, "/"), url.PathEscape(g.Bucket), q.Encode())
		resp, body, err := g.doRequest(http.MethodGet, endpoint, nil, "")
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("GCS LIST failed (%d)", resp.StatusCode)
		}
		var page struct {
			Items []struct {
				Name    string    `json:"name"`
				Size    int64     `json:"size,string"`
				Updated time.Time `json:"updated"`
			} `json:"items"`
			Next string `json:"nextPageToken"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			if !strings.HasPrefix(item.Name, g.fullKey(prefix)) {
				return nil, fmt.Errorf("GCS returned key outside prefix")
			}
			key := item.Name
			if g.Prefix != "" {
				key = strings.TrimPrefix(key, g.Prefix+"/")
			}
			objects = append(objects, ObjectInfo{Key: key, SizeBytes: item.Size, UpdatedAt: item.Updated})
		}
		if page.Next == "" {
			break
		}
		if seen[page.Next] {
			return nil, fmt.Errorf("repeated GCS page token")
		}
		seen[page.Next] = true
		token = page.Next
	}
	sort.Slice(objects, func(i, j int) bool { return objects[i].Key < objects[j].Key })
	return objects, nil
}

func (g *GCSObjectStore) DeleteObject(key string) error {
	endpoint := fmt.Sprintf("%s/storage/v1/b/%s/o/%s", strings.TrimRight(g.BaseURL, "/"), url.PathEscape(g.Bucket), url.PathEscape(g.fullKey(key)))
	resp, _, err := g.doRequest(http.MethodDelete, endpoint, nil, "")
	if err != nil {
		return err
	}
	if resp.StatusCode != 204 && resp.StatusCode != 404 {
		return fmt.Errorf("GCS DELETE failed (%d)", resp.StatusCode)
	}
	return nil
}

func (s *S3ObjectStore) ListPrefix(prefix string) ([]ObjectInfo, error) {
	endpoint, err := s.objectURL("")
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, err
	}
	// ListObjectsV2 operates on the bucket, not the configured object prefix.
	u.Path = strings.TrimSuffix(u.Path, s.fullKey(""))
	u.RawPath = ""
	objects := []ObjectInfo{}
	token := ""
	seen := map[string]bool{}
	for {
		q := url.Values{"list-type": {"2"}, "prefix": {s.fullKey(prefix)}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		u.RawQuery = q.Encode()
		resp, body, err := s.doSigned(http.MethodGet, u.String(), nil, nil)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("S3 LIST failed (%d)", resp.StatusCode)
		}
		var page struct {
			Contents []struct {
				Key          string
				Size         int64
				LastModified time.Time
			}
			IsTruncated           bool
			NextContinuationToken string
		}
		if err := xml.Unmarshal(body, &page); err != nil {
			return nil, err
		}
		for _, item := range page.Contents {
			if !strings.HasPrefix(item.Key, s.fullKey(prefix)) {
				return nil, fmt.Errorf("S3 returned key outside prefix")
			}
			key := item.Key
			if s.Prefix != "" {
				key = strings.TrimPrefix(key, s.Prefix+"/")
			}
			objects = append(objects, ObjectInfo{Key: key, SizeBytes: item.Size, UpdatedAt: item.LastModified})
		}
		if !page.IsTruncated {
			break
		}
		token = page.NextContinuationToken
		if token == "" || seen[token] {
			return nil, fmt.Errorf("invalid S3 continuation token")
		}
		seen[token] = true
	}
	sort.Slice(objects, func(i, j int) bool { return objects[i].Key < objects[j].Key })
	return objects, nil
}

func (s *S3ObjectStore) DeleteObject(key string) error {
	u, err := s.objectURL(key)
	if err != nil {
		return err
	}
	resp, _, err := s.doSigned(http.MethodDelete, u, nil, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode != 204 && resp.StatusCode != 200 && resp.StatusCode != 404 {
		return fmt.Errorf("S3 DELETE failed (%d)", resp.StatusCode)
	}
	return nil
}
