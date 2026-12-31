package audiocaption

import (
	"encoding/json"
	"strings"
	"testing"

	"lingdong-api/internal/model"
)

func TestNormalizeAlignmentOfficialShape(t *testing.T) {
	raw := []byte(`{
		"transcripts": [
			{
				"channel_id": 0,
				"language": "zh",
				"sentences": [
					{"begin_time": -100, "end_time": 10, "text": "负时间", "words": []},
					{"begin_time": 1000, "end_time": 2500, "text": "你好世界", "words": [
						{"begin_time": 1000, "end_time": 1500, "text": "你好", "punctuation": ""},
						{"begin_time": 1500, "end_time": 2400, "text": "世界", "punctuation": "。"}
					]},
					{"begin_time": 3000, "end_time": 4000, "text": "", "words": []},
					{"begin_time": 5000, "end_time": 4000, "text": "无效", "words": []},
					{"begin_time": 4000, "end_time": 9000, "text": "越界", "words": []}
				]
			},
			{
				"channel_id": 1,
				"sentences": [
					{"begin_time": 1000, "end_time": 2500, "text": "你好世界", "words": []},
					{"begin_time": 1000, "end_time": 2500, "text": "你好世界", "words": []}
				]
			}
		]
	}`)
	res, err := NormalizeAlignment(raw, 6000, "qwen-audio-3.1-asr-flash-filetrans")
	if err != nil {
		t.Fatalf("NormalizeAlignment: %v", err)
	}
	if res.ModelID != "qwen-audio-3.1-asr-flash-filetrans" {
		t.Fatalf("modelId = %q", res.ModelID)
	}
	if len(res.Sentences) != 4 {
		t.Fatalf("sentences = %d, want 4: %+v", len(res.Sentences), res.Sentences)
	}
	// 排序后：0..10、1000..2500（ch0）、1000..2500（ch1）、4000..6000。
	if res.Sentences[0].StartMs != 0 || res.Sentences[0].EndMs != 10 {
		t.Fatalf("负时间应夹紧到 0: %+v", res.Sentences[0])
	}
	if res.Sentences[0].ChannelID == nil || *res.Sentences[0].ChannelID != 0 {
		t.Fatalf("channelId 丢失: %+v", res.Sentences[0].ChannelID)
	}
	second := res.Sentences[1]
	if second.StartMs != 1000 || second.EndMs != 2500 || second.Text != "你好世界" {
		t.Fatalf("第二句错误: %+v", second)
	}
	if len(second.Words) != 2 || second.Words[1].Text != "世界" || second.Words[1].Punctuation != "。" {
		t.Fatalf("words 错误: %+v", second.Words)
	}
	if len(second.Words[0].Punctuation) != 0 {
		t.Fatalf("空标点不应保留: %+v", second.Words[0])
	}
	// 同声道重复去重、不同声道分别保留。
	if res.Sentences[2].ChannelID == nil || *res.Sentences[2].ChannelID != 1 {
		t.Fatalf("不同声道应保留: %+v", res.Sentences[2])
	}
	last := res.Sentences[3]
	if last.StartMs != 4000 || last.EndMs != 6000 {
		t.Fatalf("越界时间应夹紧到源时长: %+v", last)
	}
	if len(res.Warnings) == 0 {
		t.Fatal("夹紧后应有告警")
	}
	if len(res.Language) != 1 || res.Language[0] != "zh" {
		t.Fatalf("language = %v", res.Language)
	}
}

func TestNormalizeAlignmentInvalid(t *testing.T) {
	if _, err := NormalizeAlignment([]byte("not-json"), 1000, "m"); err == nil {
		t.Fatal("非法 JSON 应报错")
	}
	if _, err := NormalizeAlignment([]byte(`{"transcripts":[]}`), 1000, "m"); err == nil {
		t.Fatal("缺少 transcripts 应报错")
	}
	// 句子全被过滤时返回空句子列表（由 worker 判 audio_alignment_missing）。
	res, err := NormalizeAlignment([]byte(`{"transcripts":[{"channel_id":0,"sentences":[]}]}`), 1000, "m")
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(res.Sentences) != 0 {
		t.Fatalf("sentences = %+v", res.Sentences)
	}
}

