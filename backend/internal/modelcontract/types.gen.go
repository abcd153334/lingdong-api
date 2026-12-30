// 由 scripts/gen-model-contract-types.mjs 生成，请勿手改。

// Code generated from JSON Schema using quicktype. DO NOT EDIT.
// To parse and unparse this JSON data, add this code to your project and do:
//
//    modelContract, err := UnmarshalModelContract(bytes)
//    bytes, err = modelContract.Marshal()

package modelcontract

import "bytes"
import "errors"
import "time"

import "encoding/json"

func UnmarshalModelContract(data []byte) (ModelContract, error) {
	var r ModelContract
	err := json.Unmarshal(data, &r)
	return r, err
}

func (r *ModelContract) Marshal() ([]byte, error) {
	return json.Marshal(r)
}

// 模型对外契约：全局平台操作 shape、模型能力 features、参数 Schema、限制、计费快照、展示信息。只描述调用方可见的平台契约，不包含厂商协议实现。
type ModelContract struct {
	// sha256(canonical({schema_version, shapes, models}))；不含 contract_hash/generated_at。
	ContractHash  string         `json:"contract_hash"`
	GeneratedAt   *time.Time     `json:"generated_at,omitempty"`
	Models        []ModelElement `json:"models"`
	SchemaVersion SchemaVersion  `json:"schema_version"`
	Shapes        []ShapeElement `json:"shapes"`
}

type ModelElement struct {
	Billing      Billing            `json:"billing"`
	Capabilities Capabilities       `json:"capabilities"`
	Capability   ModelCapability    `json:"capability"`
	Display      Display            `json:"display"`
	Limits       Limits             `json:"limits"`
	Model        string             `json:"model"`
	Operations   []OperationElement `json:"operations"`
	Params       []ParamElement     `json:"params"`
}

type Billing struct {
	Audio    *Audio        `json:"audio,omitempty"`
	Currency Currency      `json:"currency"`
	Image    *BillingImage `json:"image,omitempty"`
	Llm      *BillingLlm   `json:"llm,omitempty"`
	Music    *BillingMusic `json:"music,omitempty"`
	Scale    float64       `json:"scale"`
	Source   string        `json:"source"`
	Video    *BillingVideo `json:"video,omitempty"`
}

type Audio struct {
	MaxSeconds      *int64   `json:"maxSeconds,omitempty"`
	MinPriceMicros  *int64   `json:"minPriceMicros,omitempty"`
	PerCallMicros   *int64   `json:"perCallMicros,omitempty"`
	PerSecondMicros *int64   `json:"perSecondMicros,omitempty"`
	TTSMode         *TTSMode `json:"ttsMode,omitempty"`
}

type BillingImage struct {
	MaxN                   *int64           `json:"maxN,omitempty"`
	PerCallMicros          *int64           `json:"perCallMicros,omitempty"`
	PerImageMicros         map[string]int64 `json:"perImageMicros,omitempty"`
	RefImageFreeCount      *int64           `json:"refImageFreeCount,omitempty"`
	RefImagePerCountMicros *int64           `json:"refImagePerCountMicros,omitempty"`
	ResolutionFixed        *string          `json:"resolutionFixed,omitempty"`
}

type BillingLlm struct {
	AudioInputPerMillionMicros   *int64 `json:"audioInputPerMillionMicros,omitempty"`
	AudioOutputPerMillionMicros  *int64 `json:"audioOutputPerMillionMicros,omitempty"`
	CacheReadPerMillionMicros    *int64 `json:"cacheReadPerMillionMicros,omitempty"`
	CacheWrite1HPerMillionMicros *int64 `json:"cacheWrite1hPerMillionMicros,omitempty"`
	CacheWritePerMillionMicros   *int64 `json:"cacheWritePerMillionMicros,omitempty"`
	ImageInputPerMillionMicros   *int64 `json:"imageInputPerMillionMicros,omitempty"`
	InputPerMillionMicros        *int64 `json:"inputPerMillionMicros,omitempty"`
	OutputPerMillionMicros       *int64 `json:"outputPerMillionMicros,omitempty"`
}

type BillingMusic struct {
	MaxN          *int64 `json:"maxN,omitempty"`
	PerCallMicros *int64 `json:"perCallMicros,omitempty"`
	PerClipMicros *int64 `json:"perClipMicros,omitempty"`
}

