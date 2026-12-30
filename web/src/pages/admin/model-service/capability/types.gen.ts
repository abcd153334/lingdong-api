// 由 scripts/gen-model-contract-types.mjs 生成，请勿手改。

/**
 * 模型对外契约：全局平台操作 shape、模型能力 features、参数 Schema、限制、计费快照、展示信息。只描述调用方可见的平台契约，不包含厂商协议实现。
 */
export interface ModelContract {
    /**
     * sha256(canonical({schema_version, shapes, models}))；不含 contract_hash/generated_at。
     */
    contract_hash:  string;
    generated_at?:  Date;
    models:         ModelElement[];
    schema_version: SchemaVersion;
    shapes:         [ShapeElement, ...ShapeElement[]];
}

export interface ModelElement {
    billing:      Billing;
    capabilities: Capabilities;
    capability:   ModelCapability;
    display:      Display;
    limits:       Limits;
    model:        string;
    operations:   [OperationElement, ...OperationElement[]];
    params:       ParamElement[];
}

export interface Billing {
    audio?:   Audio;
    currency: Currency;
    image?:   BillingImage;
    llm?:     BillingLlm;
    music?:   BillingMusic;
    scale:    number;
    source:   string;
    video?:   BillingVideo;
}

export interface Audio {
    maxSeconds?:      number;
    minPriceMicros?:  number;
    perCallMicros?:   number;
    perSecondMicros?: number;
    ttsMode?:         TTSMode;
}

export type TTSMode = "perSecond" | "perCall";

export type Currency = "CNY" | "USD";

export interface BillingImage {
    maxN?:                   number;
    perCallMicros?:          number;
    perImageMicros?:         { [key: string]: number };
    refImageFreeCount?:      number;
    refImagePerCountMicros?: number;
    resolutionFixed?:        string;
}

export interface BillingLlm {
    audioInputPerMillionMicros?:   number;
    audioOutputPerMillionMicros?:  number;
    cacheReadPerMillionMicros?:    number;
    cacheWrite1hPerMillionMicros?: number;
    cacheWritePerMillionMicros?:   number;
    imageInputPerMillionMicros?:   number;
    inputPerMillionMicros?:        number;
    outputPerMillionMicros?:       number;
}

export interface BillingMusic {
    maxN?:          number;
    perCallMicros?: number;
    perClipMicros?: number;
}

export interface BillingVideo {
    longAfterSeconds?:          number;
    longVideoMultiplierMicros?: number;
    maxSeconds?:                number;
    perCallMicros?:             number;
    perSecondMicros?:           { [key: string]: number };
    refAudioPerCountMicros?:    number;
    refImageFreeCount?:         number;
    refImagePerCountMicros?:    number;
    refVideoPerCountMicros?:    number;
    refVideoPerSecondMicros?:   { [key: string]: number };
}

export interface Capabilities {
    asr?: ASR;
    /**
     * 仅图片有意义：是否允许同一 shape 用 async:true 转任务。
     */
    async?:           boolean;
    audioCaption?:    AudioCaption;
    features:         Feature[];
    image?:           CapabilitiesImage;
    llm?:             CapabilitiesLlm;
    music?:           CapabilitiesMusic;
    referenceAudios?: CapabilitiesReferenceAudios;
    referenceImages?: ReferenceImages;
    referenceVideos?: CapabilitiesReferenceAudios;
    tts?:             TTS;
    video?:           CapabilitiesVideo;
}

export interface ASR {
    audioUrl?:               boolean;
    formats?:                FormatElement[];
    keepDialect?:            boolean;
    languages?:              FormatElement[];
    maxAudioSeconds?:        number;
    maxFileBytes?:           number;
    maxLanguageHints?:       number;
    responseFormats:         FormatElement[];
    speakerDiarization?:     boolean;
    timestampGranularities?: FormatElement[];
    translate?:              boolean;
    vocabulary?:             boolean;
}

export interface FormatElement {
    deprecated?: boolean;
    enabled?:    boolean;
    label?:      string;
    value:       string;
}

export interface AudioCaption {
    async?:            boolean;
    audioSeparation?:  boolean;
    audioUrl?:         boolean;
    formats?:          FormatElement[];
    languages?:        FormatElement[];
    maxAudioSeconds?:  number;
    maxFileBytes?:     number;
    maxLanguageHints?: number;
    maxSpeakers?:      number;
}

