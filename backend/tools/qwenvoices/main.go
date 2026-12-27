// 命令 qwenvoices 从阿里千问官方音色列表页与基础音色 Excel 生成内置音色目录。
//
// 用法（在 lingdong-api/backend 下）：
//
//	go run ./tools/qwenvoices \
//	  --html ../../.tmp/scratch/qwen/page.html \
//	  --xlsx-plus ../../.tmp/scratch/qwen/plus.xlsx \
//	  --xlsx-flash ../../.tmp/scratch/qwen/flash.xlsx \
//	  --out internal/service/voicecatalog/catalog.json
//
// 官方页面是 Next.js RSC 流式数据（self.__next_f.push），这里解码飞行数据并还原表格；
// 只解析本工具需要的模型/音色/试听信息，不做通用爬虫。
package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/service/voicecatalog"
)

const (
	sourceURL       = "https://platform.qianwenai.com/docs/developer-guides/speech/voice-list/qwen-audio-tts"
	baseArchiveURL  = "https://g-adoc.alcasset.com/media/maas_docs/sfm-cn/zh/files/6a4b3c2d1e0f9016.zip"
	baseArchiveNote = "官方仅提供整包 zip（含 1025 个 wav，多于 Excel 登记的 597 条），无单音色直链；基础音色 previews 留空"
)

const (
	model31Plus  = "qwen-audio-3.1-tts-plus"
	model31Flash = "qwen-audio-3.1-tts-flash"
	model30Plus  = "qwen-audio-3.0-tts-plus"
	model30Flash = "qwen-audio-3.0-tts-flash"
)

var (
	nextChunkRe = regexp.MustCompile(`self\.__next_f\.push\(\[1,("(?:\\[\s\S]|[^"\\])*")\]\)`)
	refRe       = regexp.MustCompile(`^\$L?[0-9a-f]+$`)
	hexRe       = regexp.MustCompile(`^[0-9a-f]+$`)
	suffixRe    = regexp.MustCompile(`^[a-z]{2,3}$`)
)

// expectedSystemCounts 钉死官方页面的系统音色数量（页面改版/漏表时立刻失败）。
var expectedSystemCounts = map[string]map[string]int{
	model31Plus:  {"旗舰": 4},
	model31Flash: {"多语种与方言": 4, "精品中文": 42, "精品英文": 15, "其他系统": 27, "小语种": 65},
	model30Plus:  {"系统音色": 2},
	model30Flash: {"系统音色": 12},
}

var expectedTotalCounts = map[string]int{
	model31Plus:  4,
	model31Flash: 153,
	model30Plus:  599,
	model30Flash: 609,
}

var expectedFirstVoice = map[string]string{
	model31Plus:  "longanlingxin_v3.1",
	model31Flash: "longanhuan_v3.1",
	model30Plus:  "longanlingxin",
	model30Flash: "longanfengyue",
}

func main() {
	var (
		htmlPath      = flag.String("html", "", "官方音色列表页 HTML 文件")
		xlsxPlusPath  = flag.String("xlsx-plus", "", "qwen-audio-3.0-tts-plus 基础音色 Excel")
		xlsxFlashPath = flag.String("xlsx-flash", "", "qwen-audio-3.0-tts-flash 基础音色 Excel")
		outPath       = flag.String("out", "internal/service/voicecatalog/catalog.json", "输出 catalog.json")
		generatedAt   = flag.String("generated-at", time.Now().Format("2006-01-02"), "生成日期（YYYY-MM-DD）")
	)
	flag.Parse()
	if *htmlPath == "" || *xlsxPlusPath == "" || *xlsxFlashPath == "" {
		fmt.Fprintln(os.Stderr, "用法：qwenvoices --html page.html --xlsx-plus plus.xlsx --xlsx-flash flash.xlsx [--out catalog.json]")
		os.Exit(2)
	}
	htmlBytes, err := os.ReadFile(*htmlPath)
	must(err)
	plusBytes, err := os.ReadFile(*xlsxPlusPath)
	must(err)
	flashBytes, err := os.ReadFile(*xlsxFlashPath)
	must(err)

	cat, err := buildCatalog(htmlBytes, plusBytes, flashBytes, *generatedAt)
	must(err)
	raw, err := json.MarshalIndent(cat, "", "  ")
	must(err)
	raw = append(raw, '\n')
	must(os.WriteFile(*outPath, raw, 0o644))

	for _, id := range voicecatalog.ModelIDs() {
		model := cat.Models[id]
		previews := 0
		base := 0
		for _, v := range model.Voices {
			previews += len(v.Previews)
			if v.Source == "base" {
				base++
			}
		}
		fmt.Printf("%-26s 音色=%d 系统=%d 基础=%d 试听=%d\n", id, len(model.Voices), len(model.Voices)-base, base, previews)
	}
	fmt.Printf("已写入 %s（%d 字节）\n", *outPath, len(raw))
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "qwenvoices:", err)
		os.Exit(1)
	}
}

/* ------------------------------ 页面解析（RSC 飞行数据） ------------------------------ */