type BillingVideo struct {
	LongAfterSeconds          *int64           `json:"longAfterSeconds,omitempty"`
	LongVideoMultiplierMicros *int64           `json:"longVideoMultiplierMicros,omitempty"`
	MaxSeconds                *int64           `json:"maxSeconds,omitempty"`
	PerCallMicros             *int64           `json:"perCallMicros,omitempty"`
	PerSecondMicros           map[string]int64 `json:"perSecondMicros,omitempty"`
	RefAudioPerCountMicros    *int64           `json:"refAudioPerCountMicros,omitempty"`
	RefImageFreeCount         *int64           `json:"refImageFreeCount,omitempty"`
	RefImagePerCountMicros    *int64           `json:"refImagePerCountMicros,omitempty"`
	RefVideoPerCountMicros    *int64           `json:"refVideoPerCountMicros,omitempty"`
	RefVideoPerSecondMicros   map[string]int64 `json:"refVideoPerSecondMicros,omitempty"`
}

type Capabilities struct {
	ASR *ASR `json:"asr,omitempty"`
	// 仅图片有意义：是否允许同一 shape 用 async:true 转任务。
	Async           *bool                        `json:"async,omitempty"`
	AudioCaption    *AudioCaption                `json:"audioCaption,omitempty"`
	Features        []Feature                    `json:"features"`
	Image           *CapabilitiesImage           `json:"image,omitempty"`
	Llm             *CapabilitiesLlm             `json:"llm,omitempty"`
	Music           *CapabilitiesMusic           `json:"music,omitempty"`
	ReferenceAudios *CapabilitiesReferenceAudios `json:"referenceAudios,omitempty"`
	ReferenceImages *ReferenceImages             `json:"referenceImages,omitempty"`
	ReferenceVideos *CapabilitiesReferenceAudios `json:"referenceVideos,omitempty"`
	TTS             *TTS                         `json:"tts,omitempty"`
	Video           *CapabilitiesVideo           `json:"video,omitempty"`
}

type ASR struct {
	AudioURL               *bool           `json:"audioUrl,omitempty"`
	Formats                []FormatElement `json:"formats,omitempty"`
	KeepDialect            *bool           `json:"keepDialect,omitempty"`
	Languages              []FormatElement `json:"languages,omitempty"`
	MaxAudioSeconds        *int64          `json:"maxAudioSeconds,omitempty"`
	MaxFileBytes           *int64          `json:"maxFileBytes,omitempty"`
	MaxLanguageHints       *int64          `json:"maxLanguageHints,omitempty"`
	ResponseFormats        []FormatElement `json:"responseFormats"`
	SpeakerDiarization     *bool           `json:"speakerDiarization,omitempty"`
	TimestampGranularities []FormatElement `json:"timestampGranularities,omitempty"`
	Translate              *bool           `json:"translate,omitempty"`
	Vocabulary             *bool           `json:"vocabulary,omitempty"`
}

type FormatElement struct {
	Deprecated *bool   `json:"deprecated,omitempty"`
	Enabled    *bool   `json:"enabled,omitempty"`
	Label      *string `json:"label,omitempty"`
	Value      string  `json:"value"`
}

type AudioCaption struct {
	Async            *bool           `json:"async,omitempty"`
	AudioSeparation  *bool           `json:"audioSeparation,omitempty"`
	AudioURL         *bool           `json:"audioUrl,omitempty"`
	Formats          []FormatElement `json:"formats,omitempty"`
	Languages        []FormatElement `json:"languages,omitempty"`
	MaxAudioSeconds  *int64          `json:"maxAudioSeconds,omitempty"`
	MaxFileBytes     *int64          `json:"maxFileBytes,omitempty"`
	MaxLanguageHints *int64          `json:"maxLanguageHints,omitempty"`
	MaxSpeakers      *int64          `json:"maxSpeakers,omitempty"`
}

