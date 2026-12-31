package audiocaption

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// ErrInvalidResult 表示上游结果 JSON 无法识别或缺少必要结构。
var ErrInvalidResult = errors.New("音频标注结果格式无法识别")

type rawSentence struct {
	startMs int64
	endMs   int64
	text    string
	speaker int
	hasSpk  bool
}

// Normalize 把 Qwen-Audio-3.1-Captioner 结果 JSON 校验并归一化为统一结构。
//
// 关键官方字段处理：
//   - speech_segments.start/end 为 MM:SS.cc，相对当前 transcript/window 且可为负；
//   - sentences[].begin_time/end_time 为毫秒，用于补全/校验语音段；
//   - para.speech_mode=无人声 的 speech 条目过滤；
//   - 多声道 transcripts[] 保留 channel_id；
//   - 纯 background 场景允许 speech_globals 缺失/为空；
//   - 所有 segment 夹到 [0, sourceDurationMs] 并过滤 end<=start。
func Normalize(raw []byte, sourceDurationMs int64, modelID string) (*Result, error) {
	var root map[string]any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&root); err != nil || root == nil {
		return nil, fmt.Errorf("%w：不是合法 JSON object", ErrInvalidResult)
	}
	out := &Result{
		ModelID:            strings.TrimSpace(modelID),
		SourceDurationMs:   sourceDurationMs,
		SpeechSegments:     []SpeechSegment{},
		SoundSegments:      []SoundSegment{},
		BackgroundSegments: []BackgroundSegment{},
		Speakers:           []SpeakerProfile{},
	}
	var warnings []string
	addWarning := func(msg string) {
		msg = strings.TrimSpace(msg)
		if msg == "" {
			return
		}
		for _, w := range warnings {
			if w == msg {
				return
			}
		}
		warnings = append(warnings, msg)
	}

	originalMs := int64(0)
	if props, ok := asMap(root["properties"]); ok {
		if v, ok := numberMs(props["original_duration_in_milliseconds"]); ok && v > 0 {
			originalMs = v
		}
	}
	if out.SourceDurationMs <= 0 && originalMs > 0 {
		out.SourceDurationMs = originalMs
	}
	if sourceDurationMs > 0 && originalMs > 0 && abs64(sourceDurationMs-originalMs) > 1000 {
		addWarning(fmt.Sprintf("源音频时长（%dms）与模型返回时长（%dms）不一致，已以源时长为准", sourceDurationMs, originalMs))
	}

	transcripts, ok := asArray(root["transcripts"])
	if !ok || len(transcripts) == 0 {
		return nil, fmt.Errorf("%w：缺少 transcripts", ErrInvalidResult)
	}
	duration := out.SourceDurationMs
	languageSet := map[string]bool{}
	speakerSeen := map[int]bool{}
	clampedNegative := false
	unknownStatus := false

	for ti, item := range transcripts {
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
		channelPtr := func() *int {
			if !hasChannel {
				return nil
			}
			v := channelID
			return &v
		}()
		offsetMs := int64(0)
		for _, key := range []string{"begin_time", "start_time", "offset_time", "offset_ms", "window_start_ms", "begin_time_in_milliseconds"} {
			if v, ok := tr[key]; ok {
				if ms, ok := parseOffsetMs(v); ok {
					offsetMs = ms
					break
				}
			}
		}

		// Captioner 的 sentences 可能是整段原始 JSON 回显，只保留通过校验的短句用于空文本/缺 speech 兜底。
		sentences := usableFallbackSentences(parseSentences(tr["sentences"], offsetMs), duration)

		textObj, textOK := parseTranscriptText(tr["text"])
		if !textOK {
			unknownStatus = true
			addWarning(fmt.Sprintf("第 %d 段 transcript 的 text 无法解析，已跳过", ti+1))
			continue
		}

		// speech_segments：相对 offset，可负；过滤 无人声。
		segments, _ := asArray(textObj["speech_segments"])
		trSpeech := make([]SpeechSegment, 0, len(segments))
		for _, rawSeg := range segments {
			seg, ok := asMap(rawSeg)
			if !ok {
				continue
			}
			startRel, ok1 := parseRelativeTimestamp(seg["start"])
			endRel, ok2 := parseRelativeTimestamp(seg["end"])
			if !ok1 || !ok2 {
				unknownStatus = true
				continue
			}
			para, _ := asMap(seg["para"])
			mode := firstNonEmpty(
				stringValue(seg["speech_mode"]),
				stringValue(para["speech_mode"]),
				stringValue(para["speechMode"]),
			)
			if strings.TrimSpace(mode) == "无人声" {
				continue
			}
			startMs := offsetMs + startRel
			endMs := offsetMs + endRel
			if startMs < 0 {
				clampedNegative = true
				startMs = 0
			}
			if endMs < 0 {
				clampedNegative = true
				endMs = 0
			}
			if duration > 0 {
				if startMs > duration {
					startMs = duration
				}
				if endMs > duration {
					endMs = duration
				}
			}
			if endMs <= startMs {
				continue
			}
			text := stringValue(seg["text"])
			speakers := stringList(seg["speaker"])
			spkIdx := intList(seg["speaker_index"])
			if len(speakers) == 0 && para != nil {
				speakers = stringList(para["speaker"])
			}
			if len(spkIdx) == 0 {
				spkIdx = intList(para["speaker_index"])
			}
			langs := stringList(seg["language"])
			if len(langs) == 0 {
				langs = stringList(seg["languages"])
			}
			for _, l := range langs {
				languageSet[l] = true
			}
			// sentences 补全：空文本用重叠句子补；无 speech 时用句子兜底（见后）。
			if strings.TrimSpace(text) == "" && len(sentences) > 0 {
				for _, sn := range sentences {
					if sn.text != "" && sn.endMs > startMs && sn.startMs < endMs {
						text = sn.text
						if len(spkIdx) == 0 && sn.hasSpk {
							spkIdx = []int{sn.speaker}
						}
						break
					}
				}
			}
			segOut := SpeechSegment{
				StartMs:    startMs,
				EndMs:      endMs,
				Text:       text,
				Language:   langs,
				SpeechMode: mode,
				Speed:      scalarText(para["speed"]),
				Volume:     scalarText(para["volume"]),
				Intonation: scalarText(para["intonation"]),
			}
			if len(speakers) > 0 {
				segOut.SpeakerNames = speakers
			}
			if len(spkIdx) > 0 {
				segOut.SpeakerIndexes = spkIdx
			}
			if channelPtr != nil {
				v := *channelPtr
				segOut.ChannelID = &v
			}
			trSpeech = append(trSpeech, segOut)
		}
		// 没有 speech_segments 但有 sentences：用毫秒句子补全（纯 background 时 sentences 为空）。
		if len(trSpeech) == 0 && len(sentences) > 0 {
			for _, sn := range sentences {
				startMs := sn.startMs
				endMs := sn.endMs
				if startMs < 0 {
					clampedNegative = true
					startMs = 0
				}
				if duration > 0 {
					if startMs > duration {
						startMs = duration
					}
					if endMs > duration {
						endMs = duration
					}
				}
				if endMs <= startMs || strings.TrimSpace(sn.text) == "" {
					continue
				}
				segOut := SpeechSegment{StartMs: startMs, EndMs: endMs, Text: sn.text, SpeechMode: "说话"}
				if sn.hasSpk {
					segOut.SpeakerIndexes = []int{sn.speaker}
				}
				if channelPtr != nil {
					v := *channelPtr
					segOut.ChannelID = &v
				}
				trSpeech = append(trSpeech, segOut)
			}
		}
		out.SpeechSegments = append(out.SpeechSegments, trSpeech...)

		// sound_segments
		sounds, _ := asArray(textObj["sound_segments"])
		for _, rawSeg := range sounds {
			seg, ok := asMap(rawSeg)
			if !ok {
				continue
			}
			startRel, ok1 := parseRelativeTimestamp(firstAny(seg["start_time"], seg["start"]))
			endRel, ok2 := parseRelativeTimestamp(firstAny(seg["end_time"], seg["end"]))
			if !ok1 || !ok2 {
				unknownStatus = true
				continue
			}
			startMs, endMs := offsetMs+startRel, offsetMs+endRel
			startMs, endMs, keep := clampSegment(startMs, endMs, duration)
			if !keep {
				continue
			}
			tags := stringList(firstAny(seg["tag"], seg["tags"]))
			desc := stringValue(seg["description"])
			if desc == "" {
				desc = strings.Join(tags, " / ")
			}
			sound := SoundSegment{StartMs: startMs, EndMs: endMs, Tags: tags, Description: desc}
			if sound.Tags == nil {
				sound.Tags = []string{}
			}
			if channelPtr != nil {
				v := *channelPtr
				sound.ChannelID = &v
			}
			out.SoundSegments = append(out.SoundSegments, sound)
		}

		// background_segments
		backgrounds, _ := asArray(textObj["background_segments"])
		for _, rawSeg := range backgrounds {
			seg, ok := asMap(rawSeg)
			if !ok {
				continue
			}
			startRel, ok1 := parseRelativeTimestamp(firstAny(seg["start_time"], seg["start"]))
			endRel, ok2 := parseRelativeTimestamp(firstAny(seg["end_time"], seg["end"]))
			if !ok1 || !ok2 {
				unknownStatus = true
				continue
			}
			startMs, endMs := offsetMs+startRel, offsetMs+endRel
			startMs, endMs, keep := clampSegment(startMs, endMs, duration)
			if !keep {
				continue
			}
			descs := stringList(firstAny(seg["description"], seg["descriptions"]))
			bg := BackgroundSegment{StartMs: startMs, EndMs: endMs, Descriptions: descs}
			if bg.Descriptions == nil {
				bg.Descriptions = []string{}
			}
			if channelPtr != nil {
				v := *channelPtr
				bg.ChannelID = &v
			}
			out.BackgroundSegments = append(out.BackgroundSegments, bg)
		}

		// speech_globals.speakers（纯 background 允许缺失）
		if globals, ok := asMap(textObj["speech_globals"]); ok {
			if speakersArr, ok := asArray(globals["speakers"]); ok {
				for _, rawSpk := range speakersArr {
					sp, ok := asMap(rawSpk)
					if !ok {
						continue
					}
					idx, hasIdx := intValue(sp["speaker_index"])
					if !hasIdx {
						idx, hasIdx = intValue(sp["speakerIndex"])
					}
					if !hasIdx {
						continue
					}
					if speakerSeen[idx] {
						continue
					}
					speakerSeen[idx] = true
					profile := SpeakerProfile{
						SpeakerIndex: idx,
						Role:         firstNonEmpty(stringValue(sp["role"]), stringValue(sp["identity"])),
						Name:         stringValue(sp["name"]),
						Gender:       firstNonEmpty(stringValue(sp["gender"]), scalarText(sp["gender"])),
						Age:          scalarText(sp["age"]),
						Description:  stringValue(sp["description"]),
					}
					if voice, ok := asMap(sp["voice"]); ok {
						profile.VoiceNature = stringList(voice["nature"])
						profile.VoiceTexture = stringList(voice["texture"])
					}
					out.Speakers = append(out.Speakers, profile)
				}
			}
		}

		// global.scene / global.emotion（跨 transcript 取首个非空字段）
		if globalMap, ok := asMap(textObj["global"]); ok {
			if out.Global == nil {
				out.Global = &Global{}
			}
			if scene, ok := asMap(globalMap["scene"]); ok {
				if out.Global.Scene == nil {
					out.Global.Scene = &Scene{}
				}
				fillIfEmpty(&out.Global.Scene.Description, scene["description"])
				fillStringList(&out.Global.Scene.Format, scene["format"])
				fillStringList(&out.Global.Scene.Topic, scene["topic"])
				fillStringList(&out.Global.Scene.Style, scene["style"])
			}
			if emotion, ok := asMap(globalMap["emotion"]); ok {
				if out.Global.Emotion == nil {
					out.Global.Emotion = &Emotion{}
				}
				fillStringList(&out.Global.Emotion.Overall, emotion["overall"])
				fillFlow(&out.Global.Emotion.Flow, emotion["flow"])
			}
		}
	}

	if clampedNegative {
		addWarning("存在负时间戳或越界时间，已夹紧到 [0, 源时长]")
	}
	if unknownStatus {
		addWarning("部分分段字段无法解析，已跳过")
	}

	sort.SliceStable(out.SpeechSegments, func(i, j int) bool {
		if out.SpeechSegments[i].StartMs != out.SpeechSegments[j].StartMs {
			return out.SpeechSegments[i].StartMs < out.SpeechSegments[j].StartMs
		}
		return out.SpeechSegments[i].EndMs < out.SpeechSegments[j].EndMs
	})
	sort.SliceStable(out.SoundSegments, func(i, j int) bool {
		if out.SoundSegments[i].StartMs != out.SoundSegments[j].StartMs {
			return out.SoundSegments[i].StartMs < out.SoundSegments[j].StartMs
		}
		return out.SoundSegments[i].EndMs < out.SoundSegments[j].EndMs
	})
	sort.SliceStable(out.BackgroundSegments, func(i, j int) bool {
		if out.BackgroundSegments[i].StartMs != out.BackgroundSegments[j].StartMs {
			return out.BackgroundSegments[i].StartMs < out.BackgroundSegments[j].StartMs
		}
		return out.BackgroundSegments[i].EndMs < out.BackgroundSegments[j].EndMs
	})
	sort.SliceStable(out.Speakers, func(i, j int) bool {
		return out.Speakers[i].SpeakerIndex < out.Speakers[j].SpeakerIndex
	})
	// 多声道输入可能让相同内容在每个声道各返回一份（立体声同混音）；按内容+时间去重，保留声道差异事件。
	out.SpeechSegments = dedupeSpeech(out.SpeechSegments)
	out.SoundSegments = dedupeSound(out.SoundSegments)
	out.BackgroundSegments = dedupeBackground(out.BackgroundSegments)
	if len(languageSet) > 0 {
		langs := make([]string, 0, len(languageSet))
		for l := range languageSet {
			langs = append(langs, l)
		}
		sort.Strings(langs)
		out.Language = langs
	}
	if out.SourceDurationMs <= 0 {
		maxEnd := int64(0)
		for _, s := range out.SpeechSegments {
			if s.EndMs > maxEnd {
				maxEnd = s.EndMs
			}
		}
		for _, s := range out.SoundSegments {
			if s.EndMs > maxEnd {
				maxEnd = s.EndMs
			}
		}
		for _, s := range out.BackgroundSegments {
			if s.EndMs > maxEnd {
				maxEnd = s.EndMs
			}
		}
		out.SourceDurationMs = maxEnd
	}
	if len(out.SpeechSegments) == 0 && len(out.SoundSegments) == 0 && len(out.BackgroundSegments) == 0 {
		addWarning("未识别到任何语音/音效/背景事件")
	}
	if out.Global != nil && out.Global.Scene == nil && out.Global.Emotion == nil {
		out.Global = nil
	}
	if len(warnings) > 0 {
		out.Warnings = warnings
	}
	return out, nil
}

