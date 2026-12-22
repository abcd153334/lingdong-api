package docparse

import (
	"archive/zip"
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func zipBytes(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestExtractFormats(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"a.txt", []byte("hello world"), "hello world"},
		{"a.md", []byte("# 标题\n正文"), "标题"},
		{"a.rtf", []byte(`{\rtf1\ansi {\fonttbl\f0 Arial;} \u20320?\u22909?}`), "你好"},
		{"a.docx", zipBytes(t, map[string]string{
			"word/document.xml": `<w:document><w:body><w:p><w:r><w:t>合同</w:t></w:r><w:r><w:t>正文</w:t></w:r></w:p></w:body></w:document>`,
		}), "合同正文"},
		{"a.xlsx", zipBytes(t, map[string]string{
			"xl/sharedStrings.xml":   `<sst><si><t>姓名</t></si><si><t>张三</t></si></sst>`,
			"xl/worksheets/sheet1.xml": `<worksheet><sheetData><row><c t="s"><v>0</v></c><c t="s"><v>1</v></c></row></sheetData></worksheet>`,
		}), "姓名\t张三"},
		{"a.pptx", zipBytes(t, map[string]string{
			"ppt/slides/slide1.xml": `<p:sld><p:cSld><a:p><a:r><a:t>开场</a:t></a:r></a:p></p:cSld></p:sld>`,
		}), "开场"},
		{"a.odt", zipBytes(t, map[string]string{
			"content.xml": `<office:document-content><text:p>段落一</text:p></office:document-content>`,
		}), "段落一"},
		{"a.pdf", []byte("%PDF-1.4\n1 0 obj\n<< /Type /Page /Contents 2 0 R >>\nendobj\n2 0 obj\n<< /Length 30 >>\nstream\nBT (Hello PDF) Tj ET\nendstream\nendobj\n%%EOF"), "Hello PDF"},
	}
	for _, tc := range cases {
		got, _, err := Extract(tc.name, tc.data, 1000)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !strings.Contains(got, tc.want) {
			t.Fatalf("%s: got %q want contains %q", tc.name, got, tc.want)
		}
	}
}

func TestExtractRejectsUnsupportedAndLimits(t *testing.T) {
	for _, name := range []string{"a.xlsb", "a.doc", "a.xls", "a.ppt"} {
		if _, _, err := Extract(name, []byte("x"), 100); err == nil {
			t.Fatalf("%s should be rejected", name)
		}
	}
	long := strings.Repeat("中", 20)
	got, truncated, err := Extract("a.txt", []byte(long), 10)
	if err != nil || !truncated || !strings.HasSuffix(got, TruncatedSuffix) {
		t.Fatalf("truncate failed: %q %v %v", got, truncated, err)
	}
	if got, _, err := Extract("a.txt", bytes.Repeat([]byte("a"), MaxDocumentBytes+1), 100); err == nil {
		t.Fatalf("oversized should be rejected: %q", got)
	}
}

func TestExtractZipLimitsAndBadPDF(t *testing.T) {
	if _, _, err := Extract("a.docx", []byte("not zip"), 100); err == nil {
		t.Fatal("bad docx should fail")
	}
	// 超过 200 页的 PDF 拒绝。
	var sb strings.Builder
	sb.WriteString("%PDF-1.4\n")
	for i := 0; i < MaxPDFPages+1; i++ {
		sb.WriteString(fmt.Sprintf("%d 0 obj << /Type /Page >> endobj\n", i))
	}
	if _, _, err := Extract("big.pdf", []byte(sb.String()), 100); err == nil {
		t.Fatal("too many pages should fail")
	}
}