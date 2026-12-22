package uploadcfg

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
)

// LLM 附件策略由 uploadcfg 唯一派生：后缀集合与单文件上限全部来自 system_config.uploads，
// 这里只做「LLM wire 能表达哪些格式」的投影，不再定义第二份大小配置。
const (
	llmMaxAttachments         = 10
	llmDocumentExtractMaxRune = 100_000
)

type LLMKindPolicy struct {
	Extensions []string `json:"extensions"`
	MaxBytes   int64    `json:"maxBytes,omitempty"`
}

type LLMPolicySpec struct {
	Version          string                   `json:"version"`
	Enabled          bool                     `json:"enabled"`
	MaxAttachments   int                      `json:"maxAttachments"`
	DocumentMaxChars int                      `json:"documentMaxChars"`
	Kinds            map[string]LLMKindPolicy `json:"kinds"`
	// Formats 是「后缀 → wire format」：wav/mp3/mp4/webm 由服务端确定，客户端不自行推导。
	Formats map[string]string `json:"formats"`
}

type llmExtSpec struct {
	kind   string
	mime   string
	format string
}

// llmExtSpecs 是 LLM 协议可表达格式的封闭表；是否允许上传仍由 uploads.types 决定。
var llmExtSpecs = map[string]llmExtSpec{
	"png":  {KindImage, "image/png", "png"},
	"jpg":  {KindImage, "image/jpeg", "jpg"},
	"jpeg": {KindImage, "image/jpeg", "jpeg"},
	"webp": {KindImage, "image/webp", "webp"},

	"wav": {KindAudio, "audio/wav", "wav"},
	"mp3": {KindAudio, "audio/mpeg", "mp3"},

	"mp4":  {KindVideo, "video/mp4", "mp4"},
	"webm": {KindVideo, "video/webm", "webm"},

	"pdf":      {KindDocument, "application/pdf", ""},
	"docx":     {KindDocument, "application/vnd.openxmlformats-officedocument.wordprocessingml.document", ""},
	"docm":     {KindDocument, "application/vnd.ms-word.document.macroenabled.12", ""},
	"xlsx":     {KindDocument, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", ""},
	"xlsm":     {KindDocument, "application/vnd.ms-excel.sheet.macroenabled.12", ""},
	"pptx":     {KindDocument, "application/vnd.openxmlformats-officedocument.presentationml.presentation", ""},
	"pptm":     {KindDocument, "application/vnd.ms-powerpoint.presentation.macroenabled.12", ""},
	"ppsx":     {KindDocument, "application/vnd.openxmlformats-officedocument.presentationml.slideshow", ""},
	"ppsm":     {KindDocument, "application/vnd.ms-powerpoint.slideshow.macroenabled.12", ""},
	"odt":      {KindDocument, "application/vnd.oasis.opendocument.text", ""},
	"ods":      {KindDocument, "application/vnd.oasis.opendocument.spreadsheet", ""},
	"odp":      {KindDocument, "application/vnd.oasis.opendocument.presentation", ""},
	"epub":     {KindDocument, "application/epub+zip", ""},
	"rtf":      {KindDocument, "application/rtf", ""},
	"csv":      {KindDocument, "text/csv", ""},
	"tsv":      {KindDocument, "text/tab-separated-values", ""},
	"txt":      {KindDocument, "text/plain", ""},
	"md":       {KindDocument, "text/markdown", ""},
	"markdown": {KindDocument, "text/markdown", ""},
}

// LLMPolicy 从当前 uploads 配置派生 LLM 可发送的附件策略。
func LLMPolicy() LLMPolicySpec { return llmPolicyFrom(Current()) }

func llmPolicyFrom(s Settings) LLMPolicySpec {
	p := LLMPolicySpec{
		Enabled:          s.Enabled,
		MaxAttachments:   llmMaxAttachments,
		DocumentMaxChars: llmDocumentExtractMaxRune,
		Kinds:            make(map[string]LLMKindPolicy),
		Formats:          make(map[string]string),
	}
	extsByKind := map[string][]string{}
	for ext, spec := range llmExtSpecs {
		kind, ok := s.TypeOf(ext)
		if !ok || kind != spec.kind {
			continue
		}
		extsByKind[spec.kind] = append(extsByKind[spec.kind], ext)
		if spec.format != "" {
			p.Formats[ext] = spec.format
		}
	}
	for _, kind := range []string{KindImage, KindAudio, KindVideo, KindDocument} {
		exts := extsByKind[kind]
		sort.Strings(exts)
		if len(exts) == 0 {
			continue
		}
		// 同一类别上限一致（uploadcfg 的唯一分类维度就是 kind）。
		limitMB := s.LimitMBOfKind(kind)
		p.Kinds[kind] = LLMKindPolicy{Extensions: exts, MaxBytes: limitMB << 20}
	}
	p.Version = llmPolicyVersion(p)
	return p
}

func llmPolicyVersion(p LLMPolicySpec) string {
	p.Version = ""
	raw, _ := json.Marshal(p)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

// LLMExtInfo 返回某后缀在当前策略下的类别、MIME 与 wire format。
func (p LLMPolicySpec) LLMExtInfo(ext string) (kind, mime, format string, ok bool) {
	ext = NormalizeExt(ext)
	spec, exists := llmExtSpecs[ext]
	if !exists {
		return "", "", "", false
	}
	k, has := p.Kinds[spec.kind]
	if !has {
		return "", "", "", false
	}
	for _, e := range k.Extensions {
		if e == ext {
			return spec.kind, spec.mime, spec.format, true
		}
	}
	return "", "", "", false
}

// LLMKindOfFile 从文件名推导 LLM 附件信息。
func (p LLMPolicySpec) LLMKindOfFile(filename string) (kind, mime, format string, ok bool) {
	return p.LLMExtInfo(strings.TrimPrefix(filepath.Ext(filename), "."))
}

// LLMMaxBytesOfKind 返回当前策略下某类别的单文件上限；不存在返回 0。
func (p LLMPolicySpec) LLMMaxBytesOfKind(kind string) int64 {
	return p.Kinds[kind].MaxBytes
}
