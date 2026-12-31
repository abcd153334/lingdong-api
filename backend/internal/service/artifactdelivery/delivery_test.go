package artifactdelivery

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func withTestNetwork(t *testing.T) {
	t.Helper()
	oldValidate, oldClient := validateURL, clientFor
	validateURL = func(context.Context, string) error { return nil }
	clientFor = func(timeout time.Duration, _ int) *http.Client {
		return &http.Client{Timeout: timeout}
	}
	t.Cleanup(func() {
		validateURL, clientFor = oldValidate, oldClient
	})
}

var pngBytes = append([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}, bytes.Repeat([]byte{1}, 128)...)

func TestDownloadChunkedUnknownLength(t *testing.T) {
	withTestNetwork(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Accept-Encoding"); got != "identity" {
			t.Errorf("Accept-Encoding = %q，期望 identity", got)
		}
		w.Header().Set("Content-Type", "image/png")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(pngBytes)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	defer srv.Close()

	got, err := Download(context.Background(), Options{Source: srv.URL + "/a.png", Kind: KindImage})
	if err != nil {
		t.Fatalf("未知长度下载应成功: %v", err)
	}
	defer got.Cleanup()
	if got.Size != int64(len(pngBytes)) || got.Mime != "image/png" {
		t.Fatalf("结果不符: size=%d mime=%q", got.Size, got.Mime)
	}
	if got.Sha256 == "" {
		t.Fatal("应计算 sha256")
	}
	info, statErr := os.Stat(got.TempPath)
	if statErr != nil || info.Size() != got.Size {
		t.Fatalf("临时文件应存在且长度一致: %v", statErr)
	}
	got.Cleanup()
	if _, statErr := os.Stat(got.TempPath); !os.IsNotExist(statErr) {
		t.Fatal("Cleanup 后临时文件应删除")
	}
}

func TestDownloadFollowsRedirect(t *testing.T) {
	withTestNetwork(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/final", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer srv.Close()

	got, err := Download(context.Background(), Options{Source: srv.URL + "/start", Kind: KindImage})
	if err != nil {
		t.Fatalf("302 后应成功: %v", err)
	}
	defer got.Cleanup()
	if got.Size != int64(len(pngBytes)) {
		t.Fatalf("重定向后内容不完整: %d", got.Size)
	}
}

func TestDownloadGzip(t *testing.T) {
	withTestNetwork(t)
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(pngBytes)
	_ = zw.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(buf.Bytes())
	}))
	defer srv.Close()

	got, err := Download(context.Background(), Options{Source: srv.URL + "/a.png", Kind: KindImage})
	if err != nil {
		t.Fatalf("gzip 下载应成功: %v", err)
	}
	defer got.Cleanup()
	if got.Size != int64(len(pngBytes)) {
		t.Fatalf("应按解压后字节计数: got=%d want=%d", got.Size, len(pngBytes))
	}
}

func TestDownloadDataURL(t *testing.T) {
	raw := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
	got, err := Download(context.Background(), Options{Source: raw, Kind: KindImage})
	if err != nil {
		t.Fatalf("data URL 应成功: %v", err)
	}
	defer got.Cleanup()
	if got.Size != int64(len(pngBytes)) || got.Mime != "image/png" {
		t.Fatalf("data URL 结果不符: %+v", got)
	}
}

func TestDownloadRejectsErrorPageAndMimeMismatch(t *testing.T) {
	withTestNetwork(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<html>error</html>"))
	}))
	defer srv.Close()

	_, err := Download(context.Background(), Options{Source: srv.URL + "/a", Kind: KindImage})
	if KindOf(err) != SourcePermanent || ReasonOf(err) != "error_page" {
		t.Fatalf("HTML 错误页应永久失败 error_page: %v", err)
	}
}

func TestDownloadClassifiesHTTPStatus(t *testing.T) {
	withTestNetwork(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/404":
			http.NotFound(w, r)
		case "/503":
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()

	_, err := Download(context.Background(), Options{Source: srv.URL + "/404", Kind: KindImage})
	if KindOf(err) != SourcePermanent {
		t.Fatalf("404 应为 SourcePermanent: %v", err)
	}
	_, err = Download(context.Background(), Options{Source: srv.URL + "/503", Kind: KindImage})
	if KindOf(err) != SourceTransient || !IsRetryable(err) {
		t.Fatalf("503 应为 SourceTransient/可重试: %v", err)
	}
}

func TestDownloadRejectsOversize(t *testing.T) {
	withTestNetwork(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(bytes.Repeat([]byte{1}, 2048))
	}))
	defer srv.Close()

	_, err := Download(context.Background(), Options{Source: srv.URL + "/big", Kind: KindImage, MaxBytes: 1024})
	if KindOf(err) != SourcePermanent || ReasonOf(err) != "too_large" {
		t.Fatalf("超限应永久失败 too_large: %v", err)
	}
}

func TestDownloadMimeMismatch(t *testing.T) {
	withTestNetwork(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte("not-an-image"))
	}))
	defer srv.Close()

	_, err := Download(context.Background(), Options{Source: srv.URL + "/a", Kind: KindImage})
	if KindOf(err) != SourcePermanent || ReasonOf(err) != "mime_mismatch" {
		t.Fatalf("跨模态应永久失败 mime_mismatch: %v", err)
	}
}