export type Feature = "t2i" | "i2i" | "image_stream" | "image_layer" | "image_group" | "image_web_search" | "image_native" | "t2v" | "i2v" | "first_last" | "ref_audio" | "ref_video" | "video_audio" | "video_native" | "music" | "lyrics";

export interface CapabilitiesImage {
    aspects:     FormatElement[];
    counts:      number[];
    edit:        boolean;
    editRegion?: boolean;
    /**
     * 透明蒙版在请求体中的字段名（唯一真相源）；留空按默认 mask，可由管理台按模型配置。
     */
    maskField:  string;
    pixels:     { [key: string]: { [key: string]: string } };
    qualities?: FormatElement[];
    tiers:      FormatElement[];
}

export interface CapabilitiesLlm {
    /**
     * 模型真实上下文窗口（token），来源 models.context_window；0/缺省=未声明，客户端保持档位上限
     */
    contextWindow?: number;
    inputs?:        Inputs;
    maxOutput?:     number;
    reasoning?:     Reasoning;
}

export interface Inputs {
    audio?: boolean;
    image?: boolean;
    video?: boolean;
}

export interface Reasoning {
    allowOff?: boolean;
    default:   ReasoningLevel;
    levels:    ReasoningLevel[];
}

export type ReasoningLevel = "minimal" | "low" | "medium" | "high" | "xhigh" | "max";

export interface CapabilitiesMusic {
    customMode?:   boolean;
    instrumental?: boolean;
    lyrics?:       boolean;
}

export interface CapabilitiesReferenceAudios {
    max?:             number;
    maxSeconds?:      number;
    maxTotalSeconds?: number;
    minSeconds?:      number;
}

export interface ReferenceImages {
    max:       number;
    min?:      number;
    required?: boolean;
}

export interface TTS {
    emotionModes?:        FormatElement[];
    formats:              FormatElement[];
    instruction?:         boolean;
    instructionMaxChars?: number;
    languages?:           FormatElement[];
    pitchRange?:          PitchRange;
    sampleRates?:         FormatElement[];
    speedRange?:          PitchRange;
    ssml?:                boolean;
    voiceClone?:          VoiceClone;
    voiceDesign?:         VoiceDesign;
    voices:               VoiceElement[];
    volumeRange?:         PitchRange;
}

export interface PitchRange {
    max: number;
    min: number;
}

export interface VoiceClone {
    audioFormats?:              FormatElement[];
    enabled:                    boolean;
    enablePreprocess?:          boolean;
    enableVolumeNormalization?: boolean;
    languages?:                 FormatElement[];
    maxAudioBytes?:             number;
    maxAudioSeconds?:           number;
    minAudioSeconds?:           number;
    update?:                    boolean;
}

export interface VoiceDesign {
    enabled:          boolean;
    languages?:       FormatElement[];
    maxPreviewChars?: number;
    maxPromptChars?:  number;
    minPreviewChars?: number;
    previewFormats?:  FormatElement[];
    sampleRates?:     FormatElement[];
}

export interface VoiceElement {
    age?:         number;
    category?:    string;
    description?: string;
    features?:    Features;
    gender?:      Gender;
    label?:       string;
    languages?:   FormatElement[];
    previews?:    Preview[];
    scenes?:      string[];
    source?:      Source;
    traits?:      string[];
    value:        string;
}

export interface Features {
    instruction?: boolean;
    ssml?:        boolean;
    timestamp?:   boolean;
}

export type Gender = "female" | "male" | "child" | "unknown";

export interface Preview {
    label?: string;
    url:    string;
}

export type Source = "system" | "base";

export interface CapabilitiesVideo {
    aspects:          FormatElement[];
    audio:            boolean;
    durationGroups:   DurationGroupElement[];
    firstLastFrame?:  boolean;
    referencePolicy?: ReferencePolicy;
    resolutions:      FormatElement[];
}

export interface DurationGroupElement {
    aspects?:    string[];
    durations:   number[];
    modes?:      string[];
    resolutions: string[];
}

/**
 * 参考素材之间的依赖/互斥约束；缺省表示不约束。
 */
export interface ReferencePolicy {
    firstLastFrame?:  FirstLastFrame;
    referenceAudios?: ReferencePolicyReferenceAudios;
    referenceVideos?: ReferencePolicyReferenceAudios;
}

export interface FirstLastFrame {
    excludesReferenceAudios?: boolean;
    excludesReferenceImages?: boolean;
    excludesReferenceVideos?: boolean;
}

export interface ReferencePolicyReferenceAudios {
    requiresImages?: boolean;
}

