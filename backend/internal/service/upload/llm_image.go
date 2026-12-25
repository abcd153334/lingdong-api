package upload

import (
	"bytes"
	"context"
	"fmt"
	"image/jpeg"
	"strings"

	"github.com/disintegration/imaging"
)

// 与桌面 prepareLlmImage 同口径：最长边 2048、目标 ≤1MiB、JPEG q85。
const (
	llmImageMaxEdge     = 2048
	llmImageTargetBytes = 1 << 20
	llmImageJPEGQuality = 85
)

// NormalizeLLMImage 把送入多模态对话的图像字节归一化，是服务端 LLM 图片像素解码的唯一入口。
//
// 与上传压缩共用同一套像素闸（maxCompressPixels）与全局并发闸（compressSem）：
//   - 非图片或读不出图头：原样返回，不让归一化成为请求失败的前提；
//   - 像素超过上限（>16MP）：直接返回错误而非整图解码或回传超大原图（原图 base64 叠加同样撑内存）；
//   - 小图（最长边 ≤2048 且 ≤1MiB）：免像素解码直接返回原字节；
//   - 大图：在信号量内解码（带 EXIF 方向纠正），缩放后压白底转 JPEG q85；解码/编码异常回退原字节。
func NormalizeLLMImage(ctx context.Context, data []byte, mime string) ([]byte, string, error) {
	trimmed := strings.TrimSpace(mime)
	if !strings.HasPrefix(strings.ToLower(trimmed), "image/") {
		return data, mime, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	ext := ""
	if base := strings.ToLower(strings.TrimSpace(strings.Split(trimmed, ";")[0])); base == "image/webp" {
		ext = "webp"
	}
	cfg, err := decodeConfig(data, ext)
	if err != nil {
		return data, mime, nil
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return data, mime, nil
	}
	if int64(cfg.Width) > maxCompressPixels/int64(cfg.Height) {
		return nil, "", fmt.Errorf("图片分辨率过大（%d×%d，超过 %d 万像素上限），请先压缩图片后再发送",
			cfg.Width, cfg.Height, maxCompressPixels/10_000)
	}
	longest := max(cfg.Width, cfg.Height)
	if longest <= llmImageMaxEdge && len(data) <= llmImageTargetBytes {
		return data, mime, nil
	}

	select {
	case compressSem <- struct{}{}:
		defer func() { <-compressSem }()
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}

	img, err := decodeImage(data, ext)
	if err != nil {
		return data, mime, nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if longest = max(w, h); longest > llmImageMaxEdge {
		scale := float64(llmImageMaxEdge) / float64(longest)
		w = max(1, int(float64(w)*scale))
		h = max(1, int(float64(h)*scale))
		img = imaging.Resize(img, w, h, imaging.Lanczos)
	}
	img = flattenOnWhite(img)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: llmImageJPEGQuality}); err != nil || buf.Len() == 0 {
		return data, mime, nil
	}
	return buf.Bytes(), "image/jpeg", nil
}