type flightStore struct {
	raw      map[string]string
	parsed   map[string]any
	resolved map[string]any
}

func newFlightStore(html []byte) (*flightStore, error) {
	matches := nextChunkRe.FindAllSubmatch(html, -1)
	if len(matches) == 0 {
		return nil, errors.New("页面中未找到 __next_f 数据，官方页面结构可能已变化")
	}
	var sb strings.Builder
	for _, m := range matches {
		var part string
		if err := json.Unmarshal(m[1], &part); err != nil {
			continue
		}
		sb.WriteString(part)
	}
	store := &flightStore{raw: map[string]string{}, parsed: map[string]any{}, resolved: map[string]any{}}
	for _, line := range strings.Split(sb.String(), "\n") {
		line = strings.TrimSuffix(line, "\r")
		idx := strings.IndexByte(line, ':')
		if idx <= 0 {
			continue
		}
		id := line[:idx]
		if !hexRe.MatchString(id) {
			continue
		}
		payload := line[idx+1:]
		if payload == "" || payload[0] == 'T' || payload[0] == 'I' {
			continue
		}
		store.raw[id] = payload
	}
	if len(store.raw) == 0 {
		return nil, errors.New("页面飞行数据为空")
	}
	return store, nil
}

func (s *flightStore) value(id string) (any, bool) {
	if v, ok := s.parsed[id]; ok {
		return v, true
	}
	payload, ok := s.raw[id]
	if !ok {
		return nil, false
	}
	var v any
	if err := json.Unmarshal([]byte(payload), &v); err != nil {
		return nil, false
	}
	s.parsed[id] = v
	return v, true
}

func (s *flightStore) resolveRef(id string, depth int) any {
	if v, ok := s.resolved[id]; ok {
		return v
	}
	target, ok := s.value(id)
	if !ok {
		return "$L" + id
	}
	v := s.resolve(target, depth+1)
	s.resolved[id] = v
	return v
}

func (s *flightStore) resolve(v any, depth int) any {
	if depth > 100 {
		return v
	}
	switch x := v.(type) {
	case string:
		if refRe.MatchString(x) {
			id := strings.TrimPrefix(strings.TrimPrefix(x, "$"), "L")
			return s.resolveRef(id, depth)
		}
		return x
	case []any:
		if len(x) >= 4 && x[0] == "$" {
			out := append([]any(nil), x...)
			out[3] = s.resolve(x[3], depth+1)
			return out
		}
		out := make([]any, len(x))
		for i := range x {
			out[i] = s.resolve(x[i], depth+1)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[k] = s.resolve(item, depth+1)
		}
		return out
	default:
		return v
	}
}

func (s *flightStore) rootContent() ([]any, error) {
	ids := make([]string, 0, len(s.raw))
	for id := range s.raw {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		v, ok := s.value(id)
		if !ok {
			continue
		}
		arr, ok := v.([]any)
		if !ok || len(arr) < 4 || arr[0] != "$" {
			continue
		}
		props, ok := arr[3].(map[string]any)
		if !ok {
			continue
		}
		state, ok := props["initialState"].(map[string]any)
		if !ok {
			continue
		}
		if content, ok := state["content"].([]any); ok {
			return content, nil
		}
	}
	return nil, errors.New("页面中未找到 initialState.content")
}

type element struct {
	tag      string
	props    map[string]any
	children []any
}

func asElement(v any) (element, bool) {
	arr, ok := v.([]any)
	if !ok || len(arr) < 4 || arr[0] != "$" {
		return element{}, false
	}
	tag, _ := arr[1].(string)
	props, _ := arr[3].(map[string]any)
	if props == nil {
		props = map[string]any{}
	}
	return element{tag: tag, props: props, children: normalizeChildren(props["children"])}, true
}

func normalizeChildren(v any) []any {
	switch x := v.(type) {
	case nil:
		return nil
	case []any:
		// RSC 飞行数据里单个子节点直接是元素数组 ["$", tag, key, props]，
		// 多子节点才是数组的数组；这里统一包成子节点列表。
		if len(x) >= 4 && x[0] == "$" {
			return []any{x}
		}
		return x
	default:
		return []any{x}
	}
}

func textOf(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	case []any:
		if len(x) >= 4 && x[0] == "$" {
			if props, ok := x[3].(map[string]any); ok {
				return textOf(props["children"])
			}
			return ""
		}
		var sb strings.Builder
		for _, item := range x {
			sb.WriteString(textOf(item))
		}
		return sb.String()
	case map[string]any:
		return textOf(x["children"])
	default:
		return ""
	}
}

type previewData struct {
	Label string
	URL   string
}

type cellData struct {
	Blocks   []string
	Previews []previewData
	RowSpan  int
}