export type ModelCapability = "llm" | "image" | "video" | "tts" | "asr" | "music" | "audioCaption";

export interface Display {
    description?:  string;
    icon_url?:     string;
    name:          string;
    tags?:         TagElement[];
    vendor?:       string;
    vendor_color?: string;
    vendor_name?:  string;
}

export interface TagElement {
    color_hex?: string;
    label:      string;
}

export interface Limits {
    maxBodyBytes?:    number;
    maxImageCount?:   number;
    maxOutputTokens?: number;
    maxRefAudios?:    number;
    maxRefImages?:    number;
    maxRefVideos?:    number;
    maxVideoSeconds?: number;
}

export interface OperationElement {
    shape: ShapeID;
    task?: TaskClass | null;
}

export type ShapeID = "chat.completions" | "image.generate" | "image.edit" | "image.variation" | "video.submit" | "audio.speech" | "audio.transcriptions" | "audio.translations" | "audio.captions" | "audio.voice.design" | "audio.voice.clone" | "music.generate" | "lyrics.generate" | "files.upload";

export interface TaskClass {
    artifacts: boolean;
    cancel:    boolean;
}

export interface ParamElement {
    advanced?: boolean;
    /**
     * 该参数适用于哪些 operation shape；缺省 = 适用于模型全部 operations。
     */
    appliesTo?: [ShapeID, ...ShapeID[]];
    control:    Control;
    default?:   unknown;
    /**
     * 对 string/file/array 项的语义提示；用于生成正确的控件与上传流程。
     */
    format?:    Format;
    group?:     string;
    help?:      string;
    items?:     Items;
    key:        string;
    label:      string;
    max?:       number;
    maxItems?:  number;
    maxLength?: number;
    min?:       number;
    minItems?:  number;
    minLength?: number;
    options?:   OptionElement[];
    order?:     number;
    pattern?:   string;
    required?:  boolean;
    step?:      number;
    target:     Target;
    type:       ParamType;
    visibleIf?: Condition;
}

export type Control = "text" | "textarea" | "number" | "slider" | "switch" | "select" | "chips" | "ref_images" | "duration_groups" | "pixel_matrix" | "json" | "file";

/**
 * 对 string/file/array 项的语义提示；用于生成正确的控件与上传流程。
 */
export type Format = "text" | "image_url" | "audio_url" | "video_url" | "file";

export interface Items {
    format?: Format;
    type?:   ItemsType;
}

export type ItemsType = "string" | "number" | "integer" | "boolean" | "file";

export interface OptionElement {
    deprecated?: boolean;
    enabled?:    boolean;
    label?:      string;
    /**
     * 该选项可用的前置条件；用于表达时长×分辨率等交叉限制。
     */
    requires?: Condition[];
    value:     boolean | number | string;
}

export interface Condition {
    key:    string;
    op:     Op;
    value?: unknown;
}

export type Op = "eq" | "neq" | "in" | "truthy";

export interface Target {
    encoding?: Encoding;
    /**
     * 调用方可见参数的落位；path/header 属于服务端路由与鉴权，不对外开放。
     */
    in:   In;
    name: string;
}

export type Encoding = "identity" | "base64" | "url" | "multipart";

/**
 * 调用方可见参数的落位；path/header 属于服务端路由与鉴权，不对外开放。
 */
export type In = "body" | "query" | "form";

export type ParamType = "string" | "number" | "integer" | "boolean" | "array" | "object" | "file";

export type SchemaVersion = "model-contract/1";

export interface ShapeElement {
    capability: ShapeCapability;
    id:         ShapeID;
    method:     Method;
    mode:       Mode;
    path:       string;
    request:    Request;
    response:   Response;
    task?:      TaskClass | null;
    transport:  Transport;
}

export type ShapeCapability = "llm" | "image" | "video" | "tts" | "asr" | "music" | "audioCaption" | "file";

export type Method = "GET" | "POST";

/**
 * sync=一次请求一次响应；submit_poll=提交后轮询；both=同一操作同时支持两种形态。每个 capability 的合法 mode 由编译器矩阵校验。
 */
export type Mode = "sync" | "submit_poll" | "both";

export interface Request {
    allowExtras?: boolean;
    optional?:    string[];
    required:     string[];
}

export interface Response {
    contentType?: string;
    kind:         ResponseKind;
    usageHeader?: string;
}

export type ResponseKind = "text_stream" | "json" | "binary" | "urls" | "task";

export type Transport = "json" | "multipart" | "sse" | "binary";
