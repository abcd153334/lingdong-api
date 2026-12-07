package upgrader

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func makeArchive(t *testing.T, files map[string]string, evil bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if evil {
		body := "x"
		_ = tw.WriteHeader(&tar.Header{Name: "repo-v1/../../evil", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(body))
	}
	if err := tw.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestExtractTarGzStripsTopDir(t *testing.T) {
	raw := makeArchive(t, map[string]string{
		"repo-v1/VERSION":                     "v2.10.6\n",
		"repo-v1/deploy/scripts/preflight.sh": "#!/bin/sh\n",
	}, false)
	dir := t.TempDir()
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	if err := extractTarGz(gz, dir); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "VERSION")); string(got) != "v2.10.6\n" {
		t.Fatalf("VERSION = %q", string(got))
	}
	if _, err := os.Stat(filepath.Join(dir, "deploy", "scripts", "preflight.sh")); err != nil {
		t.Fatalf("脚本未解压: %v", err)
	}
	if _, err := archiveRoot(dir); err != nil {
		t.Fatalf("archiveRoot: %v", err)
	}
}

func TestDownloadArchive(t *testing.T) {
	raw := makeArchive(t, map[string]string{
		"repo-v2.10.6/VERSION":                     "v2.10.6\n",
		"repo-v2.10.6/deploy/scripts/preflight.sh": "#!/bin/sh\n",
	}, false)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(raw)
	}))
	defer srv.Close()

	root, err := downloadArchive(context.Background(), srv.URL+"/v2.10.6.tar.gz", t.TempDir(), "v2.10.6")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "deploy", "scripts", "preflight.sh")); err != nil {
		t.Fatalf("发布包内容缺失: %v", err)
	}
}

func TestDownloadArchiveRejectsVersionMismatch(t *testing.T) {
	raw := makeArchive(t, map[string]string{"repo-v2.10.6/VERSION": "v2.10.5\n"}, false)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(raw)
	}))
	defer srv.Close()
	if _, err := downloadArchive(context.Background(), srv.URL+"/x.tar.gz", t.TempDir(), "v2.10.6"); err == nil {
		t.Fatal("VERSION 与目标 tag 不一致应被拒绝")
	}
}

func TestExtractTarGzRejectsTraversal(t *testing.T) {
	raw := makeArchive(t, map[string]string{"repo-v1/VERSION": "v2.10.6\n"}, true)
	dir := t.TempDir()
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	if err := extractTarGz(gz, dir); err == nil {
		t.Fatal("路径穿越包应被拒绝")
	}
}