func cellOf(el element) cellData {
	data := cellData{RowSpan: 1}
	if v, ok := el.props["rowSpan"].(float64); ok && v > 0 {
		data.RowSpan = int(v)
	}
	// 纯文本块（data-as=p）：音色信息/特性/性别等字段都在这些块里。
	for _, child := range el.children {
		if block, ok := asElement(child); ok && block.tag == "span" && block.props["data-as"] == "p" {
			if text := strings.TrimSpace(textOf(block.children)); text != "" {
				data.Blocks = append(data.Blocks, text)
			}
		}
	}
	if len(data.Blocks) == 0 {
		if text := strings.TrimSpace(textOf(el.children)); text != "" {
			data.Blocks = []string{text}
		}
	}
	data.Previews = previewsOf(el)
	return data
}

func previewsOf(el element) []previewData {
	var out []previewData
	var walk func(nodes []any, label string)
	walk = func(nodes []any, label string) {
		for _, node := range nodes {
			child, ok := asElement(node)
			if !ok {
				continue
			}
			switch child.tag {
			case "$L26":
				next := label
				if title, ok := child.props["title"].(string); ok && strings.TrimSpace(title) != "" {
					next = strings.TrimSpace(title)
				}
				walk(child.children, next)
			case "audio":
				if src := audioSrc(child); src != "" {
					out = append(out, previewData{Label: label, URL: src})
				}
			default:
				walk(child.children, label)
			}
		}
	}
	walk(el.children, "")
	return out
}

func audioSrc(el element) string {
	if src, ok := el.props["src"].(string); ok && src != "" {
		return src
	}
	for _, child := range el.children {
		if c, ok := asElement(child); ok && c.tag == "source" {
			if src, ok := c.props["src"].(string); ok {
				return src
			}
		}
	}
	return ""
}

type systemTable struct {
	ModelID  string
	Category string
	Headers  []string
	Rows     [][]cellData
}

func collectSystemTables(store *flightStore, content []any) ([]systemTable, error) {
	var out []systemTable
	currentModel := ""
	for _, raw := range content {
		item := store.resolve(raw, 0)
		el, ok := asElement(item)
		if !ok {
			continue
		}
		switch el.tag {
		case "$L24":
			if fmt.Sprint(el.props["level"]) == "3" {
				text := strings.TrimSpace(textOf(el.props["children"]))
				if strings.HasPrefix(text, "qwen-audio-") {
					currentModel = text
				}
			}
		case "$L25":
			if currentModel == "" {
				continue
			}
			for _, child := range el.children {
				tab, ok := asElement(child)
				if !ok || tab.tag != "$L26" {
					continue
				}
				title := strings.TrimSpace(fmt.Sprint(tab.props["title"]))
				category := strings.TrimSuffix(title, "音色")
				for _, table := range findTables(tab.children) {
					st, err := parseSystemTable(currentModel, category, table)
					if err != nil {
						return nil, err
					}
					out = append(out, st)
				}
			}
		case "table":
			if currentModel == "" {
				continue
			}
			st, err := parseSystemTable(currentModel, "系统音色", el)
			if err != nil {
				return nil, err
			}
			out = append(out, st)
		}
	}
	return out, nil
}

func findTables(nodes []any) []element {
	var out []element
	for _, node := range nodes {
		el, ok := asElement(node)
		if !ok {
			continue
		}
		if el.tag == "table" {
			out = append(out, el)
			continue
		}
		out = append(out, findTables(el.children)...)
	}
	return out
}

func findRows(nodes []any) []element {
	var out []element
	for _, node := range nodes {
		el, ok := asElement(node)
		if !ok {
			continue
		}
		if el.tag == "tr" {
			out = append(out, el)
			continue
		}
		out = append(out, findRows(el.children)...)
	}
	return out
}

func rowCells(tr element) []cellData {
	var out []cellData
	for _, child := range tr.children {
		el, ok := asElement(child)
		if !ok || (el.tag != "td" && el.tag != "th") {
			continue
		}
		out = append(out, cellOf(el))
	}
	return out
}

func parseSystemTable(modelID, category string, table element) (systemTable, error) {
	st := systemTable{ModelID: modelID, Category: category}
	var headerRows, bodyRows []element
	for _, child := range table.children {
		el, ok := asElement(child)
		if !ok {
			continue
		}
		switch el.tag {
		case "thead":
			headerRows = append(headerRows, findRows(el.children)...)
		case "tbody":
			bodyRows = append(bodyRows, findRows(el.children)...)
		}
	}
	if len(headerRows) != 1 {
		var tags []string
		for _, child := range table.children {
			if el, ok := asElement(child); ok {
				tags = append(tags, el.tag)
			} else {
				tags = append(tags, fmt.Sprintf("%T", child))
			}
		}
		return st, fmt.Errorf("%s/%s 表格表头行数 = %d（子节点：%v）", modelID, category, len(headerRows), tags)
	}
	headerCells := rowCells(headerRows[0])
	for _, cell := range headerCells {
		st.Headers = append(st.Headers, strings.TrimSpace(strings.Join(cell.Blocks, " ")))
	}
	type span struct {
		cell cellData
		left int
	}
	spans := map[int]*span{}
	for _, tr := range bodyRows {
		row := rowCells(tr)
		full := make([]cellData, len(st.Headers))
		idx := 0
		for col := 0; col < len(st.Headers); col++ {
			if sp, ok := spans[col]; ok && sp.left > 0 {
				full[col] = sp.cell
				sp.left--
				continue
			}
			if idx >= len(row) {
				break
			}
			cell := row[idx]
			idx++
			full[col] = cell
			if cell.RowSpan > 1 {
				spans[col] = &span{cell: cell, left: cell.RowSpan - 1}
			}
		}
		st.Rows = append(st.Rows, full)
	}
	return st, nil
}