func parseTranscriptText(v any) (map[string]any, bool) {
	switch t := v.(type) {
	case map[string]any:
		return t, true
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return map[string]any{}, true
		}
		dec := json.NewDecoder(strings.NewReader(s))
		dec.UseNumber()
		var out map[string]any
		if err := dec.Decode(&out); err == nil && out != nil {
			return out, true
		}
		return nil, false
	}
	return nil, false
}

func parseSentences(v any, offsetMs int64) []rawSentence {
	arr, _ := asArray(v)
	out := make([]rawSentence, 0, len(arr))
	for _, item := range arr {
		m, ok := asMap(item)
		if !ok {
			continue
		}
		startRel, ok1 := numberMs(firstAny(m["begin_time"], m["start_time"], m["start"]))
		endRel, ok2 := numberMs(firstAny(m["end_time"], m["end_time_in_milliseconds"], m["end"]))
		if !ok1 || !ok2 {
			if s, ok := m["begin_time"].(string); ok {
				if v, ok := parseTimestampMs(s); ok {
					startRel, ok1 = v, true
				}
			}
			if s, ok := m["end_time"].(string); ok {
				if v, ok := parseTimestampMs(s); ok {
					endRel, ok2 = v, true
				}
			}
		}
		if !ok1 || !ok2 {
			continue
		}
		start, end := offsetMs+startRel, offsetMs+endRel
		if start < 0 {
			start = 0
		}
		if end < 0 {
			end = 0
		}
		if end <= start {
			continue
		}
		sn := rawSentence{startMs: start, endMs: end, text: stringValue(m["text"])}
		if v, ok := intValue(firstAny(m["speaker_id"], m["speaker"])); ok {
			sn.speaker = v
			sn.hasSpk = true
		}
		out = append(out, sn)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].startMs < out[j].startMs })
	return out
}