type CapabilitiesImage struct {
	Aspects    []FormatElement `json:"aspects"`
	Counts     []int64         `json:"counts"`
	Edit       bool            `json:"edit"`
	EditRegion *bool           `json:"editRegion,omitempty"`
	// 透明蒙版在请求体中的字段名（唯一真相源）；留空按默认 mask，可由管理台按模型配置。
	MaskField string                       `json:"maskField"`
	Pixels    map[string]map[string]string `json:"pixels"`
	Qualities []FormatElement              `json:"qualities,omitempty"`
	Tiers     []FormatElement              `json:"tiers"`
}

type CapabilitiesLlm struct {
	// 模型真实上下文窗口（token），来源 models.context_window；0/缺省=未声明，客户端保持档位上限
	ContextWindow *int64     `json:"contextWindow,omitempty"`
	Inputs        *Inputs    `json:"inputs,omitempty"`
	MaxOutput     *int64     `json:"maxOutput,omitempty"`
	Reasoning     *Reasoning `json:"reasoning,omitempty"`
}

type Inputs struct {
	Audio *bool `json:"audio,omitempty"`
	Image *bool `json:"image,omitempty"`
	Video *bool `json:"video,omitempty"`
}

type Reasoning struct {
	AllowOff *bool            `json:"allowOff,omitempty"`
	Default  ReasoningLevel   `json:"default"`
	Levels   []ReasoningLevel `json:"levels"`
}

type CapabilitiesMusic struct {
	CustomMode   *bool `json:"customMode,omitempty"`
	Instrumental *bool `json:"instrumental,omitempty"`
	Lyrics       *bool `json:"lyrics,omitempty"`
}

type CapabilitiesReferenceAudios struct {
	Max             *int64   `json:"max,omitempty"`
	MaxSeconds      *float64 `json:"maxSeconds,omitempty"`
	MaxTotalSeconds *float64 `json:"maxTotalSeconds,omitempty"`
	MinSeconds      *float64 `json:"minSeconds,omitempty"`
}

type ReferenceImages struct {
	Max      int64  `json:"max"`
	Min      *int64 `json:"min,omitempty"`
	Required *bool  `json:"required,omitempty"`
}

type TTS struct {
	EmotionModes        []FormatElement `json:"emotionModes,omitempty"`
	Formats             []FormatElement `json:"formats"`
	Instruction         *bool           `json:"instruction,omitempty"`
	InstructionMaxChars *int64          `json:"instructionMaxChars,omitempty"`
	Languages           []FormatElement `json:"languages,omitempty"`
	PitchRange          *PitchRange     `json:"pitchRange,omitempty"`
	SampleRates         []FormatElement `json:"sampleRates,omitempty"`
	SpeedRange          *PitchRange     `json:"speedRange,omitempty"`
	Ssml                *bool           `json:"ssml,omitempty"`
	VoiceClone          *VoiceClone     `json:"voiceClone,omitempty"`
	VoiceDesign         *VoiceDesign    `json:"voiceDesign,omitempty"`
	Voices              []VoiceElement  `json:"voices"`
	VolumeRange         *PitchRange     `json:"volumeRange,omitempty"`
}

type PitchRange struct {
	Max float64 `json:"max"`
	Min float64 `json:"min"`
}

type VoiceClone struct {
	AudioFormats              []FormatElement `json:"audioFormats,omitempty"`
	Enabled                   bool            `json:"enabled"`
	EnablePreprocess          *bool           `json:"enablePreprocess,omitempty"`
	EnableVolumeNormalization *bool           `json:"enableVolumeNormalization,omitempty"`
	Languages                 []FormatElement `json:"languages,omitempty"`
	MaxAudioBytes             *int64          `json:"maxAudioBytes,omitempty"`
	MaxAudioSeconds           *float64        `json:"maxAudioSeconds,omitempty"`
	MinAudioSeconds           *float64        `json:"minAudioSeconds,omitempty"`
	Update                    *bool           `json:"update,omitempty"`
}

type VoiceDesign struct {
	Enabled         bool            `json:"enabled"`
	Languages       []FormatElement `json:"languages,omitempty"`
	MaxPreviewChars *int64          `json:"maxPreviewChars,omitempty"`
	MaxPromptChars  *int64          `json:"maxPromptChars,omitempty"`
	MinPreviewChars *int64          `json:"minPreviewChars,omitempty"`
	PreviewFormats  []FormatElement `json:"previewFormats,omitempty"`
	SampleRates     []FormatElement `json:"sampleRates,omitempty"`
}