/* ------------------------------ 音色组装 ------------------------------ */

func normalizeKey(s string) string {
	s = strings.ReplaceAll(s, " ", "")
	s = strings.ReplaceAll(s, "\u00a0", "")
	return strings.ToLower(s)
}

func splitField(block string) (string, string, bool) {
	sep := strings.IndexAny(block, ":：")
	if sep < 0 {
		return "", "", false
	}
	r, _ := utf8.DecodeRuneInString(block[sep:])
	return block[:sep], strings.TrimSpace(block[sep+utf8.RuneLen(r):]), true
}

func parseInfoBlocks(blocks []string) map[string]string {
	out := map[string]string{}
	for _, block := range blocks {
		key, val, ok := splitField(strings.TrimSpace(block))
		if !ok {
			continue
		}
		out[normalizeKey(key)] = val
	}
	return out
}

func headerIndex(headers []string, names ...string) int {
	for i, h := range headers {
		for _, name := range names {
			if strings.TrimSpace(h) == name {
				return i
			}
		}
	}
	return -1
}

func cellAt(row []cellData, headers []string, names ...string) cellData {
	idx := headerIndex(headers, names...)
	if idx < 0 || idx >= len(row) {
		return cellData{}
	}
	return row[idx]
}

func cellText(cell cellData) string {
	return strings.TrimSpace(strings.Join(cell.Blocks, " "))
}

func mapGender(raw string) (string, error) {
	switch strings.TrimSpace(raw) {
	case "女":
		return "female", nil
	case "男":
		return "male", nil
	case "儿童":
		return "child", nil
	}
	return "", fmt.Errorf("未知性别 %q", raw)
}

func genderWord(gender string) string {
	switch gender {
	case "female":
		return "女声"
	case "male":
		return "男声"
	case "child":
		return "童声"
	default:
		return "音色"
	}
}

var roleSuffixes = []string{
	"女", "男", "少女", "少年", "男童", "女童", "童声", "男孩", "女孩",
	"暖男", "姐姐", "祖母", "御姐", "闺秀", "大叔", "正太",
}

func endsWithRole(text string) bool {
	for _, suffix := range roleSuffixes {
		if strings.HasSuffix(text, suffix) {
			return true
		}
	}
	return strings.Contains(text, "正太")
}

// keepYinTraits 是官方把「音」作为口音词一部分的特质（英音/美音），不能按后缀「…音」剥掉。
var keepYinTraits = map[string]bool{
	"温暖英音": true, "高智美音": true, "沉稳亲切美音": true,
}

// describeTrait 把官网声线特质规范成简短标签片段。
func describeTrait(trait, gender string) string {
	t := strings.TrimSpace(trait)
	if t == "" {
		return ""
	}
	if strings.HasSuffix(t, "音") && !keepYinTraits[t] {
		t = strings.TrimSuffix(t, "音")
	}
	if endsWithRole(t) {
		return t
	}
	return t + genderWord(gender)
}

func stripVersionSuffix(name string) string {
	name = strings.TrimSuffix(name, "_v3.1")
	name = strings.TrimSuffix(name, "_v3.6")
	return name
}

