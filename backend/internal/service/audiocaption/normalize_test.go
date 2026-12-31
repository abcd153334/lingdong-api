package audiocaption

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestNormalizeOfficialShape(t *testing.T) {
	raw := []byte(`{
		"properties": {"original_duration_in_milliseconds": 12000},
		"transcripts": [{
			"channel_id": 1,
			"begin_time": 1000,
			"sentences": [
				{"begin_time": 100, "end_time": 1600, "text": "大家好", "speaker_id": 0},
				{"begin_time": 2000, "end_time": 3200, "text": "欢迎收听"}
			],
			"text": {
				"speech_segments": [
					{"start": "-00:00.20", "end": "00:01.50", "text": "", "speech_mode": "说话", "para": {"speed": "1.0", "volume": "50", "intonation": "平", "speaker": ["张三"], "speaker_index": [1]}, "language": ["zh"]},
					{"start": "00:01.00", "end": "00:02.00", "text": "（音乐）", "para": {"speech_mode": "无人声"}}
				],
				"sound_segments": [
					{"start_time": "00:02.00", "end_time": "00:03.50", "tag": ["掌声"], "description": "观众鼓掌"}
				],
				"background_segments": [
					{"start_time": "00:00.00", "end_time": "00:12.00", "description": ["室内背景"]}
				],
				"speech_globals": {
					"speakers": [
						{"speaker_index": 1, "role": "主持人", "name": "张三", "gender": "男", "age": 30, "description": "男声", "voice": {"nature": ["明亮"], "texture": ["圆润"]}}
					]
				},
				"global": {
					"scene": {"description": "演播室", "format": ["访谈"], "topic": ["新闻", "时事"], "style": ["轻松"]},
					"emotion": {"overall": ["积极"], "flow": [["开场", "语气轻松"], ["结尾", "趋于平稳"]]}
				}
			}
		}]
	}`)
	res, err := Normalize(raw, 0, "qwen-audio-3.1-captioner")
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if res.SourceDurationMs != 12000 {
		t.Fatalf("sourceDurationMs = %d, want 12000", res.SourceDurationMs)
	}
	if len(res.SpeechSegments) != 1 {
		t.Fatalf("speechSegments = %d, want 1（无人声应被过滤）: %+v", len(res.SpeechSegments), res.SpeechSegments)
	}
	seg := res.SpeechSegments[0]
	if seg.StartMs != 800 || seg.EndMs != 2500 {
		t.Fatalf("speech segment 时间 = [%d,%d], want [800,2500]", seg.StartMs, seg.EndMs)
	}
	if seg.Text != "大家好" {
		t.Fatalf("空文本应由重叠 sentence 补全，实际 %q", seg.Text)
	}
	if seg.ChannelID == nil || *seg.ChannelID != 1 {
		t.Fatalf("channelId 丢失: %+v", seg.ChannelID)
	}
	if len(seg.SpeakerIndexes) != 1 || seg.SpeakerIndexes[0] != 1 {
		t.Fatalf("speakerIndexes = %v", seg.SpeakerIndexes)
	}
	if len(res.SoundSegments) != 1 || res.SoundSegments[0].StartMs != 3000 || res.SoundSegments[0].EndMs != 4500 {
		t.Fatalf("soundSegments = %+v", res.SoundSegments)
	}
	if len(res.BackgroundSegments) != 1 || res.BackgroundSegments[0].EndMs != 12000 {
		t.Fatalf("backgroundSegments = %+v", res.BackgroundSegments)
	}
	if len(res.Speakers) != 1 || res.Speakers[0].Name != "张三" || res.Speakers[0].Age != "30" {
		t.Fatalf("speakers = %+v", res.Speakers)
	}
	if res.Global == nil || res.Global.Scene == nil || res.Global.Scene.Description != "演播室" ||
		len(res.Global.Scene.Format) != 1 || res.Global.Scene.Format[0] != "访谈" ||
		len(res.Global.Scene.Topic) != 2 || len(res.Global.Scene.Style) != 1 ||
		res.Global.Emotion == nil || len(res.Global.Emotion.Overall) != 1 || res.Global.Emotion.Overall[0] != "积极" ||
		len(res.Global.Emotion.Flow) != 2 || len(res.Global.Emotion.Flow[0]) != 2 || res.Global.Emotion.Flow[1][1] != "趋于平稳" {
		t.Fatalf("global = %+v", res.Global)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("不应有 warning: %v", res.Warnings)
	}
}

func TestNormalizeIgnoresGarbageSentences(t *testing.T) {
	raw := []byte(`{"properties":{"original_duration_in_milliseconds":240600},"transcripts":[{
		"channel_id":0,
		"sentences":[
			{"begin_time":0,"end_time":240600,"text":"{\"sound_segments\": [], \"speech_segments\": [{\"text\":\"原始JSON\"}]}"}
		],
		"text":{"speech_segments":[{"start":"00:00.00","end":"00:03.00","text":"","para":{"speaker_index":["SPK_0"]}}]}
	}]}`)
	res, err := Normalize(raw, 0, "m")
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if len(res.SpeechSegments) != 1 {
		t.Fatalf("speechSegments = %+v", res.SpeechSegments)
	}
	if res.SpeechSegments[0].Text != "" {
		t.Fatalf("整段 JSON 伪 sentences 不得补全 speech 文本，实际 %q", res.SpeechSegments[0].Text)
	}
	encoded, _ := json.Marshal(res)
	if strings.Contains(string(encoded), "\"sentences\"") {
		t.Fatalf("归一化结果不应再输出 sentences: %s", encoded)
	}
}

