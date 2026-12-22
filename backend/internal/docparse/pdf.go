package docparse

import (
	"bytes"
	"compress/zlib"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

var errPDFTooLarge = errors.New("PDF 文档不能超过 200 页")

// extractPDF 用轻量解析读取 PDF 内容流中的文本操作符（Tj/TJ）；
// 不依赖 cgo，覆盖常见文本 PDF，扫描件/自定义 CMap 无文本时返回明确空错误。
func extractPDF(data []byte) (string, error) {
	pages := countPDFPages(data)
	if pages > MaxPDFPages {
		return "", errPDFTooLarge
	}
	var chunks []string
	content := data
	for {
		idx := bytes.Index(content, []byte("stream"))
		if idx < 0 {
			break
		}
		start := idx + len([]byte("stream"))
		if start < len(content) && content[start] == '\r' {
			start++
		}
		if start < len(content) && content[start] == '\n' {
			start++
		}
		endRel := bytes.Index(content[start:], []byte("endstream"))
		if endRel < 0 {
			break
		}
		raw := content[start : start+endRel]
		chunk := raw
		headStart := idx - 256
		if headStart < 0 {
			headStart = 0
		}
		dict := content[headStart:idx]
		if bytes.Contains(dict, []byte("/FlateDecode")) {
			if inflated, err := inflate(raw); err == nil {
				chunk = inflated
			}
		}
		if bytes.Contains(chunk, []byte("BT")) || bytes.Contains(chunk, []byte("Tj")) || bytes.Contains(chunk, []byte("TJ")) {
			if text := extractPDFContentStream(chunk); text != "" {
				chunks = append(chunks, text)
			}
		}
		content = content[start+endRel+len("endstream"):]
	}
	return strings.Join(chunks, "\n\n"), nil
}

func inflate(raw []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	reader, err := zlib.NewReader(bytes.NewReader(trimmed))
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(io.LimitReader(reader, MaxZipTotalBytes))
}

func countPDFPages(data []byte) int {
	count := 0
	for i := 0; i+7 <= len(data); i++ {
		if bytes.Equal(data[i:i+7], []byte("/Type /")) && i+7 < len(data) {
			rest := data[i+7:]
			if bytes.HasPrefix(rest, []byte("Page")) && (len(rest) == 4 || (rest[4] != 's' && rest[4] != 'L')) {
				count++
			}
		}
	}
	return count
}

func extractPDFContentStream(stream []byte) string {
	var parts []string
	i := 0
	for i < len(stream) {
		ch := stream[i]
		if ch != '(' && ch != '<' {
			i++
			continue
		}
		if ch == '<' && i+1 < len(stream) && stream[i+1] == '<' {
			i += 2
			continue
		}
		var raw []byte
		if ch == '(' {
			text, next, ok := readPDFLiteral(stream, i)
			if !ok {
				break
			}
			raw = text
			i = next
		} else {
			end := bytes.IndexByte(stream[i+1:], '>')
			if end < 0 {
				break
			}
			hexStr := strings.Map(func(r rune) rune {
				if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') {
					return r
				}
				return -1
			}, string(stream[i+1:i+1+end]))
			if len(hexStr)%2 == 1 {
				hexStr += "0"
			}
			decoded, err := hex.DecodeString(hexStr)
			if err != nil {
				i = i + 2 + end
				continue
			}
			raw = decoded
			i = i + 2 + end
		}
		// 向前看：只有 Tj/TJ/'/" 前面的字符串才是可见文本。
		j := i
		for j < len(stream) && (stream[j] == ' ' || stream[j] == '\t' || stream[j] == '\r' || stream[j] == '\n' || stream[j] == '[' || stream[j] == ']' || stream[j] == '-') {
			j++
		}
		if j+2 <= len(stream) {
			op := string(stream[j:min(len(stream), j+2)])
			if op == "Tj" || op == "TJ" || op == "' " || strings.HasPrefix(string(stream[j:min(len(stream), j+1)]), "'") || strings.HasPrefix(string(stream[j:min(len(stream), j+1)]), "\"") {
				if s := decodePDFString(raw); s != "" {
					parts = append(parts, s)
				}
			}
		}
	}
	return joinPDFParts(parts)
}

func joinPDFParts(parts []string) string {
	var sb strings.Builder
	for _, p := range parts {
		if sb.Len() > 0 {
			sb.WriteByte(' ')
		}
		sb.WriteString(p)
	}
	return strings.TrimSpace(sb.String())
}

func readPDFLiteral(data []byte, start int) ([]byte, int, bool) {
	if start >= len(data) || data[start] != '(' {
		return nil, start, false
	}
	var buf []byte
	depth := 1
	i := start + 1
	for i < len(data) {
		ch := data[i]
		if ch == '\\' {
			i++
			if i >= len(data) {
				break
			}
			switch data[i] {
			case 'n':
				buf = append(buf, '\n')
			case 'r':
				buf = append(buf, '\r')
			case 't':
				buf = append(buf, '\t')
			case 'b':
				buf = append(buf, '\b')
			case 'f':
				buf = append(buf, '\f')
			case '(', ')', '\\':
				buf = append(buf, data[i])
			case '\r':
				if i+1 < len(data) && data[i+1] == '\n' {
					i++
				}
			case '\n':
			default:
				if data[i] >= '0' && data[i] <= '7' {
					oct := int(data[i] - '0')
					for k := 0; k < 2 && i+1 < len(data) && data[i+1] >= '0' && data[i+1] <= '7'; k++ {
						i++
						oct = oct*8 + int(data[i]-'0')
					}
					buf = append(buf, byte(oct))
				} else {
					buf = append(buf, data[i])
				}
			}
			i++
			continue
		}
		if ch == '(' {
			depth++
			buf = append(buf, ch)
			i++
			continue
		}
		if ch == ')' {
			depth--
			if depth == 0 {
				return buf, i + 1, true
			}
			buf = append(buf, ch)
			i++
			continue
		}
		buf = append(buf, ch)
		i++
	}
	return buf, i, true
}

func decodePDFString(raw []byte) string {
	if len(raw) >= 2 && raw[0] == 0xfe && raw[1] == 0xff {
		u16 := make([]uint16, 0, (len(raw)-2)/2)
		for i := 2; i+1 < len(raw); i += 2 {
			u16 = append(u16, uint16(raw[i])<<8|uint16(raw[i+1]))
		}
		return string(utf16.Decode(u16))
	}
	if len(raw) >= 2 && raw[0] == 0xff && raw[1] == 0xfe {
		u16 := make([]uint16, 0, (len(raw)-2)/2)
		for i := 2; i+1 < len(raw); i += 2 {
			u16 = append(u16, uint16(raw[i+1])<<8|uint16(raw[i]))
		}
		return string(utf16.Decode(u16))
	}
	if utf8.Valid(raw) {
		return strings.TrimSpace(string(raw))
	}
	runes := make([]rune, len(raw))
	for i, b := range raw {
		runes[i] = rune(b)
	}
	return strings.TrimSpace(string(runes))
}