func splitList(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == '、' || r == '，' || r == ',' || r == ';' || r == '；'
	})
	out := make([]string, 0, len(fields))
	for _, field := range fields {
		if trimmed := strings.TrimSpace(field); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func firstTraits(traits []string, n int) string {
	if len(traits) > n {
		traits = traits[:n]
	}
	return strings.Join(traits, "")
}

func multilingualLanguages() []modelcap.Option {
	return []modelcap.Option{
		{Value: "zh", Label: "中文（普通话）"},
		{Value: "en", Label: "英语"},
		{Value: "ja", Label: "日语"},
		{Value: "ko", Label: "韩语"},
		{Value: "fr", Label: "法语"},
		{Value: "de", Label: "德语"},
		{Value: "pt", Label: "葡萄牙语"},
		{Value: "it", Label: "意大利语"},
		{Value: "vi", Label: "越南语"},
		{Value: "id", Label: "印尼语"},
		{Value: "zh-sh", Label: "上海话"},
		{Value: "zh-yue", Label: "广东话"},
		{Value: "zh-ne", Label: "东北话"},
		{Value: "zh-cq", Label: "重庆话"},
		{Value: "zh-sx", Label: "陕西话"},
		{Value: "zh-yn", Label: "云南话"},
		{Value: "zh-nb", Label: "宁波话"},
		{Value: "zh-gs", Label: "甘肃话"},
	}
}

func parseQwen30Languages(raw string) ([]modelcap.Option, error) {
	parts := splitList(raw)
	if len(parts) == 0 {
		return nil, fmt.Errorf("3.0 音色缺少语言: %q", raw)
	}
	out := make([]modelcap.Option, 0, len(parts))
	for _, part := range parts {
		switch part {
		case "中文（普通话）", "中文":
			out = append(out, modelcap.Option{Value: "zh", Label: "中文（普通话）"})
		case "英文", "英语":
			out = append(out, modelcap.Option{Value: "en", Label: "英语"})
		default:
			return nil, fmt.Errorf("3.0 音色语种无法识别: %q", part)
		}
	}
	return out, nil
}

func languageCodeFromValue(value string) (string, error) {
	dash := strings.LastIndexByte(value, '-')
	if dash < 0 {
		return "", fmt.Errorf("音色 value 缺少语言后缀: %q", value)
	}
	tail := value[dash+1:]
	underscore := strings.LastIndexByte(tail, '_')
	if underscore < 0 || underscore == len(tail)-1 {
		return "", fmt.Errorf("音色 value 缺少语言后缀: %q", value)
	}
	suffix := tail[underscore+1:]
	switch suffix {
	case "mx":
		return "es-MX", nil
	case "br":
		return "pt-BR", nil
	}
	if !suffixRe.MatchString(suffix) {
		return "", fmt.Errorf("音色 %q 的语言后缀非法: %q", value, suffix)
	}
	return suffix, nil
}

func parseAge(raw string) (int, error) {
	raw = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), "岁"))
	age, err := strconv.Atoi(raw)
	if err != nil || age <= 0 || age > 120 {
		return 0, fmt.Errorf("年龄非法: %q", raw)
	}
	return age, nil
}

func parseFeatures(blocks []string) (*modelcap.VoiceFeatures, error) {
	features := &modelcap.VoiceFeatures{}
	seen := map[string]bool{}
	for _, block := range blocks {
		rawKey, val, ok := splitField(strings.TrimSpace(block))
		if !ok {
			continue
		}
		key := normalizeKey(rawKey)
		if val != "支持" && val != "不支持" {
			return nil, fmt.Errorf("特性支持取值非法: %q", block)
		}
		on := val == "支持"
		switch key {
		case "ssml":
			features.Ssml = on
			seen["ssml"] = true
		case "指令控制":
			features.Instruction = on
			seen["instruction"] = true
		case "时间戳":
			features.Timestamp = on
			seen["timestamp"] = true
		default:
			return nil, fmt.Errorf("未知特性字段: %q", block)
		}
	}
	if len(seen) != 3 {
		return nil, fmt.Errorf("特性支持字段不完整: %v", blocks)
	}
	return features, nil
}

