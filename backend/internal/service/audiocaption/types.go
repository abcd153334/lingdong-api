package audiocaption

// Result 是归一化后的结构化音频标注结果（与 packages/shared/src/canvas/audio-caption.ts 对齐）。
type Result struct {
	ModelID            string              `json:"modelId"`
	SourceDurationMs   int64               `json:"sourceDurationMs"`
	Language           []string            `json:"language,omitempty"`
	SpeechSegments     []SpeechSegment     `json:"speechSegments"`
	SoundSegments      []SoundSegment      `json:"soundSegments"`
	BackgroundSegments []BackgroundSegment `json:"backgroundSegments"`
	Speakers           []SpeakerProfile    `json:"speakers"`
	Global             *Global             `json:"global,omitempty"`
	Warnings           []string            `json:"warnings,omitempty"`
	// Alignment / AlignmentStatus 仅画布按需句级对齐任务返回。
	Alignment       *AudioAlignmentResult `json:"alignment,omitempty"`
	AlignmentStatus string                `json:"alignmentStatus,omitempty"`
}

// AudioAlignmentResult 是 Qwen-Audio-ASR-Filetrans 归一化后的句级/词级时间轴。
type AudioAlignmentResult struct {
	ModelID   string                   `json:"modelId"`
	Sentences []AudioAlignmentSentence `json:"sentences"`
	Language  []string                 `json:"language,omitempty"`
	Warnings  []string                 `json:"warnings,omitempty"`
}

type AudioAlignmentSentence struct {
	StartMs   int64                `json:"startMs"`
	EndMs     int64                `json:"endMs"`
	Text      string               `json:"text"`
	ChannelID *int                 `json:"channelId,omitempty"`
	Words     []AudioAlignmentWord `json:"words"`
}

type AudioAlignmentWord struct {
	StartMs     int64  `json:"startMs"`
	EndMs       int64  `json:"endMs"`
	Text        string `json:"text"`
	Punctuation string `json:"punctuation,omitempty"`
}

type SpeechSegment struct {
	StartMs        int64    `json:"startMs"`
	EndMs          int64    `json:"endMs"`
	Text           string   `json:"text"`
	Language       []string `json:"language,omitempty"`
	SpeechMode     string   `json:"speechMode,omitempty"`
	Speed          string   `json:"speed,omitempty"`
	Volume         string   `json:"volume,omitempty"`
	Intonation     string   `json:"intonation,omitempty"`
	SpeakerNames   []string `json:"speakerNames,omitempty"`
	SpeakerIndexes []int    `json:"speakerIndexes,omitempty"`
	ChannelID      *int     `json:"channelId,omitempty"`
}

type SoundSegment struct {
	StartMs     int64    `json:"startMs"`
	EndMs       int64    `json:"endMs"`
	Tags        []string `json:"tags"`
	Description string   `json:"description"`
	ChannelID   *int     `json:"channelId,omitempty"`
}

type BackgroundSegment struct {
	StartMs      int64    `json:"startMs"`
	EndMs        int64    `json:"endMs"`
	Descriptions []string `json:"descriptions"`
	ChannelID    *int     `json:"channelId,omitempty"`
}

type SpeakerProfile struct {
	SpeakerIndex int      `json:"speakerIndex"`
	Role         string   `json:"role,omitempty"`
	Name         string   `json:"name,omitempty"`
	Gender       string   `json:"gender,omitempty"`
	Age          string   `json:"age,omitempty"`
	Description  string   `json:"description,omitempty"`
	VoiceNature  []string `json:"voiceNature,omitempty"`
	VoiceTexture []string `json:"voiceTexture,omitempty"`
}

type Global struct {
	Scene   *Scene   `json:"scene,omitempty"`
	Emotion *Emotion `json:"emotion,omitempty"`
}

type Scene struct {
	Description string   `json:"description,omitempty"`
	Format      []string `json:"format,omitempty"`
	Topic       []string `json:"topic,omitempty"`
	Style       []string `json:"style,omitempty"`
}

type Emotion struct {
	Overall []string   `json:"overall,omitempty"`
	Flow    [][]string `json:"flow,omitempty"`
}

// TaskView 是 GET /api/canvas/audio-captions/:taskId 的返回体。
type TaskView struct {
	TaskID   string  `json:"taskId"`
	Status   string  `json:"status"`
	Progress *int    `json:"progress,omitempty"`
	Error    string  `json:"error,omitempty"`
	Caption  *Result `json:"caption,omitempty"`
}

// Options 是调用方可选的标注参数。
type Options struct {
	AudioSeparation bool `json:"audioSeparation,omitempty"`
	MaxSpeakers     int  `json:"maxSpeakers,omitempty"`
	// ChannelIDs / CaptionerEnabled 仅 /v1 协议面可显式指定；画布缺省走单声道与开启标注。
	ChannelIDs       []int `json:"channelIds,omitempty"`
	CaptionerEnabled *bool `json:"captionerEnabled,omitempty"`
	// Alignment / AlignmentMaxSeconds 仅画布智能拆解内部请求（公开 /v1 不暴露）。
	Alignment           bool `json:"alignment,omitempty"`
	AlignmentMaxSeconds int  `json:"alignmentMaxSeconds,omitempty"`
}
