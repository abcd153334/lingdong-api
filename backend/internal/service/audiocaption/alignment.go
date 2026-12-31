package audiocaption

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// alignmentUpstreamModel 是画布句级对齐使用的 Qwen-Audio Filetrans 模型
// （与 qwen-audio 适配器默认值同源，不进入模型能力/管理台）。
const alignmentUpstreamModel = "qwen-audio-3.1-asr-flash-filetrans"

// NormalizeAlignment 把 Qwen-Audio-ASR-Filetrans 结果 JSON 归一化为句级/词级时间轴。
//
// 官方结构：
//   - transcripts[].channel_id 保留声道；
//   - sentences[].begin_time/end_time（毫秒）+ text + words[]；
//   - words[].begin_time/end_time/text/punctuation；
//   - 所有时间夹紧到 [0, sourceDurationMs]，过滤空文本/无效区间，按时间排序去重。
func NormalizeAlignment(raw []byte, sourceDurationMs int64, modelID string) (*AudioAlignmentResult, error) {
	var root map[string]any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&root); err != nil || root == nil {
		return nil, fmt.Errorf("%w：不是合法 JSON object", ErrInvalidResult)
	}
	transcripts, ok := asArray(root["transcripts"])
	if !ok || len(transcripts) == 0 {
		return nil, fmt.Errorf("%w：缺少 transcripts", ErrInvalidResult)
	}
	out := &AudioAlignmentResult{
		ModelID:   strings.TrimSpace(modelID),
		Sentences: []AudioAlignmentSentence{},
	}
	languageSet := map[string]bool{}
	clamped := false
	for _, item := range transcripts {
		tr, ok := asMap(item)
		if !ok {
			continue
		}
		channelID := 0
		hasChannel := false
		if v, ok := intValue(tr["channel_id"]); ok {
			channelID = v
			hasChannel = true
		}
		for _, key := range []string{"language", "languages"} {
			for _, l := range stringList(tr[key]) {
				languageSet[l] = true
			}
		}
		sentences, _ := asArray(tr["sentences"])
		for _, rawSentence := range sentences {
			sn, ok := asMap(rawSentence)
			if !ok {
				continue
			}
			startRaw, ok1 := parseAlignmentTimeMs(firstAny(sn["begin_time"], sn["start_time"], sn["start"]))
			endRaw, ok2 := parseAlignmentTimeMs(firstAny(sn["end_time"], sn["end_time_in_milliseconds"], sn["end"]))
			if !ok1 || !ok2 {
				continue
			}
			startMs, endMs, keep, didClamp := clampAlignmentRange(startRaw, endRaw, sourceDurationMs)
			if didClamp {
				clamped = true
			}
			if !keep {
				continue
			}
			text := stringValue(sn["text"])
			if text == "" {
				continue
			}
			sentence := AudioAlignmentSentence{
				StartMs: startMs,
				EndMs:   endMs,
				Text:    text,
				Words:   []AudioAlignmentWord{},
			}
			if hasChannel {
				v := channelID
				sentence.ChannelID = &v
			}
			if words, ok := asArray(sn["words"]); ok {
				for _, rawWord := range words {
					wm, ok := asMap(rawWord)
					if !ok {
						continue
					}
					wStartRaw, ok1 := parseAlignmentTimeMs(firstAny(wm["begin_time"], wm["start_time"], wm["start"]))
					wEndRaw, ok2 := parseAlignmentTimeMs(firstAny(wm["end_time"], wm["end_time_in_milliseconds"], wm["end"]))
					if !ok1 || !ok2 {
						continue
					}
					wStart, wEnd, wKeep, wClamp := clampAlignmentRange(wStartRaw, wEndRaw, sourceDurationMs)
					if wClamp {
						clamped = true
					}
					if !wKeep {
						continue
					}
					wText := stringValue(wm["text"])
					punct := stringValue(wm["punctuation"])
					if wText == "" && punct == "" {
						continue
					}
					sentence.Words = append(sentence.Words, AudioAlignmentWord{
						StartMs:     wStart,
						EndMs:       wEnd,
						Text:        wText,
						Punctuation: punct,
					})
				}
			}
			out.Sentences = append(out.Sentences, sentence)
		}
	}
	sort.SliceStable(out.Sentences, func(i, j int) bool {
		if out.Sentences[i].StartMs != out.Sentences[j].StartMs {
			return out.Sentences[i].StartMs < out.Sentences[j].StartMs
		}
		return out.Sentences[i].EndMs < out.Sentences[j].EndMs
	})
	// 按声道去重（同声道同时间同文本只保留一条；不同声道分别保留）。
	out.Sentences = dedupeAlignmentSentences(out.Sentences)
	if clamped {
		out.Warnings = []string{"存在负时间戳或越界时间，已夹紧到 [0, 源时长]"}
	}
	if len(languageSet) > 0 {
		langs := make([]string, 0, len(languageSet))
		for l := range languageSet {
			langs = append(langs, l)
		}
		sort.Strings(langs)
		out.Language = langs
	}
	return out, nil
}