func buildSystemVoice(table systemTable, row []cellData) (modelcap.VoiceOption, error) {
	info := parseInfoBlocks(cellAt(row, table.Headers, "音色信息", "名称").Blocks)
	value := info["voice参数"]
	name := info["名称"]
	if name == "" {
		name = info["音色名称"]
	}
	if value == "" || name == "" {
		return modelcap.VoiceOption{}, fmt.Errorf("%s/%s 音色缺少 name/voice: %v", table.ModelID, table.Category, info)
	}
	genderRaw := cellText(cellAt(row, table.Headers, "性别"))
	if genderRaw == "" {
		genderRaw = info["性别"]
	}
	gender, err := mapGender(genderRaw)
	if err != nil {
		return modelcap.VoiceOption{}, fmt.Errorf("%s %q: %w", table.ModelID, value, err)
	}
	features, err := parseFeatures(cellAt(row, table.Headers, "特性支持").Blocks)
	if err != nil {
		return modelcap.VoiceOption{}, fmt.Errorf("%s %q: %w", table.ModelID, value, err)
	}
	voice := modelcap.VoiceOption{
		Value:    value,
		Gender:   gender,
		Source:   "system",
		Category: table.Category,
		Features: features,
	}
	for _, preview := range cellAt(row, table.Headers, "试听", "音频试听（右键保存音频）").Previews {
		voice.Previews = append(voice.Previews, modelcap.VoicePreview{Label: preview.Label, URL: preview.URL})
	}
	switch {
	case table.ModelID == model31Plus || (table.ModelID == model31Flash && table.Category == "多语种与方言"):
		prefix := "多语种方言"
		if table.ModelID == model31Plus {
			prefix = "旗舰多语种"
		}
		voice.Label = stripVersionSuffix(name) + "·" + prefix + genderWord(gender)
		voice.Languages = multilingualLanguages()
	case table.ModelID == model31Flash && table.Category == "精品中文":
		traits := splitList(cellText(cellAt(row, table.Headers, "声线特质")))
		if len(traits) == 0 {
			return modelcap.VoiceOption{}, fmt.Errorf("%s %q 缺少声线特质", table.ModelID, value)
		}
		voice.Traits = traits
		voice.Scenes = splitList(cellText(cellAt(row, table.Headers, "适用场景")))
		voice.Label = stripVersionSuffix(name) + "·" + firstTraits(traits, 2) + genderWord(gender)
		languages := []modelcap.Option{{Value: "zh", Label: "中文（普通话）"}}
		if value == "loongbella_v3.1" {
			languages = append(languages, modelcap.Option{Value: "en", Label: "英语"})
		}
		voice.Languages = languages
	case table.ModelID == model31Flash && table.Category == "精品英文":
		accent := cellText(cellAt(row, table.Headers, "口音"))
		if accent == "" {
			return modelcap.VoiceOption{}, fmt.Errorf("%s %q 缺少口音", table.ModelID, value)
		}
		voice.Description = "口音：" + accent
		voice.Label = stripVersionSuffix(name) + "·" + accent
		voice.Languages = []modelcap.Option{{Value: "en", Label: "英语"}}
	case table.ModelID == model31Flash && table.Category == "其他系统":
		traits := splitList(cellText(cellAt(row, table.Headers, "声线特质")))
		if len(traits) == 0 {
			return modelcap.VoiceOption{}, fmt.Errorf("%s %q 缺少声线特质", table.ModelID, value)
		}
		voice.Traits = traits
		voice.Scenes = splitList(cellText(cellAt(row, table.Headers, "适用场景")))
		voice.Label = stripVersionSuffix(name) + "·" + describeTrait(traits[0], gender)
		voice.Languages = []modelcap.Option{{Value: "zh", Label: "中文（普通话）"}}
	case table.ModelID == model31Flash && table.Category == "小语种":
		langLabel := cellText(cellAt(row, table.Headers, "语种"))
		if langLabel == "" {
			return modelcap.VoiceOption{}, fmt.Errorf("%s %q 缺少语种", table.ModelID, value)
		}
		code, err := languageCodeFromValue(value)
		if err != nil {
			return modelcap.VoiceOption{}, err
		}
		voice.Languages = []modelcap.Option{{Value: code, Label: langLabel}}
		if localName := info["本地名称"]; localName != "" && localName != name {
			voice.Description = "本地名称：" + localName
		}
		voice.Label = name + "·" + langLabel + genderWord(gender)
	case table.Category == "系统音色":
		age, err := parseAge(info["年龄"])
		if err != nil {
			return modelcap.VoiceOption{}, fmt.Errorf("%s %q: %w", table.ModelID, value, err)
		}
		voice.Age = age
		trait := strings.TrimSpace(info["特质"])
		if trait != "" {
			voice.Traits = []string{trait}
		}
		sceneRaw := cellText(cellAt(row, table.Headers, "适用场景"))
		scene := sceneRaw
		if i := strings.IndexAny(scene, "（("); i > 0 {
			scene = strings.TrimSpace(scene[:i])
		}
		if scene != "" {
			voice.Scenes = []string{scene}
		}
		desc := describeTrait(trait, gender)
		if desc == "" {
			if scene == "" {
				return modelcap.VoiceOption{}, fmt.Errorf("%s %q 缺少特质与场景", table.ModelID, value)
			}
			desc = scene + genderWord(gender)
		}
		voice.Label = name + "·" + desc
		languages, err := parseQwen30Languages(info["语言"])
		if err != nil {
			return modelcap.VoiceOption{}, fmt.Errorf("%s %q: %w", table.ModelID, value, err)
		}
		voice.Languages = languages
	default:
		return modelcap.VoiceOption{}, fmt.Errorf("未处理的系统音色分组: %s/%s", table.ModelID, table.Category)
	}
	if len(voice.Previews) == 0 {
		return modelcap.VoiceOption{}, fmt.Errorf("%s %q 缺少试听地址", table.ModelID, value)
	}
	return voice, nil
}

/* ------------------------------ 基础音色 Excel ------------------------------ */

type baseRow struct {
	Seq       int
	Name      string
	Value     string
	Suffix    string
	Gender    string
	Age       int
	Trait     string
	Scene     string
	LangCode  string
	LangLabel string
}

func readXLSX(raw []byte, label string) ([]map[string]string, error) {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, fmt.Errorf("%s 不是合法 xlsx: %w", label, err)
	}
	readFile := func(name string) ([]byte, error) {
		for _, f := range zr.File {
			if f.Name != name {
				continue
			}
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			return io.ReadAll(rc)
		}
		return nil, fmt.Errorf("%s 缺少 %s", label, name)
	}
	ssData, err := readFile("xl/sharedStrings.xml")
	if err != nil {
		return nil, err
	}
	var sst struct {
		SI []struct {
			T string `xml:"t"`
			R []struct {
				T string `xml:"t"`
			} `xml:"r"`
		} `xml:"si"`
	}
	if err := xml.Unmarshal(ssData, &sst); err != nil {
		return nil, fmt.Errorf("解析 sharedStrings 失败: %w", err)
	}
	shared := make([]string, len(sst.SI))
	for i, si := range sst.SI {
		var sb strings.Builder
		sb.WriteString(si.T)
		for _, run := range si.R {
			sb.WriteString(run.T)
		}
		shared[i] = sb.String()
	}
	sheetData, err := readFile("xl/worksheets/sheet1.xml")
	if err != nil {
		return nil, err
	}
	var ws struct {
		Rows []struct {
			R     string `xml:"r,attr"`
			Cells []struct {
				Ref    string `xml:"r,attr"`
				Type   string `xml:"t,attr"`
				V      string `xml:"v"`
				Inline struct {
					T string `xml:"t"`
				} `xml:"is"`
			} `xml:"c"`
		} `xml:"sheetData>row"`
	}
	if err := xml.Unmarshal(sheetData, &ws); err != nil {
		return nil, fmt.Errorf("解析 sheet1 失败: %w", err)
	}
	out := make([]map[string]string, 0, len(ws.Rows))
	for _, row := range ws.Rows {
		cells := map[string]string{}
		for _, c := range row.Cells {
			col := columnLetters(c.Ref)
			val := c.V
			switch c.Type {
			case "s":
				idx, err := strconv.Atoi(strings.TrimSpace(c.V))
				if err != nil || idx < 0 || idx >= len(shared) {
					return nil, fmt.Errorf("共享字符串索引非法: %q", c.V)
				}
				val = shared[idx]
			case "inlineStr":
				val = c.Inline.T
			}
			cells[col] = val
		}
		out = append(out, cells)
	}
	return out, nil
}