func TestNormalizeSentencesFallback(t *testing.T) {
	raw := []byte(`{"transcripts":[{"sentences":[{"begin_time":200,"end_time":1200,"text":"第一句","speaker_id":2},{"begin_time":1500,"end_time":2500,"text":"第二句"}],"text":{}}]}`)
	res, err := Normalize(raw, 3000, "m")
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if len(res.SpeechSegments) != 2 {
		t.Fatalf("speechSegments = %d, want 2", len(res.SpeechSegments))
	}
	if res.SpeechSegments[0].StartMs != 200 || res.SpeechSegments[0].EndMs != 1200 || res.SpeechSegments[0].Text != "第一句" {
		t.Fatalf("seg0 = %+v", res.SpeechSegments[0])
	}
	if len(res.SpeechSegments[0].SpeakerIndexes) != 1 || res.SpeechSegments[0].SpeakerIndexes[0] != 2 {
		t.Fatalf("seg0 speaker = %v", res.SpeechSegments[0].SpeakerIndexes)
	}
}

func TestNormalizeBackgroundOnlyWithoutSpeechGlobals(t *testing.T) {
	raw := []byte(`{"transcripts":[{"text":{"background_segments":[{"start_time":"00:00.00","end_time":"00:05.00","descriptions":["雨声","风声"]}]}}]}`)
	res, err := Normalize(raw, 5000, "m")
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if len(res.SpeechSegments) != 0 {
		t.Fatalf("speechSegments = %d, want 0", len(res.SpeechSegments))
	}
	if len(res.BackgroundSegments) != 1 || len(res.BackgroundSegments[0].Descriptions) != 2 {
		t.Fatalf("backgroundSegments = %+v", res.BackgroundSegments)
	}
	if len(res.Speakers) != 0 || len(res.Warnings) != 0 {
		t.Fatalf("speakers=%v warnings=%v", res.Speakers, res.Warnings)
	}
}

func TestNormalizeMultiChannelDeduplicatesIdenticalEvents(t *testing.T) {
	raw := []byte(`{"properties":{"original_duration_in_milliseconds":6000},"transcripts":[
		{"channel_id":0,"text":{"speech_segments":[{"start":"00:00.00","end":"00:02.00","text":"同一句","para":{"speaker_index":["SPK_0"]}}],"background_segments":[{"start_time":"00:00.00","end_time":"00:06.00","description":["背景音乐"]}]}},
		{"channel_id":1,"text":{"speech_segments":[{"start":"00:00.00","end":"00:02.00","text":"同一句","para":{"speaker_index":["SPK_0"]}}],"background_segments":[{"start_time":"00:00.00","end_time":"00:06.00","description":["背景音乐"]}]}}
	]}`)
	res, err := Normalize(raw, 6000, "m")
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if len(res.SpeechSegments) != 1 || len(res.BackgroundSegments) != 1 {
		t.Fatalf("多声道相同内容应去重：speech=%+v background=%+v", res.SpeechSegments, res.BackgroundSegments)
	}
}

func TestNormalizeClampsAndWarns(t *testing.T) {
	raw := []byte(`{"properties":{"original_duration_in_milliseconds":9000},"transcripts":[{"text":{"speech_segments":[{"start":"-00:01.00","end":"00:12.00","text":"越界"}]}}]}`)
	res, err := Normalize(raw, 5000, "m")
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if res.SourceDurationMs != 5000 {
		t.Fatalf("sourceDurationMs = %d, want 5000", res.SourceDurationMs)
	}
	if len(res.SpeechSegments) != 1 || res.SpeechSegments[0].StartMs != 0 || res.SpeechSegments[0].EndMs != 5000 {
		t.Fatalf("应夹紧到 [0,5000]: %+v", res.SpeechSegments)
	}
	if len(res.Warnings) == 0 {
		t.Fatalf("应产生时长不一致/越界 warning")
	}
}

func TestNormalizeTextAsJSONString(t *testing.T) {
	inner := `{"speech_segments":[{"start":"00:00.00","end":"00:01.00","text":"你好"}]}`
	raw := []byte(`{"transcripts":[{"text":` + mustQuote(inner) + `}]}`)
	res, err := Normalize(raw, 2000, "m")
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if len(res.SpeechSegments) != 1 || res.SpeechSegments[0].Text != "你好" || res.SpeechSegments[0].EndMs != 1000 {
		t.Fatalf("speechSegments = %+v", res.SpeechSegments)
	}
}

func mustQuote(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

func TestNormalizeInvalid(t *testing.T) {
	for _, raw := range []string{`not json`, `{}`, `{"transcripts":[]}`, `[]`} {
		if _, err := Normalize([]byte(raw), 1000, "m"); !errors.Is(err, ErrInvalidResult) {
			t.Fatalf("Normalize(%s) err = %v, want ErrInvalidResult", raw, err)
		}
	}
}

func TestResultJSONShape(t *testing.T) {
	res := &Result{ModelID: "m", SourceDurationMs: 1, SpeechSegments: []SpeechSegment{}, SoundSegments: []SoundSegment{}, BackgroundSegments: []BackgroundSegment{}, Speakers: []SpeakerProfile{}}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{"modelId", "sourceDurationMs", "speechSegments", "soundSegments", "backgroundSegments", "speakers"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("缺少共享契约字段 %q: %s", key, raw)
		}
	}
}
