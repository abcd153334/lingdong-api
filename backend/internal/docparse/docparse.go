package docparse

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"unicode/utf8"
)

const (
	MaxDocumentBytes = 12 << 20
	MaxDocumentChars = 100_000
	MaxZipEntries    = 512
	MaxZipEntryBytes = 16 << 20
	MaxZipTotalBytes = 64 << 20
	MaxPDFPages      = 200
	TruncatedSuffix  = "\n\n[内容已截断]"
)

var supportedExt = map[string]bool{
	".pdf": true, ".docx": true, ".docm": true, ".xlsx": true, ".xlsm": true,
	".pptx": true, ".pptm": true, ".ppsx": true, ".ppsm": true,
	".odt": true, ".ods": true, ".odp": true, ".epub": true, ".rtf": true,
	".csv": true, ".tsv": true, ".txt": true, ".md": true, ".markdown": true,
}

var unsupportedOfficeExt = map[string]bool{
	".doc": true, ".xls": true, ".xlsb": true, ".ppt": true, ".pps": true, ".pot": true,
}

// Extract 是所有文档转文本的唯一入口；输出按 Unicode 码点截断。
func Extract(name string, data []byte, maxChars int) (string, bool, error) {
	if len(data) > MaxDocumentBytes {
		return "", false, errors.New("文档不能超过 12MB")
	}
	if maxChars <= 0 || maxChars > MaxDocumentChars {
		maxChars = MaxDocumentChars
	}
	ext := strings.ToLower(path.Ext(strings.ReplaceAll(name, "\\", "/")))
	if unsupportedOfficeExt[ext] {
		return "", false, fmt.Errorf("不支持旧版或二进制 Office 格式 %s，请另存为 .docx/.xlsx/.pptx 或 PDF 后重试", ext)
	}
	if !supportedExt[ext] {
		return "", false, fmt.Errorf("不支持解析该文档格式：%s", ext)
	}
	var (
		text string
		err  error
	)
	switch ext {
	case ".pdf":
		text, err = extractPDF(data)
	case ".rtf":
		text = extractRTF(string(data))
	case ".csv", ".tsv", ".txt", ".md", ".markdown":
		if !utf8.Valid(data) {
			return "", false, errors.New("文档不是可读的 UTF-8 文本")
		}
		text = string(data)
	default:
		text, err = extractZipDocument(ext, data)
	}
	if err != nil {
		return "", false, err
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", false, errors.New("文档中未提取到文本")
	}
	runes := []rune(text)
	if len(runes) > maxChars {
		return string(runes[:maxChars]) + TruncatedSuffix, true, nil
	}
	return text, false, nil
}

func openZip(data []byte) (*zip.Reader, error) {
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("文档结构异常：%w", err)
	}
	if len(reader.File) > MaxZipEntries {
		return nil, errors.New("文档结构异常：压缩包条目过多")
	}
	total := int64(0)
	for _, f := range reader.File {
		if f.UncompressedSize64 > MaxZipEntryBytes {
			return nil, errors.New("文档结构异常：单个条目过大")
		}
		total += int64(f.UncompressedSize64)
		if total > MaxZipTotalBytes {
			return nil, errors.New("文档过大：解压后超过 64MB")
		}
	}
	return reader, nil
}

func readZipFile(f *zip.File, limit int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("文档结构异常：条目解压后过大")
	}
	return data, nil
}

func extractZipDocument(ext string, data []byte) (string, error) {
	reader, err := openZip(data)
	if err != nil {
		return "", err
	}
	switch ext {
	case ".docx", ".docm":
		return extractDocx(reader)
	case ".xlsx", ".xlsm":
		return extractXlsx(reader)
	case ".pptx", ".pptm", ".ppsx", ".ppsm":
		return extractPptx(reader)
	case ".odt", ".ods", ".odp":
		return extractOdf(reader)
	case ".epub":
		return extractEpub(reader)
	}
	return "", fmt.Errorf("不支持解析该文档格式：%s", ext)
}

func xmlText(raw []byte, lineTags ...string) string {
	decoder := xml.NewDecoder(bytes.NewReader(raw))
	var sb strings.Builder
	inText := false
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			break
		}
		switch t := token.(type) {
		case xml.StartElement:
			for _, tag := range lineTags {
				if t.Name.Local == tag {
					sb.WriteByte('\n')
				}
			}
			if t.Name.Local == "tab" {
				sb.WriteByte('\t')
			} else if t.Name.Local == "br" {
				sb.WriteByte('\n')
			} else if t.Name.Local == "t" {
				inText = true
			} else if t.Name.Local == "p" || t.Name.Local == "h" {
				inText = true
			}
		case xml.EndElement:
			if t.Name.Local == "t" || t.Name.Local == "p" || t.Name.Local == "h" {
				inText = false
			}
		case xml.CharData:
			if inText {
				sb.Write([]byte(t))
			}
		}
	}
	return sb.String()
}

