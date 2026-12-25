package upload

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"strings"
	"sync"
	"testing"
)

func solidPNG(t *testing.T, w, h int, opaque bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	if opaque {
		for i := range img.Pix {
			img.Pix[i] = 255
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("编码测试 PNG 失败: %v", err)
	}
	return buf.Bytes()
}

func TestNormalizeLLMImageSmallPassthrough(t *testing.T) {
	raw := solidPNG(t, 64, 48, true)
	out, mime, err := NormalizeLLMImage(context.Background(), raw, "image/png")
	if err != nil {
		t.Fatalf("小图不应报错: %v", err)
	}
	if mime != "image/png" || !bytes.Equal(out, raw) {
		t.Fatalf("小图必须字节级原样返回（免像素解码）：mime=%q len=%d/%d", mime, len(out), len(raw))
	}
}

func TestNormalizeLLMImageNonImageAndCorruptPassthrough(t *testing.T) {
	text := []byte("hello")
	out, mime, err := NormalizeLLMImage(context.Background(), text, "text/plain")
	if err != nil || mime != "text/plain" || !bytes.Equal(out, text) {
		t.Fatalf("非图片应原样返回: err=%v mime=%q", err, mime)
	}
	bad := []byte("not a real png payload")
	out, mime, err = NormalizeLLMImage(context.Background(), bad, "image/png")
	if err != nil || mime != "image/png" || !bytes.Equal(out, bad) {
		t.Fatalf("损坏图头应原样回退: err=%v mime=%q", err, mime)
	}
}

func TestNormalizeLLMImagePixelGate(t *testing.T) {
	// 18MP 纯色 PNG 本身只有几十 KB，但完整解码需 ~72MB 位图。
	raw := solidPNG(t, 4500, 4000, false)
	out, _, err := NormalizeLLMImage(context.Background(), raw, "image/png")
	if err == nil || !strings.Contains(err.Error(), "超过") {
		t.Fatalf("超像素图应返回明确的像素上限错误，实际 err=%v", err)
	}
	if out != nil {
		t.Fatal("超像素图报错时不应返回原图字节（避免超大原图 base64 二次放大）")
	}
}

func TestNormalizeLLMImageTransparentFlattenedOnWhite(t *testing.T) {
	// 全透明宽图：原透明像素 RGB=0，不压白底转 JPEG 会变成纯黑底。
	raw := solidPNG(t, 3000, 100, false)
	out, mime, err := NormalizeLLMImage(context.Background(), raw, "image/png")
	if err != nil {
		t.Fatalf("缩放不应报错: %v", err)
	}
	if mime != "image/jpeg" {
		t.Fatalf("重编码后应为 image/jpeg，实际 %q", mime)
	}
	img, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("输出 JPEG 解码失败: %v", err)
	}
	b := img.Bounds()
	if b.Dx() != llmImageMaxEdge {
		t.Fatalf("缩放后最长边应为 %d，实际 %d", llmImageMaxEdge, b.Dx())
	}
	r, g, bl, _ := img.At(b.Dx()/2, b.Dy()/2).RGBA()
	if r>>8 < 245 || g>>8 < 245 || bl>>8 < 245 {
		t.Fatalf("透明区域应压成白底（RGB≈255），实际 (%d,%d,%d)", r>>8, g>>8, bl>>8)
	}
}

func TestNormalizeLLMImageConcurrentAndCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := NormalizeLLMImage(ctx, solidPNG(t, 3000, 10, false), "image/png"); !errors.Is(err, context.Canceled) {
		t.Fatalf("已取消的 ctx 应返回 context.Canceled，实际 %v", err)
	}

	raw := solidPNG(t, 2600, 1200, true)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, mime, err := NormalizeLLMImage(context.Background(), raw, "image/png")
			if err != nil {
				errs <- err
				return
			}
			if mime != "image/jpeg" {
				errs <- errors.New("并发输出 MIME 应为 image/jpeg: " + mime)
				return
			}
			img, derr := jpeg.Decode(bytes.NewReader(out))
			if derr != nil || img.Bounds().Dx() != llmImageMaxEdge {
				errs <- errors.New("并发输出尺寸异常")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if n := len(compressSem); n != 0 {
		t.Fatalf("并发结束后信号量槽位必须全部归还，残留 %d", n)
	}
}
