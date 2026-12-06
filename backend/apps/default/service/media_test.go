package service

import (
	"bytes"
	"testing"
)

func TestDetectMedia(t *testing.T) {
	png := append([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}, bytes.Repeat([]byte{0}, 8)...)
	if kind, mime, ext, ok := detectMedia(png); !ok || kind != "image" || mime != "image/png" || ext != "png" {
		t.Fatalf("PNG 识别失败: %s %s %s %v", kind, mime, ext, ok)
	}
	mp4 := append([]byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}, bytes.Repeat([]byte{0}, 8)...)
	if kind, mime, _, ok := detectMedia(mp4); !ok || kind != "video" || mime != "video/mp4" {
		t.Fatalf("MP4 识别失败: %s %s %v", kind, mime, ok)
	}
	if _, _, _, ok := detectMedia([]byte("hello world")); ok {
		t.Fatal("普通文本不应被识别为媒资")
	}
}