type VoiceElement struct {
	Age         *int64          `json:"age,omitempty"`
	Category    *string         `json:"category,omitempty"`
	Description *string         `json:"description,omitempty"`
	Features    *Features       `json:"features,omitempty"`
	Gender      *Gender         `json:"gender,omitempty"`
	Label       *string         `json:"label,omitempty"`
	Languages   []FormatElement `json:"languages,omitempty"`
	Previews    []Preview       `json:"previews,omitempty"`
	Scenes      []string        `json:"scenes,omitempty"`
	Source      *Source         `json:"source,omitempty"`
	Traits      []string        `json:"traits,omitempty"`
	Value       string          `json:"value"`
}

type Features struct {
	Instruction *bool `json:"instruction,omitempty"`
	Ssml        *bool `json:"ssml,omitempty"`
	Timestamp   *bool `json:"timestamp,omitempty"`
}

type Preview struct {
	Label *string `json:"label,omitempty"`
	URL   string  `json:"url"`
}

type CapabilitiesVideo struct {
	Aspects         []FormatElement        `json:"aspects"`
	Audio           bool                   `json:"audio"`
	DurationGroups  []DurationGroupElement `json:"durationGroups"`
	FirstLastFrame  *bool                  `json:"firstLastFrame,omitempty"`
	ReferencePolicy *ReferencePolicy       `json:"referencePolicy,omitempty"`
	Resolutions     []FormatElement        `json:"resolutions"`
}

type DurationGroupElement struct {
	Aspects     []string `json:"aspects,omitempty"`
	Durations   []int64  `json:"durations"`
	Modes       []string `json:"modes,omitempty"`
	Resolutions []string `json:"resolutions"`
}

// 参考素材之间的依赖/互斥约束；缺省表示不约束。
type ReferencePolicy struct {
	FirstLastFrame  *FirstLastFrame                 `json:"firstLastFrame,omitempty"`
	ReferenceAudios *ReferencePolicyReferenceAudios `json:"referenceAudios,omitempty"`
	ReferenceVideos *ReferencePolicyReferenceAudios `json:"referenceVideos,omitempty"`
}

type FirstLastFrame struct {
	ExcludesReferenceAudios *bool `json:"excludesReferenceAudios,omitempty"`
	ExcludesReferenceImages *bool `json:"excludesReferenceImages,omitempty"`
	ExcludesReferenceVideos *bool `json:"excludesReferenceVideos,omitempty"`
}

type ReferencePolicyReferenceAudios struct {
	RequiresImages *bool `json:"requiresImages,omitempty"`
}

type Display struct {
	Description *string      `json:"description,omitempty"`
	IconURL     *string      `json:"icon_url,omitempty"`
	Name        string       `json:"name"`
	Tags        []TagElement `json:"tags,omitempty"`
	Vendor      *string      `json:"vendor,omitempty"`
	VendorColor *string      `json:"vendor_color,omitempty"`
	VendorName  *string      `json:"vendor_name,omitempty"`
}

type TagElement struct {
	ColorHex *string `json:"color_hex,omitempty"`
	Label    string  `json:"label"`
}

type Limits struct {
	MaxBodyBytes    *int64 `json:"maxBodyBytes,omitempty"`
	MaxImageCount   *int64 `json:"maxImageCount,omitempty"`
	MaxOutputTokens *int64 `json:"maxOutputTokens,omitempty"`
	MaxRefAudios    *int64 `json:"maxRefAudios,omitempty"`
	MaxRefImages    *int64 `json:"maxRefImages,omitempty"`
	MaxRefVideos    *int64 `json:"maxRefVideos,omitempty"`
	MaxVideoSeconds *int64 `json:"maxVideoSeconds,omitempty"`
}

type OperationElement struct {
	Shape ShapeID    `json:"shape"`
	Task  *TaskClass `json:"task"`
}

type TaskClass struct {
	Artifacts bool `json:"artifacts"`
	Cancel    bool `json:"cancel"`
}