func docxXMLText(raw []byte) string {
	decoder := xml.NewDecoder(bytes.NewReader(raw))
	var sb strings.Builder
	inText := false
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			break
		}
		switch t := token.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "p":
				sb.WriteByte('\n')
			case "tab":
				sb.WriteByte('\t')
			case "br":
				sb.WriteByte('\n')
			case "t":
				inText = true
			}
		case xml.EndElement:
			if t.Name.Local == "t" {
				inText = false
			}
		case xml.CharData:
			if inText {
				sb.Write([]byte(t))
			}
		}
	}
	return sb.String()
}

func extractDocx(reader *zip.Reader) (string, error) {
	for _, f := range reader.File {
		if f.Name != "word/document.xml" {
			continue
		}
		raw, err := readZipFile(f, MaxZipEntryBytes)
		if err != nil {
			return "", err
		}
		text := strings.TrimSpace(docxXMLText(raw))
		if text == "" {
			return "", errors.New("DOCX 没有可读文本")
		}
		return text, nil
	}
	return "", errors.New("Word 文档缺少正文")
}

func extractPptx(reader *zip.Reader) (string, error) {
	files := append([]*zip.File(nil), reader.File...)
	// 按幻灯片序号排序（简单稳定排序）。
	for i := 0; i < len(files); i++ {
		for j := i + 1; j < len(files); j++ {
			if slideOrder(files[j].Name) < slideOrder(files[i].Name) {
				files[i], files[j] = files[j], files[i]
			}
		}
	}
	var parts []string
	for _, f := range files {
		lower := strings.ToLower(f.Name)
		if !strings.HasPrefix(lower, "ppt/slides/slide") || !strings.HasSuffix(lower, ".xml") {
			continue
		}
		raw, err := readZipFile(f, MaxZipEntryBytes)
		if err != nil {
			return "", err
		}
		text := strings.TrimSpace(xmlText(raw, "p"))
		if text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n\n"), nil
}

func slideOrder(name string) int {
	base := path.Base(name)
	base = strings.TrimSuffix(base, ".xml")
	base = strings.TrimPrefix(base, "slide")
	n := 0
	for _, r := range base {
		if r < '0' || r > '9' {
			break
		}
		n = n*10 + int(r-'0')
	}
	return n
}

func extractXlsx(reader *zip.Reader) (string, error) {
	shared := []string{}
	if f := findZipFile(reader, "xl/sharedStrings.xml"); f != nil {
		raw, err := readZipFile(f, MaxZipEntryBytes)
		if err != nil {
			return "", err
		}
		decoder := xml.NewDecoder(bytes.NewReader(raw))
		inSI, inT := false, false
		var cur strings.Builder
		for {
			token, err := decoder.Token()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				break
			}
			switch t := token.(type) {
			case xml.StartElement:
				if t.Name.Local == "si" {
					inSI = true
					cur.Reset()
				} else if t.Name.Local == "t" && inSI {
					inT = true
				}
			case xml.EndElement:
				if t.Name.Local == "t" {
					inT = false
				} else if t.Name.Local == "si" {
					shared = append(shared, cur.String())
					inSI = false
				}
			case xml.CharData:
				if inT {
					cur.Write([]byte(t))
				}
			}
		}
	}
	var lines []string
	for _, f := range reader.File {
		lower := strings.ToLower(f.Name)
		if !strings.HasPrefix(lower, "xl/worksheets/sheet") || !strings.HasSuffix(lower, ".xml") {
			continue
		}
		raw, err := readZipFile(f, MaxZipEntryBytes)
		if err != nil {
			return "", err
		}
		lines = append(lines, parseSheetRows(raw, shared)...)
	}
	return strings.Join(lines, "\n"), nil
}

func parseSheetRows(raw []byte, shared []string) []string {
	decoder := xml.NewDecoder(bytes.NewReader(raw))
	var (
		rows       []string
		row        []string
		inRow      bool
		inCell     bool
		inValue    bool
		inInline   bool
		cellType   string
		cellValue  strings.Builder
		cellInline strings.Builder
	)
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			break
		}
		switch t := token.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				inRow = true
				row = nil
			case "c":
				inCell = true
				cellValue.Reset()
				cellInline.Reset()
				cellType = ""
				for _, a := range t.Attr {
					if a.Name.Local == "t" {
						cellType = a.Value
					}
				}
			case "v":
				if inCell {
					inValue = true
				}
			case "is":
				if inCell {
					inInline = true
				}
			case "t":
				if inCell && inInline {
					inValue = true
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v", "t":
				inValue = false
			case "is":
				inInline = false
			case "c":
				if inCell {
					val := strings.TrimSpace(cellValue.String())
					if inInline {
						val = strings.TrimSpace(cellInline.String())
					} else if cellType == "s" {
						if idx, ok := atoi(val); ok && idx >= 0 && idx < len(shared) {
							val = shared[idx]
						}
					}
					row = append(row, val)
				}
				inCell = false
			case "row":
				if inRow {
					if strings.TrimSpace(strings.Join(row, "")) != "" {
						rows = append(rows, strings.Join(row, "\t"))
					}
				}
				inRow = false
			}
		case xml.CharData:
			if inValue {
				if inInline {
					cellInline.Write([]byte(t))
				} else {
					cellValue.Write([]byte(t))
				}
			}
		}
	}
	return rows
}