func TestNeedsAlignment(t *testing.T) {
	ch := func(v int) *int { return &v }
	cases := []struct {
		name       string
		segments   []SpeechSegment
		maxSeconds int
		want       bool
	}{
		{name: "no speech (纯音乐)", segments: nil, maxSeconds: 15, want: false},
		{name: "单句且不超 max", segments: []SpeechSegment{{StartMs: 1000, EndMs: 4000, Text: "你好。", ChannelID: ch(0)}}, maxSeconds: 15, want: false},
		{name: "多句触发", segments: []SpeechSegment{{StartMs: 1000, EndMs: 4000, Text: "你好。世界。", ChannelID: ch(0)}}, maxSeconds: 15, want: true},
		{name: "连续标点不算多句", segments: []SpeechSegment{{StartMs: 1000, EndMs: 4000, Text: "你好！！", ChannelID: ch(0)}}, maxSeconds: 15, want: false},
		{name: "超长触发", segments: []SpeechSegment{{StartMs: 0, EndMs: 16000, Text: "你好", ChannelID: ch(0)}}, maxSeconds: 15, want: true},
		{name: "等于 max 不触发", segments: []SpeechSegment{{StartMs: 0, EndMs: 15000, Text: "你好", ChannelID: ch(0)}}, maxSeconds: 15, want: false},
		{name: "max<=0 不因超长触发", segments: []SpeechSegment{{StartMs: 0, EndMs: 20000, Text: "你好", ChannelID: ch(0)}}, maxSeconds: 0, want: false},
		{name: "max<=0 仍因多句触发", segments: []SpeechSegment{{StartMs: 0, EndMs: 2000, Text: "你好。世界。", ChannelID: ch(0)}}, maxSeconds: 0, want: true},
		{name: "同声道重叠>200ms", segments: []SpeechSegment{
			{StartMs: 0, EndMs: 3000, Text: "甲", ChannelID: ch(0)},
			{StartMs: 2500, EndMs: 5000, Text: "乙", ChannelID: ch(0)},
		}, maxSeconds: 15, want: true},
		{name: "同声道重叠<=200ms 不触发", segments: []SpeechSegment{
			{StartMs: 0, EndMs: 3000, Text: "甲", ChannelID: ch(0)},
			{StartMs: 2900, EndMs: 5000, Text: "乙", ChannelID: ch(0)},
		}, maxSeconds: 15, want: false},
		{name: "不同声道重叠不触发", segments: []SpeechSegment{
			{StartMs: 0, EndMs: 3000, Text: "甲", ChannelID: ch(0)},
			{StartMs: 2500, EndMs: 5000, Text: "乙", ChannelID: ch(1)},
		}, maxSeconds: 15, want: false},
		{name: "同声道重复文本", segments: []SpeechSegment{
			{StartMs: 0, EndMs: 1000, Text: "你好", ChannelID: ch(0)},
			{StartMs: 2000, EndMs: 3000, Text: "你好", ChannelID: ch(0)},
		}, maxSeconds: 15, want: true},
		{name: "重复文本（跨声道）也触发", segments: []SpeechSegment{
			{StartMs: 0, EndMs: 1000, Text: "你好", ChannelID: ch(0)},
			{StartMs: 2000, EndMs: 3000, Text: "你好", ChannelID: ch(1)},
		}, maxSeconds: 15, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := NeedsAlignment(&Result{SpeechSegments: tc.segments}, tc.maxSeconds)
			if got != tc.want {
				t.Fatalf("NeedsAlignment = %v, want %v", got, tc.want)
			}
		})
	}
	if NeedsAlignment(nil, 15) {
		t.Fatal("nil result 应为 false")
	}
}

func TestViewIncludesAlignmentFields(t *testing.T) {
	ch := 0
	res := Result{
		ModelID:          "m",
		SourceDurationMs: 5000,
		AlignmentStatus:  model.AudioCaptionAlignmentSucceeded,
		Alignment: &AudioAlignmentResult{
			ModelID: "qwen-audio-3.1-asr-flash-filetrans",
			Sentences: []AudioAlignmentSentence{{
				StartMs: 0, EndMs: 1000, Text: "你好", ChannelID: &ch,
				Words: []AudioAlignmentWord{{StartMs: 0, EndMs: 1000, Text: "你好"}},
			}},
		},
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	view := View(model.AudioCaptionTask{ID: "task-1", Status: model.AudioCaptionStatusSucceeded, ResultJSON: model.JSON(raw)})
	if view.Caption == nil || view.Caption.Alignment == nil || view.Caption.AlignmentStatus != model.AudioCaptionAlignmentSucceeded {
		t.Fatalf("View 未带出 alignment: %+v", view.Caption)
	}
	out, _ := json.Marshal(view)
	if !strings.Contains(string(out), `"alignmentStatus":"succeeded"`) || !strings.Contains(string(out), `"alignment":{`) {
		t.Fatalf("TaskView 序列化缺少 alignment 字段: %s", string(out))
	}
}
