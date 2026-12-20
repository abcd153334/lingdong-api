package canvasmedia

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/pkg/mediaurl"
)

// withMediaKey 装配确定的签名密钥（不依赖开发机 .env）。
func withMediaKey(t *testing.T) {
	t.Helper()
	t.Setenv("APP_ENCRYPTION_KEY", "unit-test-secret")
	conf.Load()
}

// StoreAtReader 只需要在入库前拒绝超限与非法路径，不依赖数据库。
func TestStoreAtReaderRejectsOversizeAndInvalidPath(t *testing.T) {
	if _, _, err := StoreAtReader(context.Background(), nil, 1, "p1", "assets/a.mp4", "video/mp4",
		MaxArtifactBytes+1, strings.NewReader("")); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("超传输上限应返回 ErrTooLarge，得到 %v", err)
	}
	if _, _, err := StoreAtReader(context.Background(), nil, 1, "p1", "../escape.mp4", "video/mp4",
		1, strings.NewReader("x")); err == nil {
		t.Fatal("越界路径必须被拒绝")
	}
}

func TestUnwrapPlatformMediaURL(t *testing.T) {
	withMediaKey(t)
	upstream := "https://cdn.example.com/a/b.png?x=1&y=2"
	tok, err := mediaurl.Sign(upstream, time.Hour)
	if err != nil {
		t.Fatalf("签名失败：%v", err)
	}
	got, ok := unwrapPlatformMediaURL("http://127.0.0.1:8080" + mediaurl.PathPrefix + tok)
	if !ok || got != upstream {
		t.Fatalf("能力 URL 应还原为上游直链，实际 ok=%v got=%q", ok, got)
	}
	if _, ok := unwrapPlatformMediaURL("https://cdn.example.com/a.png"); ok {
		t.Fatal("普通上游地址不应被当成能力 URL")
	}
	if _, ok := unwrapPlatformMediaURL("http://127.0.0.1:8080" + mediaurl.PathPrefix + "forged.token"); ok {
		t.Fatal("验签失败的 token 不得还原")
	}
}

// 上游把内联图片塞进 url 字段（data: URL）时没有可下载的地址，必须解码入库。
func TestDecodeDataURL(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a}
	link := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	data, mime, err := decodeDataURL(link)
	if err != nil || mime != "image/png" || string(data) != string(png) {
		t.Fatalf("base64 data URL 解析错误：mime=%q err=%v", mime, err)
	}
	// 上游常给无填充 base64。
	raw, mime, err := decodeDataURL("data:image/webp;base64," + base64.RawStdEncoding.EncodeToString(png))
	if err != nil || mime != "image/webp" || string(raw) != string(png) {
		t.Fatalf("无填充 base64 应可解析：mime=%q err=%v", mime, err)
	}
	text, mime, err := decodeDataURL("data:text/plain,a%20b")
	if err != nil || mime != "text/plain" || string(text) != "a b" {
		t.Fatalf("非 base64 data URL 解析错误：mime=%q data=%q err=%v", mime, text, err)
	}
	if _, _, err := decodeDataURL("data:image/png;base64"); err == nil {
		t.Fatal("缺少数据段应报错")
	}
}

// 日志与 lastError 只允许出现主机名：query/路径可能带签名凭据。
func TestHostOf(t *testing.T) {
	if got := hostOf("https://user:pass@cdn.example.com/a.png?sig=1"); got != "cdn.example.com" {
		t.Fatalf("应只取主机名，实际 %q", got)
	}
	if got := hostOf("不是地址"); got != "未知主机" {
		t.Fatalf("非法地址应回落未知主机，实际 %q", got)
	}
}

// 非能力 URL 的回环地址必须被拒，且错误里带主机名（排障线索），不带凭据。
func TestMaterializeURLRejectsPrivateHost(t *testing.T) {
	withMediaKey(t)
	_, err := MaterializeTaskURL(context.Background(), nil, 1, "p1", "t1", "assets/generated", 0, "",
		"http://127.0.0.1:8080/v1/media/forged.token?sig=secret")
	if err == nil {
		t.Fatal("回环地址必须被拒绝")
	}
	if !strings.Contains(err.Error(), "127.0.0.1") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("错误应含主机名且不含 query：%v", err)
	}
}