func clampSegment(startMs, endMs, duration int64) (int64, int64, bool) {
	if startMs < 0 {
		startMs = 0
	}
	if endMs < 0 {
		endMs = 0
	}
	if duration > 0 {
		if startMs > duration {
			startMs = duration
		}
		if endMs > duration {
			endMs = duration
		}
	}
	if endMs <= startMs {
		return 0, 0, false
	}
	return startMs, endMs, true
}

// parseOffsetMs 解析 transcript 起始偏移（毫秒）。
func parseOffsetMs(v any) (int64, bool) {
	if s, ok := v.(string); ok {
		if strings.Contains(s, ":") {
			return parseTimestampMs(s)
		}
		return numberMs(s)
	}
	return numberMs(v)
}

// parseRelativeTimestamp 解析 speech/sound/background 时间：
//   - MM:SS.cc / HH:MM:SS.cc 字符串（可负，cc 为百分秒）；
//   - 数值：按毫秒；字符串小数：按秒；绝对值 < 1000 的数值按秒（兼容秒制上游）。
func parseRelativeTimestamp(v any) (int64, bool) {
	switch t := v.(type) {
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return 0, false
		}
		if strings.Contains(s, ":") {
			return parseTimestampMs(s)
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, false
		}
		return int64(math.Round(f * 1000)), true
	case json.Number:
		f, err := t.Float64()
		if err != nil {
			return 0, false
		}
		if math.Abs(f) < 1000 {
			return int64(math.Round(f * 1000)), true
		}
		return int64(math.Round(f)), true
	case float64:
		if math.Abs(t) < 1000 {
			return int64(math.Round(t * 1000)), true
		}
		return int64(math.Round(t)), true
	case int:
		return int64(t), true
	case int64:
		return t, true
	}
	return 0, false
}

