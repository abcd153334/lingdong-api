package upgrader

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"lingdong-api/internal/service/releaseupdate"
)

func TestParseImageList(t *testing.T) {
	list := parseImageList("backend|ghcr.io/a/backend:v2.0.0\nplugin-runner|lingdong-plugin-runner:v2.0.0\n# comment\n\n")
	if len(list) != 2 {
		t.Fatalf("镜像数量不符: %+v", list)
	}
	if list[0].Service != "backend" || list[0].Repo != "ghcr.io/a/backend" || list[0].Tag != "v2.0.0" {
		t.Fatalf("解析结果不符: %+v", list[0])
	}
	if list[1].Tag != "v2.0.0" {
		t.Fatalf("tag 解析不符: %+v", list[1])
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPullImageStreamProgress(t *testing.T) {
	body := strings.Join([]string{
		`{"id":"l1","status":"Downloading","progressDetail":{"current":50,"total":100}}`,
		`{"id":"l2","status":"Downloading","progressDetail":{"current":50,"total":100}}`,
		`{"id":"l1","status":"Downloading","progressDetail":{"current":100,"total":100}}`,
		`{"id":"l2","status":"Downloading","progressDetail":{"current":100,"total":100}}`,
		`{"status":"Digest: sha256:abc"}`,
	}, "\n") + "\n"
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if !strings.Contains(r.URL.Query().Get("fromImage"), "repo") {
			t.Fatalf("fromImage 不对: %s", r.URL.String())
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     make(http.Header),
		}, nil
	})}
	var events []int16
	err := pullImageStream(context.Background(), client, imageRef{
		Service: "backend", Ref: "repo:v1", Repo: "repo", Tag: "v1",
	}, releaseupdate.ProgPullStart, releaseupdate.ProgPullDone, func(raw int16, msg string) {
		if len(events) > 0 && raw < events[len(events)-1] {
			t.Fatalf("进度回退: %v -> %d", events, raw)
		}
		events = append(events, raw)
	})
	if err != nil {
		t.Fatalf("拉取失败: %v", err)
	}
	if len(events) == 0 || events[len(events)-1] != releaseupdate.ProgPullDone {
		t.Fatalf("最终进度应为 ProgPullDone: %v", events)
	}
}

func TestPullImageStreamError(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"error":"denied"}` + "\n")),
			Header:     make(http.Header),
		}, nil
	})}
	err := pullImageStream(context.Background(), client, imageRef{Service: "backend", Repo: "repo", Tag: "v1", Ref: "repo:v1"}, 25, 55, nil)
	if err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("应返回拉取错误: %v", err)
	}
}

func TestArchiveDownloadReportsProgress(t *testing.T) {
	raw := makeArchive(t, map[string]string{"repo-v2.10.6/VERSION": "v2.10.6\n"}, false)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
		_, _ = w.Write(raw)
	}))
	defer srv.Close()
	var events []int16
	ctx := withProgressReporter(context.Background(), func(p int16, step, msg string) {
		if step != releaseupdate.StepFetchArchive {
			t.Errorf("step = %q", step)
		}
		events = append(events, p)
	})
	if _, err := downloadArchive(ctx, srv.URL+"/v2.10.6.tar.gz", t.TempDir(), "v2.10.6"); err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 || events[len(events)-1] != releaseupdate.ProgArchiveDone {
		t.Fatalf("最终下载进度应为 ProgArchiveDone: %v", events)
	}
	for i := 1; i < len(events); i++ {
		if events[i] < events[i-1] {
			t.Fatalf("下载进度回退: %v", events)
		}
	}
}

func TestProgressWriterStopFlushesLatest(t *testing.T) {
	var got progressEvent
	w := newProgressWriter(func(_ context.Context, ev progressEvent) { got = ev })
	w.Report(25, releaseupdate.StepPullImages, "a")
	w.Report(40, releaseupdate.StepPullImages, "b")
	w.Report(30, releaseupdate.StepPullImages, "lower-ignored")
	w.Stop()
	if got.raw != 40 || got.message != "b" {
		t.Fatalf("应刷出最新且忽略回退进度: %+v", got)
	}
}

func TestCleanupFiles(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{".update/v1", ".update/v2", ".update/backup-v1"} {
		if err := os.MkdirAll(filepath.Join(dir, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(dir, ".release.staged"), []byte("version=v2\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, ".release.rollback-9"), []byte("x"), 0o644)
	a := &agentPlatform{p: &Params{DeployDir: dir}}

	a.cleanupFiles(true)
	if _, err := os.Stat(filepath.Join(dir, ".update", "v2")); err != nil {
		t.Fatal("staged 目录应保留")
	}
	if _, err := os.Stat(filepath.Join(dir, ".update", "v1")); !os.IsNotExist(err) {
		t.Fatal("旧 tag 目录应清理")
	}
	if _, err := os.Stat(filepath.Join(dir, ".update", "backup-v1")); err != nil {
		t.Fatal("兜底清理应保留失败/回滚备份")
	}
	if _, err := os.Stat(filepath.Join(dir, ".release.rollback-9")); err != nil {
		t.Fatal("兜底清理应保留 rollback 现场")
	}

	a.cleanupFiles(false)
	if _, err := os.Stat(filepath.Join(dir, ".update", "backup-v1")); !os.IsNotExist(err) {
		t.Fatal("成功清理应删除 backup")
	}
	if _, err := os.Stat(filepath.Join(dir, ".release.rollback-9")); !os.IsNotExist(err) {
		t.Fatal("成功清理应删除 rollback 文件")
	}
}