func columnLetters(ref string) string {
	end := 0
	for end < len(ref) && ref[end] >= 'A' && ref[end] <= 'Z' {
		end++
	}
	return ref[:end]
}

func loadBaseRows(raw []byte, label, modelID string) ([]baseRow, error) {
	rows, err := readXLSX(raw, label)
	if err != nil {
		return nil, err
	}
	if len(rows) != 598 {
		return nil, fmt.Errorf("%s 行数 = %d, want 598（含表头）", label, len(rows))
	}
	wantHeader := map[string]string{
		"A": "序号", "B": "名称", "C": "voice参数", "D": "性别", "E": "年龄",
		"F": "特质", "G": "适用场景", "H": "语种", "I": "预览音频文件名",
	}
	for col, want := range wantHeader {
		if got := strings.TrimSpace(rows[0][col]); got != want {
			return nil, fmt.Errorf("%s 表头 %s = %q, want %q", label, col, got, want)
		}
	}
	out := make([]baseRow, 0, 597)
	seen := map[string]bool{}
	for i, cells := range rows[1:] {
		seq := i + 1
		if got := strings.TrimSpace(cells["A"]); got != strconv.Itoa(seq) {
			return nil, fmt.Errorf("%s 第 %d 行序号 = %q", label, i+2, got)
		}
		name := strings.TrimSpace(cells["B"])
		value := strings.TrimSpace(cells["C"])
		if name == "" || value == "" {
			return nil, fmt.Errorf("%s 第 %d 行缺少名称或 voice 参数", label, i+2)
		}
		if !strings.HasPrefix(value, modelID+"-") {
			return nil, fmt.Errorf("%s 第 %d 行 voice 前缀错误: %q", label, i+2, value)
		}
		suffix := strings.TrimPrefix(value, modelID+"-")
		if suffix == "" || strings.ContainsAny(suffix, " \t") {
			return nil, fmt.Errorf("%s 第 %d 行后缀非法: %q", label, i+2, suffix)
		}
		if seen[value] {
			return nil, fmt.Errorf("%s 第 %d 行 voice 重复: %q", label, i+2, value)
		}
		seen[value] = true
		genderRaw := strings.TrimSpace(cells["D"])
		var gender string
		switch genderRaw {
		case "女":
			gender = "female"
		case "男":
			gender = "male"
		case "不能":
			// 官方 Excel 第 403 条「龙川蓉朔」性别误填“不能”，白名单归为 unknown。
			if seq != 403 || name != "龙川蓉朔" {
				return nil, fmt.Errorf("%s 第 %d 行性别非法: %q", label, i+2, genderRaw)
			}
			gender = "unknown"
		default:
			return nil, fmt.Errorf("%s 第 %d 行性别非法: %q", label, i+2, genderRaw)
		}
		age, err := parseAge(cells["E"])
		if err != nil {
			return nil, fmt.Errorf("%s 第 %d 行: %w", label, i+2, err)
		}
		trait := strings.TrimSpace(cells["F"])
		scene := strings.TrimSpace(cells["G"])
		if trait == "" || scene == "" {
			return nil, fmt.Errorf("%s 第 %d 行缺少特质或适用场景", label, i+2)
		}
		var langCode, langLabel string
		switch strings.TrimSpace(cells["H"]) {
		case "中文":
			langCode, langLabel = "zh", "中文（普通话）"
		case "英文":
			langCode, langLabel = "en", "英语"
		default:
			return nil, fmt.Errorf("%s 第 %d 行语种无法识别: %q", label, i+2, cells["H"])
		}
		out = append(out, baseRow{
			Seq: seq, Name: name, Value: value, Suffix: suffix, Gender: gender, Age: age,
			Trait: trait, Scene: scene, LangCode: langCode, LangLabel: langLabel,
		})
	}
	return out, nil
}