// parseTimestampMs 解析 MM:SS.cc / HH:MM:SS.cc（可负，cc 为百分秒；小数位按位数折算）。
func parseTimestampMs(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	negative := false
	if strings.HasPrefix(s, "-") {
		negative = true
		s = strings.TrimPrefix(s, "-")
	} else if strings.HasPrefix(s, "+") {
		s = strings.TrimPrefix(s, "+")
	}
	parts := strings.Split(s, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, false
	}
	var hours, minutes int64
	var secPart string
	if len(parts) == 3 {
		h, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
		if err != nil || h < 0 {
			return 0, false
		}
		m, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
		if err != nil || m < 0 {
			return 0, false
		}
		hours, minutes, secPart = h, m, strings.TrimSpace(parts[2])
	} else {
		m, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
		if err != nil || m < 0 {
			return 0, false
		}
		minutes, secPart = m, strings.TrimSpace(parts[1])
	}
	secWholes := secPart
	frac := ""
	if idx := strings.IndexByte(secPart, '.'); idx >= 0 {
		secWholes = secPart[:idx]
		frac = secPart[idx+1:]
	}
	sec, err := strconv.ParseInt(secWholes, 10, 64)
	if err != nil || sec < 0 {
		return 0, false
	}
	var ms int64
	if frac != "" {
		for i := 0; i < len(frac); i++ {
			if frac[i] < '0' || frac[i] > '9' {
				return 0, false
			}
		}
		switch len(frac) {
		case 1:
			ms = int64(frac[0]-'0') * 100
		case 2:
			ms = int64(frac[0]-'0')*100 + int64(frac[1]-'0')*10
		default:
			ms = int64(frac[0]-'0')*100 + int64(frac[1]-'0')*10 + int64(frac[2]-'0')
		}
	}
	total := ((hours*60+minutes)*60+sec)*1000 + ms
	if negative {
		total = -total
	}
	return total, true
}