func atoi(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
	}
	return n, true
}

func extractOdf(reader *zip.Reader) (string, error) {
	f := findZipFile(reader, "content.xml")
	if f == nil {
		return "", errors.New("OpenDocument 缺少 content.xml")
	}
	raw, err := readZipFile(f, MaxZipEntryBytes)
	if err != nil {
		return "", err
	}
	return xmlText(raw, "p", "h"), nil
}

func extractEpub(reader *zip.Reader) (string, error) {
	var parts []string
	for _, f := range reader.File {
		lower := strings.ToLower(f.Name)
		if !(strings.HasSuffix(lower, ".xhtml") || strings.HasSuffix(lower, ".html") || strings.HasSuffix(lower, ".htm")) {
			continue
		}
		raw, err := readZipFile(f, MaxZipEntryBytes)
		if err != nil {
			return "", err
		}
		text := strings.TrimSpace(xmlText(raw, "p"))
		if text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n\n"), nil
}

func findZipFile(reader *zip.Reader, name string) *zip.File {
	for _, f := range reader.File {
		if f.Name == name {
			return f
		}
	}
	return nil
}

// extractRTF 基础解码：控制字、\'xx、\uN Unicode 转义与常见分组跳过。
func extractRTF(text string) string {
	type frame struct {
		skip bool
		uc   int
	}
	stack := []frame{{skip: false, uc: 1}}
	var out strings.Builder
	var raw []byte
	cur := func() *frame { return &stack[len(stack)-1] }
	flush := func() {
		if len(raw) > 0 {
			if !cur().skip {
				out.Write(raw)
			}
			raw = raw[:0]
		}
	}
	i := 0
	for i < len(text) {
		ch := text[i]
		switch ch {
		case '{':
			flush()
			stack = append(stack, *cur())
			i++
		case '}':
			flush()
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
			i++
		case '\\':
			flush()
			if i+1 >= len(text) {
				i++
				continue
			}
			next := text[i+1]
			if next == '\'' && i+3 < len(text) {
				hex := text[i+2 : i+4]
				if v, ok := parseHexByte(hex); ok {
					if !cur().skip {
						raw = append(raw, v)
					}
					i += 4
					continue
				}
			}
			if next == '*' {
				cur().skip = true
				i += 2
				continue
			}
			if next == '\\' || next == '{' || next == '}' {
				if !cur().skip {
					out.WriteByte(next)
				}
				i += 2
				continue
			}
			j := i + 1
			start := j
			for j < len(text) && ((text[j] >= 'a' && text[j] <= 'z') || (text[j] >= 'A' && text[j] <= 'Z')) {
				j++
			}
			word := text[start:j]
			neg := false
			if j < len(text) && text[j] == '-' {
				neg = true
				j++
			}
			numStart := j
			for j < len(text) && text[j] >= '0' && text[j] <= '9' {
				j++
			}
			num := 0
			hasNum := j > numStart
			for k := numStart; k < j; k++ {
				num = num*10 + int(text[k]-'0')
			}
			if neg {
				num = -num
			}
			if j < len(text) && text[j] == ' ' {
				j++
			}
			i = j
			switch word {
			case "uc":
				if hasNum {
					cur().uc = max(0, num)
				}
			case "u":
				if hasNum && !cur().skip {
					if num < 0 {
						num += 65536
					}
					out.WriteRune(rune(num))
				}
				skipped := 0
				for i < len(text) && skipped < cur().uc {
					if text[i] == '\\' && i+1 < len(text) && text[i+1] == '\'' && i+3 < len(text) {
						i += 4
					} else if text[i] == '\\' && i+1 < len(text) {
						i += 2
					} else {
						i++
					}
					skipped++
				}
			case "par", "line":
				if !cur().skip {
					out.WriteByte('\n')
				}
			case "tab":
				if !cur().skip {
					out.WriteByte('\t')
				}
			case "fonttbl", "colortbl", "stylesheet", "info", "pict", "object":
				cur().skip = true
			}
		case '\r', '\n':
			i++
		default:
			flush()
			if !cur().skip {
				if ch < utf8.RuneSelf {
					out.WriteByte(ch)
					i++
				} else {
					r, size := utf8.DecodeRuneInString(text[i:])
					out.WriteRune(r)
					i += size
				}
			} else {
				i++
			}
		}
	}
	flush()
	return strings.TrimSpace(out.String())
}

func parseHexByte(s string) (byte, bool) {
	if len(s) != 2 {
		return 0, false
	}
	hexVal := func(c byte) (byte, bool) {
		switch {
		case c >= '0' && c <= '9':
			return c - '0', true
		case c >= 'a' && c <= 'f':
			return c - 'a' + 10, true
		case c >= 'A' && c <= 'F':
			return c - 'A' + 10, true
		case c >= 0x80 && c < 0xa0:
			// Windows-1252 常见高位区（RTF 中是原始字节）。
			return 0, false
		}
		return 0, false
	}
	hi, ok1 := hexVal(s[0])
	lo, ok2 := hexVal(s[1])
	if !ok1 || !ok2 {
		return 0, false
	}
	return hi<<4 | lo, true
}