type ParamElement struct {
	Advanced *bool `json:"advanced,omitempty"`
	// 该参数适用于哪些 operation shape；缺省 = 适用于模型全部 operations。
	AppliesTo []ShapeID   `json:"appliesTo,omitempty"`
	Control   Control     `json:"control"`
	Default   interface{} `json:"default"`
	// 对 string/file/array 项的语义提示；用于生成正确的控件与上传流程。
	Format    *Format         `json:"format,omitempty"`
	Group     *string         `json:"group,omitempty"`
	Help      *string         `json:"help,omitempty"`
	Items     *Items          `json:"items,omitempty"`
	Key       string          `json:"key"`
	Label     string          `json:"label"`
	Max       *float64        `json:"max,omitempty"`
	MaxItems  *int64          `json:"maxItems,omitempty"`
	MaxLength *int64          `json:"maxLength,omitempty"`
	Min       *float64        `json:"min,omitempty"`
	MinItems  *int64          `json:"minItems,omitempty"`
	MinLength *int64          `json:"minLength,omitempty"`
	Options   []OptionElement `json:"options,omitempty"`
	Order     *float64        `json:"order,omitempty"`
	Pattern   *string         `json:"pattern,omitempty"`
	Required  *bool           `json:"required,omitempty"`
	Step      *float64        `json:"step,omitempty"`
	Target    Target          `json:"target"`
	Type      ParamType       `json:"type"`
	VisibleIf *Condition      `json:"visibleIf,omitempty"`
}

type Items struct {
	Format *Format    `json:"format,omitempty"`
	Type   *ItemsType `json:"type,omitempty"`
}

type OptionElement struct {
	Deprecated *bool   `json:"deprecated,omitempty"`
	Enabled    *bool   `json:"enabled,omitempty"`
	Label      *string `json:"label,omitempty"`
	// 该选项可用的前置条件；用于表达时长×分辨率等交叉限制。
	Requires []Condition `json:"requires,omitempty"`
	Value    *Value      `json:"value"`
}

type Condition struct {
	Key   string      `json:"key"`
	Op    Op          `json:"op"`
	Value interface{} `json:"value"`
}

type Target struct {
	Encoding *Encoding `json:"encoding,omitempty"`
	// 调用方可见参数的落位；path/header 属于服务端路由与鉴权，不对外开放。
	In   InEnum `json:"in"`
	Name string `json:"name"`
}

type ShapeElement struct {
	Capability ShapeCapability `json:"capability"`
	ID         ShapeID         `json:"id"`
	Method     Method          `json:"method"`
	Mode       Mode            `json:"mode"`
	Path       string          `json:"path"`
	Request    Request         `json:"request"`
	Response   Response        `json:"response"`
	Task       *TaskClass      `json:"task"`
	Transport  Transport       `json:"transport"`
}

type Request struct {
	AllowExtras *bool    `json:"allowExtras,omitempty"`
	Optional    []string `json:"optional,omitempty"`
	Required    []string `json:"required"`
}

type Response struct {
	ContentType *string      `json:"contentType,omitempty"`
	Kind        ResponseKind `json:"kind"`
	UsageHeader *string      `json:"usageHeader,omitempty"`
}

type TTSMode string

const (
	PerCall   TTSMode = "perCall"
	PerSecond TTSMode = "perSecond"
)

type Currency string

const (
	Cny Currency = "CNY"
	Usd Currency = "USD"
)

type Feature string

const (
	FeatureMusic   Feature = "music"
	FirstLast      Feature = "first_last"
	I2I            Feature = "i2i"
	I2V            Feature = "i2v"
	ImageGroup     Feature = "image_group"
	ImageLayer     Feature = "image_layer"
	ImageNative    Feature = "image_native"
	ImageStream    Feature = "image_stream"
	ImageWebSearch Feature = "image_web_search"
	Lyrics         Feature = "lyrics"
	RefAudio       Feature = "ref_audio"
	RefVideo       Feature = "ref_video"
	T2I            Feature = "t2i"
	T2V            Feature = "t2v"
	VideoAudio     Feature = "video_audio"
	VideoNative    Feature = "video_native"
)

type ReasoningLevel string

const (
	High    ReasoningLevel = "high"
	Low     ReasoningLevel = "low"
	Max     ReasoningLevel = "max"
	Medium  ReasoningLevel = "medium"
	Minimal ReasoningLevel = "minimal"
	Xhigh   ReasoningLevel = "xhigh"
)