// numberMs 把毫秒数值字段解析为 int64（支持 json.Number/float/字符串）。
func numberMs(v any) (int64, bool) {
	switch t := v.(type) {
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i, true
		}
		if f, err := t.Float64(); err == nil {
			return int64(math.Round(f)), true
		}
	case float64:
		return int64(math.Round(t)), true
	case int:
		return int64(t), true
	case int64:
		return t, true
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return 0, false
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return int64(math.Round(f)), true
		}
	}
	return 0, false
}

func asMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func asArray(v any) ([]any, bool) {
	a, ok := v.([]any)
	return a, ok
}

func stringValue(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case nil:
		return ""
	}
	return ""
}

func scalarText(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(t)
	case json.Number:
		return t.String()
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case bool:
		if t {
			return "true"
		}
		return "false"
	}
	return ""
}

func stringList(v any) []string {
	switch t := v.(type) {
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if s := scalarText(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	case []string:
		out := make([]string, 0, len(t))
		for _, s := range t {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return nil
		}
		return []string{s}
	default:
		if v == nil {
			return nil
		}
		if s := scalarText(v); s != "" {
			return []string{s}
		}
	}
	return nil
}

func intList(v any) []int {
	switch t := v.(type) {
	case []any:
		out := make([]int, 0, len(t))
		for _, item := range t {
			if n, ok := intValue(item); ok {
				out = append(out, n)
			}
		}
		return out
	case []int:
		return append([]int(nil), t...)
	default:
		if n, ok := intValue(v); ok {
			return []int{n}
		}
	}
	return nil
}

func intValue(v any) (int, bool) {
	switch t := v.(type) {
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return int(i), true
		}
		if f, err := t.Float64(); err == nil {
			return int(f), true
		}
	case float64:
		return int(t), true
	case int:
		return t, true
	case int64:
		return int(t), true
	case string:
		s := strings.TrimSpace(t)
		if i, err := strconv.Atoi(s); err == nil {
			return i, true
		}
		if strings.HasPrefix(strings.ToLower(s), "spk_") {
			if i, err := strconv.Atoi(s[4:]); err == nil {
				return i, true
			}
		}
	}
	return 0, false
}

