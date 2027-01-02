package upload

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"strings"

	"github.com/disintegration/imaging"
)

// 预览变体契约（与桌面客户端 shared/media/preview-image.ts 对应；policy 版本各自独立）。
const (
	PreviewPolicyVersion  = 1
	maxPreviewSourceBytes = 32 << 20
)

var previewVariantMaxEdge = map[string]int{
	"thumb": 160,
	"card":  640,
	"cover": 1280,
}

// ParsePreviewVariant 解析 query variant：空表示原图请求；未知值由调用方返回 400。
func ParsePreviewVariant(raw string) (variant string, present bool, ok bool) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return "", false, true
	}
	if _, exists := previewVariantMaxEdge[v]; !exists {
		return "", true, false
	}
	return v, true, true
}

// PreviewETag 变体 ETag：源内容身份 + variant + policy；不需要读对象即可计算。
func PreviewETag(sourceIdentity, variant string) string {
	return `"` + sourceIdentity + ":" + variant + ":p" + itoa(PreviewPolicyVersion) + `"`
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// PreviewMIMEForVariant 返回变体响应 MIME；passthrough 时调用方使用源 MIME。
func PreviewMIMEForVariant(sourceContentType string, opaque bool) string {
	if opaque {
		return "image/jpeg"
	}
	if strings.HasPrefix(strings.ToLower(sourceContentType), "image/png") {
		return "image/png"
	}
	return "image/png"
}

func previewExt(contentType string) string {
	base := strings.ToLower(strings.Split(contentType, ";")[0])
	switch strings.TrimSpace(base) {
	case "image/jpeg", "image/jpg":
		return "jpeg"
	case "image/png":
		return "png"
	case "image/webp":
		return "webp"
	case "image/gif":
		return "gif"
	default:
		return ""
	}
}

// RenderPreviewVariant 纯 Go 派生预览图；不放大；解码失败/不支持/超限返回 passthrough=true（调用方回原字节）。
func RenderPreviewVariant(raw []byte, contentType, variant string) (out []byte, outMIME string, passthrough bool, err error) {
	maxEdge, ok := previewVariantMaxEdge[variant]
	if !ok {
		return nil, "", false, errors.New("unknown preview variant")
	}
	if len(raw) == 0 || len(raw) > maxPreviewSourceBytes {
		return nil, "", true, nil
	}
	ext := previewExt(contentType)
	if ext == "" {
		return nil, "", true, nil
	}
	// 全局并发闸：拿不到就原样返回，不为预览排队拖死请求。
	select {
	case compressSem <- struct{}{}:
		defer func() { <-compressSem }()
	default:
		return nil, "", true, nil
	}
	cfg, cfgErr := decodeConfig(raw, ext)
	if cfgErr != nil {
		return nil, "", true, nil
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxCompressPixels {
		return nil, "", true, nil
	}
	if cfg.Width <= maxEdge && cfg.Height <= maxEdge {
		return nil, "", true, nil
	}
	img, decErr := decodeImage(raw, ext)
	if decErr != nil {
		return nil, "", true, nil
	}
	sized := imaging.Fit(img, maxEdge, maxEdge, imaging.Lanczos)
	opaque := previewImageOpaque(sized)
	var buf bytes.Buffer
	if opaque {
		if encErr := jpeg.Encode(&buf, flattenOnWhite(sized), &jpeg.Options{Quality: 82}); encErr != nil {
			return nil, "", true, nil
		}
		outMIME = "image/jpeg"
	} else {
		enc := &png.Encoder{CompressionLevel: png.DefaultCompression}
		if encErr := enc.Encode(&buf, sized); encErr != nil {
			return nil, "", true, nil
		}
		outMIME = "image/png"
	}
	if buf.Len() == 0 || buf.Len() >= len(raw) {
		return nil, "", true, nil
	}
	return buf.Bytes(), outMIME, false, nil
}

func previewImageOpaque(img image.Image) bool {
	if op, ok := img.(interface{ Opaque() bool }); ok {
		return op.Opaque()
	}
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			_, _, _, a := color.NRGBAModel.Convert(img.At(x, y)).RGBA()
			if a != 0xffff {
				return false
			}
		}
	}
	return true
}

// WritePreviewHeaders 统一写入协商头（200/304/HEAD 都写）。
func WritePreviewHeaders(h http.Header, variant string) {
	if variant == "" {
		return
	}
	h.Set("X-Preview-Variant", variant)
	h.Set("X-Preview-Policy", itoa(PreviewPolicyVersion))
}