func parseAlignmentTimeMs(v any) (int64, bool) {
	if ms, ok := numberMs(v); ok {
		return ms, true
	}
	if s, ok := v.(string); ok && strings.Contains(s, ":") {
		return parseTimestampMs(s)
	}
	return 0, false
}

func clampAlignmentRange(startMs, endMs, limit int64) (int64, int64, bool, bool) {
	clamped := false
	if startMs < 0 {
		startMs = 0
		clamped = true
	}
	if endMs < 0 {
		endMs = 0
		clamped = true
	}
	if limit > 0 {
		if startMs > limit {
			startMs = limit
			clamped = true
		}
		if endMs > limit {
			endMs = limit
			clamped = true
		}
	}
	if endMs <= startMs {
		return 0, 0, false, clamped
	}
	return startMs, endMs, true, clamped
}

func alignmentChannelKey(channelID *int) int {
	if channelID == nil {
		return -1
	}
	return *channelID
}

func dedupeAlignmentSentences(items []AudioAlignmentSentence) []AudioAlignmentSentence {
	seen := map[string]bool{}
	out := make([]AudioAlignmentSentence, 0, len(items))
	for _, s := range items {
		key := fmt.Sprintf("%d|%d|%d|%s", alignmentChannelKey(s.ChannelID), s.StartMs, s.EndMs, s.Text)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
	}
	return out
}

// NeedsAlignment 判断 Captioner 结果是否需要再跑 ASR 句级对齐。
//
// 只在平台 Go 侧实现一处（单一真相）：
//   - 无 speech（纯音乐/仅背景）→ false；
//   - 任一 speech 文本按句末标点 `。！？!?` 切分后有效句数 >1 → true；
//   - maxSeconds > 0 时任一 speech 时长 > maxSeconds → true；
//   - 同声道重叠 >200ms 或重复文本 → true；
//   - 其余（已逐句、单句、≤max、无重叠）→ false。
func NeedsAlignment(res *Result, maxSeconds int) bool {
	if res == nil || len(res.SpeechSegments) == 0 {
		return false
	}
	maxMs := int64(0)
	if maxSeconds > 0 {
		maxMs = int64(maxSeconds) * 1000
	}
	type span struct {
		start int64
		end   int64
		text  string
	}
	byChannel := map[int][]span{}
	seenText := map[string]bool{}
	for _, seg := range res.SpeechSegments {
		if countSentenceParts(seg.Text) > 1 {
			return true
		}
		if maxMs > 0 && seg.EndMs-seg.StartMs > maxMs {
			return true
		}
		channel := alignmentChannelKey(seg.ChannelID)
		text := strings.TrimSpace(seg.Text)
		if text != "" {
			if seenText[text] {
				return true
			}
			seenText[text] = true
		}
		byChannel[channel] = append(byChannel[channel], span{start: seg.StartMs, end: seg.EndMs, text: text})
	}
	for _, spans := range byChannel {
		sort.SliceStable(spans, func(i, j int) bool {
			if spans[i].start != spans[j].start {
				return spans[i].start < spans[j].start
			}
			return spans[i].end < spans[j].end
		})
		maxEnd := int64(0)
		hasPrev := false
		for _, sp := range spans {
			if hasPrev && sp.start < maxEnd {
				overlap := maxEnd - sp.start
				if sp.end < maxEnd {
					overlap = sp.end - sp.start
				}
				if overlap > 200 {
					return true
				}
			}
			if !hasPrev || sp.end > maxEnd {
				maxEnd = sp.end
				hasPrev = true
			}
		}
	}
	return false
}

// countSentenceParts 统计按句末标点切分后的有效句数（只含标点/空白的碎片不计）。
func countSentenceParts(text string) int {
	parts := strings.FieldsFunc(text, func(r rune) bool {
		switch r {
		case '。', '！', '？', '!', '?':
			return true
		}
		return false
	})
	count := 0
	for _, part := range parts {
		if hasMeaningfulRune(part) {
			count++
		}
	}
	return count
}

func hasMeaningfulRune(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}