func firstAny(values ...any) any {
	for _, v := range values {
		if v != nil {
			return v
		}
	}
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func fillIfEmpty(dst *string, v any) {
	if strings.TrimSpace(*dst) == "" {
		if s := stringValue(v); s != "" {
			*dst = s
		}
	}
}

func fillStringList(dst *[]string, v any) {
	if len(*dst) > 0 || v == nil {
		return
	}
	if list := stringList(v); len(list) > 0 {
		*dst = list
	}
}

// fillFlow 归一化官方 emotion.flow（[[阶段标题, 变化描述], ...]）；兼容单字符串/扁平数组。
func fillFlow(dst *[][]string, v any) {
	if len(*dst) > 0 || v == nil {
		return
	}
	var stages [][]string
	appendStage := func(raw any) {
		parts := stringList(raw)
		if len(parts) > 0 {
			stages = append(stages, parts)
		}
	}
	switch t := v.(type) {
	case []any:
		for _, item := range t {
			appendStage(item)
		}
	default:
		appendStage(v)
	}
	if len(stages) > 0 {
		*dst = stages
	}
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// usableFallbackSentences 过滤疑似整段原始 JSON/超长/覆盖全音频的伪 sentences，仅保留可用短句兜底。
func usableFallbackSentences(items []rawSentence, duration int64) []rawSentence {
	out := make([]rawSentence, 0, len(items))
	for _, sn := range items {
		text := strings.TrimSpace(sn.text)
		if text == "" || len(text) > 500 || strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[") {
			continue
		}
		if strings.Contains(text, "\"speech_segments\"") || strings.Contains(text, "\"sound_segments\"") || strings.Contains(text, "\"background_segments\"") {
			continue
		}
		if duration > 5000 && sn.startMs <= 0 && sn.endMs >= duration {
			continue
		}
		out = append(out, sn)
	}
	return out
}

func dedupeSpeech(items []SpeechSegment) []SpeechSegment {
	seen := map[string]bool{}
	out := make([]SpeechSegment, 0, len(items))
	for _, s := range items {
		key := fmt.Sprintf("%d|%d|%s|%s|%v|%v", s.StartMs, s.EndMs, s.Text, s.SpeechMode, s.SpeakerNames, s.SpeakerIndexes)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
	}
	return out
}

func dedupeSound(items []SoundSegment) []SoundSegment {
	seen := map[string]bool{}
	out := make([]SoundSegment, 0, len(items))
	for _, s := range items {
		key := fmt.Sprintf("%d|%d|%v|%s", s.StartMs, s.EndMs, s.Tags, s.Description)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
	}
	return out
}

func dedupeBackground(items []BackgroundSegment) []BackgroundSegment {
	seen := map[string]bool{}
	out := make([]BackgroundSegment, 0, len(items))
	for _, s := range items {
		key := fmt.Sprintf("%d|%d|%v", s.StartMs, s.EndMs, s.Descriptions)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
	}
	return out
}