type Gender string

const (
	Child   Gender = "child"
	Female  Gender = "female"
	Male    Gender = "male"
	Unknown Gender = "unknown"
)

type Source string

const (
	Base   Source = "base"
	System Source = "system"
)

type ModelCapability string

const (
	ModelCapabilityASR          ModelCapability = "asr"
	ModelCapabilityAudioCaption ModelCapability = "audioCaption"
	ModelCapabilityImage        ModelCapability = "image"
	ModelCapabilityLlm          ModelCapability = "llm"
	ModelCapabilityMusic        ModelCapability = "music"
	ModelCapabilityTTS          ModelCapability = "tts"
	ModelCapabilityVideo        ModelCapability = "video"
)

type ShapeID string

const (
	AudioCaptions       ShapeID = "audio.captions"
	AudioSpeech         ShapeID = "audio.speech"
	AudioTranscriptions ShapeID = "audio.transcriptions"
	AudioTranslations   ShapeID = "audio.translations"
	AudioVoiceClone     ShapeID = "audio.voice.clone"
	AudioVoiceDesign    ShapeID = "audio.voice.design"
	ChatCompletions     ShapeID = "chat.completions"
	FilesUpload         ShapeID = "files.upload"
	ImageEdit           ShapeID = "image.edit"
	ImageGenerate       ShapeID = "image.generate"
	ImageVariation      ShapeID = "image.variation"
	LyricsGenerate      ShapeID = "lyrics.generate"
	MusicGenerate       ShapeID = "music.generate"
	VideoSubmit         ShapeID = "video.submit"
)

type Control string

const (
	Chips          Control = "chips"
	ControlFile    Control = "file"
	ControlJSON    Control = "json"
	ControlNumber  Control = "number"
	ControlText    Control = "text"
	DurationGroups Control = "duration_groups"
	PixelMatrix    Control = "pixel_matrix"
	RefImages      Control = "ref_images"
	Select         Control = "select"
	Slider         Control = "slider"
	Switch         Control = "switch"
	Textarea       Control = "textarea"
)

// 对 string/file/array 项的语义提示；用于生成正确的控件与上传流程。
type Format string

const (
	AudioURL   Format = "audio_url"
	FormatFile Format = "file"
	FormatText Format = "text"
	ImageURL   Format = "image_url"
	VideoURL   Format = "video_url"
)

type ItemsType string

const (
	ItemsTypeBoolean ItemsType = "boolean"
	ItemsTypeFile    ItemsType = "file"
	ItemsTypeInteger ItemsType = "integer"
	ItemsTypeNumber  ItemsType = "number"
	ItemsTypeString  ItemsType = "string"
)

type Op string

const (
	Eq     Op = "eq"
	In     Op = "in"
	Neq    Op = "neq"
	Truthy Op = "truthy"
)

type Encoding string

const (
	Base64            Encoding = "base64"
	EncodingMultipart Encoding = "multipart"
	Identity          Encoding = "identity"
	URL               Encoding = "url"
)

// 调用方可见参数的落位；path/header 属于服务端路由与鉴权，不对外开放。
type InEnum string

const (
	Body  InEnum = "body"
	Form  InEnum = "form"
	Query InEnum = "query"
)

type ParamType string

const (
	Array            ParamType = "array"
	Object           ParamType = "object"
	ParamTypeBoolean ParamType = "boolean"
	ParamTypeFile    ParamType = "file"
	ParamTypeInteger ParamType = "integer"
	ParamTypeNumber  ParamType = "number"
	ParamTypeString  ParamType = "string"
)

type SchemaVersion string

const (
	ModelContract1 SchemaVersion = "model-contract/1"
)

type ShapeCapability string

const (
	ShapeCapabilityASR          ShapeCapability = "asr"
	ShapeCapabilityAudioCaption ShapeCapability = "audioCaption"
	ShapeCapabilityFile         ShapeCapability = "file"
	ShapeCapabilityImage        ShapeCapability = "image"
	ShapeCapabilityLlm          ShapeCapability = "llm"
	ShapeCapabilityMusic        ShapeCapability = "music"
	ShapeCapabilityTTS          ShapeCapability = "tts"
	ShapeCapabilityVideo        ShapeCapability = "video"
)