func checkBaseParity(plus, flash []baseRow) error {
	if len(plus) != len(flash) {
		return fmt.Errorf("plus/flash 基础音色数量不一致: %d/%d", len(plus), len(flash))
	}
	for i := range plus {
		p, f := plus[i], flash[i]
		if p.Seq != f.Seq || p.Name != f.Name || p.Suffix != f.Suffix || p.Gender != f.Gender ||
			p.Age != f.Age || p.Trait != f.Trait || p.Scene != f.Scene || p.LangCode != f.LangCode {
			return fmt.Errorf("第 %d 条基础音色 plus/flash 元数据不一致: %+v / %+v", i+1, p, f)
		}
	}
	return nil
}

func baseVoices(rows []baseRow) []modelcap.VoiceOption {
	out := make([]modelcap.VoiceOption, 0, len(rows))
	for _, row := range rows {
		out = append(out, modelcap.VoiceOption{
			Value:     row.Value,
			Label:     row.Name + "·" + describeTrait(row.Trait, row.Gender),
			Gender:    row.Gender,
			Age:       row.Age,
			Traits:    []string{row.Trait},
			Scenes:    []string{row.Scene},
			Languages: []modelcap.Option{{Value: row.LangCode, Label: row.LangLabel}},
			Source:    "base",
			Category:  "基础音色",
		})
	}
	return out
}

/* ------------------------------ 汇总 ------------------------------ */

func buildCatalog(html, plusXLSX, flashXLSX []byte, generatedAt string) (*voicecatalog.Catalog, error) {
	store, err := newFlightStore(html)
	if err != nil {
		return nil, err
	}
	content, err := store.rootContent()
	if err != nil {
		return nil, err
	}
	tables, err := collectSystemTables(store, content)
	if err != nil {
		return nil, err
	}
	gotCounts := map[string]map[string]int{}
	models := map[string]voicecatalog.ModelCatalog{}
	seen := map[string]map[string]bool{}
	for _, table := range tables {
		if _, ok := expectedSystemCounts[table.ModelID]; !ok {
			return nil, fmt.Errorf("页面出现未登记模型: %s", table.ModelID)
		}
		for _, row := range table.Rows {
			voice, err := buildSystemVoice(table, row)
			if err != nil {
				return nil, err
			}
			if seen[table.ModelID] == nil {
				seen[table.ModelID] = map[string]bool{}
			}
			if seen[table.ModelID][voice.Value] {
				return nil, fmt.Errorf("%s 系统音色重复: %s", table.ModelID, voice.Value)
			}
			seen[table.ModelID][voice.Value] = true
			if gotCounts[table.ModelID] == nil {
				gotCounts[table.ModelID] = map[string]int{}
			}
			gotCounts[table.ModelID][table.Category]++
			model := models[table.ModelID]
			model.Voices = append(model.Voices, voice)
			models[table.ModelID] = model
		}
	}
	for modelID, groups := range expectedSystemCounts {
		for category, want := range groups {
			if got := gotCounts[modelID][category]; got != want {
				return nil, fmt.Errorf("%s/%s 系统音色数 = %d, want %d", modelID, category, got, want)
			}
		}
	}
	plusRows, err := loadBaseRows(plusXLSX, "qwen-audio-3.0-tts-plus 基础音色.xlsx", model30Plus)
	if err != nil {
		return nil, err
	}
	flashRows, err := loadBaseRows(flashXLSX, "qwen-audio-3.0-tts-flash 基础音色.xlsx", model30Flash)
	if err != nil {
		return nil, err
	}
	if err := checkBaseParity(plusRows, flashRows); err != nil {
		return nil, err
	}
	for _, item := range []struct {
		modelID string
		rows    []baseRow
	}{
		{model30Plus, plusRows},
		{model30Flash, flashRows},
	} {
		model := models[item.modelID]
		model.Voices = append(model.Voices, baseVoices(item.rows)...)
		models[item.modelID] = model
	}
	for _, modelID := range voicecatalog.ModelIDs() {
		model := models[modelID]
		if len(model.Voices) != expectedTotalCounts[modelID] {
			return nil, fmt.Errorf("%s 音色总数 = %d, want %d", modelID, len(model.Voices), expectedTotalCounts[modelID])
		}
		if model.Voices[0].Value != expectedFirstVoice[modelID] {
			return nil, fmt.Errorf("%s 首项音色 = %q, want %q", modelID, model.Voices[0].Value, expectedFirstVoice[modelID])
		}
		if problems := modelcap.ValidateVoiceOptions(model.Voices); len(problems) > 0 {
			return nil, fmt.Errorf("%s 目录校验失败: %v", modelID, problems)
		}
	}

	hash := sha256.New()
	hash.Write(html)
	hash.Write(plusXLSX)
	hash.Write(flashXLSX)
	return &voicecatalog.Catalog{
		Version:      1,
		GeneratedAt:  generatedAt,
		Source:       sourceURL,
		SourceSha256: hex.EncodeToString(hash.Sum(nil)),
		BaseAudioArchive: voicecatalog.BaseAudioArchive{
			URL:  baseArchiveURL,
			Note: baseArchiveNote,
		},
		Models: models,
	}, nil
}
