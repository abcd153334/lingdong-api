package storage

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/aliyun/aliyun-oss-go-sdk/oss"
)

// TestOSSOpenRangeSendsSingleBytesPrefix 锁死 OSS 出站 Range 头的形态。
//
// 事故背景：调用方传入 "bytes=0-1023"，而 SDK 的 oss.NormalizedRange 会**自行**
// 再拼一次 "bytes="，出站变成 "bytes=bytes=0-1023"。OSS 忽略该头返回整段，
// 服务端按声明的区间长度截断，结果是 206 + 0 字节 —— mp4 的 moov 在文件尾部时，
// 播放器永远取不到元数据，视频必然加载失败（桌面端回落封面、管理台黑屏）。
func TestOSSOpenRangeSendsSingleBytesPrefix(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Header.Get("Range"))
		mu.Unlock()
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Length", "4")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("abcd"))
	}))
	defer srv.Close()

	client, err := oss.New(srv.URL, "ak", "sk")
	if err != nil {
		t.Fatalf("初始化 OSS client 失败: %v", err)
	}
	bucket, err := client.Bucket("test")
	if err != nil {
		t.Fatalf("取 bucket 失败: %v", err)
	}
	s := &ossStore{name: "oss", bucket: bucket}

	cases := []struct {
		name   string
		offset int64
		length int64
		want   string
	}{
		{"有界区间", 0, 4, "bytes=0-3"},
		{"到结尾", 100, 0, "bytes=100-"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rc, err := s.OpenRange(context.Background(), "k", c.offset, c.length)
			if err != nil {
				t.Fatalf("OpenRange 失败: %v", err)
			}
			body, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				t.Fatalf("读取失败: %v", err)
			}
			if string(body) != "abcd" {
				t.Fatalf("内容 = %q，期望 abcd", body)
			}
		})
	}

	mu.Lock()
	defer mu.Unlock()
	if len(got) != len(cases) {
		t.Fatalf("出站请求数 = %d，期望 %d（收到 %v）", len(got), len(cases), got)
	}
	for i, c := range cases {
		if got[i] != c.want {
			t.Fatalf("%s 的出站 Range = %q，期望 %q", c.name, got[i], c.want)
		}
		if strings.Count(got[i], "bytes=") != 1 {
			t.Fatalf("%s 的 Range 头重复了 bytes= 前缀: %q", c.name, got[i])
		}
	}
}