type Method string

const (
	Get  Method = "GET"
	Post Method = "POST"
)

// sync=一次请求一次响应；submit_poll=提交后轮询；both=同一操作同时支持两种形态。每个 capability 的合法 mode 由编译器矩阵校验。
type Mode string

const (
	Both       Mode = "both"
	SubmitPoll Mode = "submit_poll"
	Sync       Mode = "sync"
)

type ResponseKind string

const (
	ResponseKindBinary ResponseKind = "binary"
	ResponseKindJSON   ResponseKind = "json"
	Task               ResponseKind = "task"
	TextStream         ResponseKind = "text_stream"
	Urls               ResponseKind = "urls"
)

type Transport string

const (
	SSE                Transport = "sse"
	TransportBinary    Transport = "binary"
	TransportJSON      Transport = "json"
	TransportMultipart Transport = "multipart"
)

type Value struct {
	Bool   *bool
	Double *float64
	String *string
}

func (x *Value) UnmarshalJSON(data []byte) error {
	object, err := unmarshalUnion(data, nil, &x.Double, &x.Bool, &x.String, false, nil, false, nil, false, nil, false, nil, false)
	if err != nil {
		return err
	}
	if object {
	}
	return nil
}

func (x *Value) MarshalJSON() ([]byte, error) {
	return marshalUnion(nil, x.Double, x.Bool, x.String, false, nil, false, nil, false, nil, false, nil, false)
}

func unmarshalUnion(data []byte, pi **int64, pf **float64, pb **bool, ps **string, haveArray bool, pa interface{}, haveObject bool, pc interface{}, haveMap bool, pm interface{}, haveEnum bool, pe interface{}, nullable bool) (bool, error) {
	if pi != nil {
		*pi = nil
	}
	if pf != nil {
		*pf = nil
	}
	if pb != nil {
		*pb = nil
	}
	if ps != nil {
		*ps = nil
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return false, err
	}

	switch v := tok.(type) {
	case json.Number:
		if pi != nil {
			i, err := v.Int64()
			if err == nil {
				*pi = &i
				return false, nil
			}
		}
		if pf != nil {
			f, err := v.Float64()
			if err == nil {
				*pf = &f
				return false, nil
			}
			return false, errors.New("Unparsable number")
		}
		return false, errors.New("Union does not contain number")
	case float64:
		return false, errors.New("Decoder should not return float64")
	case bool:
		if pb != nil {
			*pb = &v
			return false, nil
		}
		return false, errors.New("Union does not contain bool")
	case string:
		if haveEnum {
			return false, json.Unmarshal(data, pe)
		}
		if ps != nil {
			*ps = &v
			return false, nil
		}
		return false, errors.New("Union does not contain string")
	case nil:
		if nullable {
			return false, nil
		}
		return false, errors.New("Union does not contain null")
	case json.Delim:
		if v == '{' {
			if haveObject {
				return true, json.Unmarshal(data, pc)
			}
			if haveMap {
				return false, json.Unmarshal(data, pm)
			}
			return false, errors.New("Union does not contain object")
		}
		if v == '[' {
			if haveArray {
				return false, json.Unmarshal(data, pa)
			}
			return false, errors.New("Union does not contain array")
		}
		return false, errors.New("Cannot handle delimiter")
	}
	return false, errors.New("Cannot unmarshal union")
}

func marshalUnion(pi *int64, pf *float64, pb *bool, ps *string, haveArray bool, pa interface{}, haveObject bool, pc interface{}, haveMap bool, pm interface{}, haveEnum bool, pe interface{}, nullable bool) ([]byte, error) {
	if pi != nil {
		return json.Marshal(*pi)
	}
	if pf != nil {
		return json.Marshal(*pf)
	}
	if pb != nil {
		return json.Marshal(*pb)
	}
	if ps != nil {
		return json.Marshal(*ps)
	}
	if haveArray {
		return json.Marshal(pa)
	}
	if haveObject {
		return json.Marshal(pc)
	}
	if haveMap {
		return json.Marshal(pm)
	}
	if haveEnum {
		return json.Marshal(pe)
	}
	if nullable {
		return json.Marshal(nil)
	}
	return nil, errors.New("Union must not be null")
}
