/** 能力规则的作者数据形状（与后端 modelcap.Rules 一致；也是桌面端 AiModelCapabilities 的子集）。 */
export interface CapOption {
  value: string
  label?: string
  enabled?: boolean
}

/** TTS 音色选项（与后端 modelcap.VoiceOption 一致）：value 之外为展示与检索元数据。 */
export interface VoiceOption extends CapOption {
  description?: string
  gender?: 'female' | 'male' | 'child' | 'unknown'
  age?: number
  traits?: string[]
  scenes?: string[]
  languages?: CapOption[]
  source?: 'system' | 'base'
  category?: string
  features?: { ssml?: boolean; instruction?: boolean; timestamp?: boolean }
  previews?: Array<{ label?: string; url: string }>
}

export interface RefImages {
  max: number
  min?: number
  required?: boolean
}

export interface RefCount {
  max: number
}

/** 图片蒙版请求字段默认值（唯一真相源的默认，与后端 modelcap.DefaultImageMaskField 一致）。 */
export const DEFAULT_IMAGE_MASK_FIELD = 'mask'

const IMAGE_MASK_FIELD_RE = /^[A-Za-z_][A-Za-z0-9_.-]{0,63}$/
const IMAGE_MASK_RESERVED = new Set([
  'model', 'prompt', 'image', 'images', 'size', 'quality',
  'background', 'n', 'response_format', 'aspect_ratio', 'async',
])

/** 校验蒙版字段名；返回空串表示合法（空值合法，表示出站使用默认字段 mask）。 */
export function validateImageMaskField(value: string): string {
  const trimmed = value.trim()
  if (!trimmed) return ''
  if (!IMAGE_MASK_FIELD_RE.test(trimmed)) {
    return '蒙版字段非法：仅允许字母/下划线开头，后续允许字母、数字、_ . -，长度不超过 64'
  }
  if (IMAGE_MASK_RESERVED.has(trimmed)) {
    return `蒙版字段「${trimmed}」与平台保留键冲突`
  }
  return ''
}

export interface ImageRules {
  edit: boolean
  /** 坐标区域编辑（<bbox> + prompt）；仅 edit=true 时有效；关闭时按透明蒙版协议。 */
  editRegion?: boolean
  /** 上游请求体蒙版字段名（可选覆盖；留空统一使用默认 mask）。 */
  maskField?: string
  /** 是否真的提供独立 /v1/images/edits；Ark 为 false（图生图走 generations）。 */
  editShape?: boolean
  async?: boolean
  /** 组图（一次调用连续出多张关联图） */
  group?: boolean
  /** 图层拆分（底图 + 图层） */
  layer?: boolean
  /** 流式出图 */
  stream?: boolean
  /** 联网搜索 */
  search?: boolean
  /** 接受厂商原生图片报文 */
  native?: boolean
  tiers: CapOption[]
  aspects: CapOption[]
  pixels: Record<string, Record<string, string>>
  counts: number[]
  qualities?: CapOption[]
}

export interface DurationGroup {
  durations: number[]
  resolutions: string[]
  modes?: string[]
  aspects?: string[]
}

export interface VideoRules {
  aspects: CapOption[]
  resolutions: CapOption[]
  durationGroups: DurationGroup[]
  audio: boolean
  firstLastFrame?: boolean
}

export interface ReasoningRules {
  preset?: string
  levels: string[]
  default: string
  defaultEnabled?: boolean
  allowOff?: boolean
  fields?: Record<string, Record<string, unknown>>
  target?: 'top' | 'extraBody'
  messagePrefix?: { on?: string; off?: string }
}

export interface LlmRules {
  maxOutput?: number
  inputs?: { image?: boolean; audio?: boolean; video?: boolean }
  reasoning?: ReasoningRules
}

export interface NumberRange {
  min: number
  max: number
}

export interface VoiceDesignRules {
  enabled: boolean
  maxPromptChars?: number
  minPreviewChars?: number
  maxPreviewChars?: number
  languages?: CapOption[]
  previewFormats?: CapOption[]
  sampleRates?: CapOption[]
}

export interface VoiceCloneRules {
  enabled: boolean
  minAudioSeconds?: number
  maxAudioSeconds?: number
  maxAudioBytes?: number
  audioFormats?: CapOption[]
  languages?: CapOption[]
  enablePreprocess?: boolean
  enableVolumeNormalization?: boolean
  update?: boolean
}

export interface TtsRules {
  voices: VoiceOption[]
  formats: CapOption[]
  sampleRates?: CapOption[]
  speedRange?: NumberRange
  pitchRange?: NumberRange
  volumeRange?: NumberRange
  emotionModes?: CapOption[]
  instruction?: boolean
  instructionMaxChars?: number
  languages?: CapOption[]
  ssml?: boolean
  voiceDesign?: VoiceDesignRules
  voiceClone?: VoiceCloneRules
}

export interface AsrRules {
  languages?: CapOption[]
  formats?: CapOption[]
  maxAudioSeconds?: number
  maxFileBytes?: number
  responseFormats: CapOption[]
  timestampGranularities?: CapOption[]
  speakerDiarization?: boolean
  vocabulary?: boolean
  keepDialect?: boolean
  translate?: boolean
  maxLanguageHints?: number
  audioUrl?: boolean
}

export interface AudioCaptionRules {
  formats?: CapOption[]
  languages?: CapOption[]
  maxAudioSeconds?: number
  maxFileBytes?: number
  async?: boolean
  audioSeparation?: boolean
  maxSpeakers?: number
  maxLanguageHints?: number
  audioUrl?: boolean
}

export interface MusicRules {
  /** 是否支持作曲（music.generate）；缺省 = true（旧规则兼容） */
  generate?: boolean
  lyrics?: boolean
  customMode?: boolean
  instrumental?: boolean
  modelVersion?: string
}

export interface CapabilityRules {
  kind: 'llm' | 'image' | 'video' | 'tts' | 'asr' | 'audioCaption' | 'music' | string
  mode?: string
  referenceImages?: RefImages
  referenceAudios?: RefCount
  referenceVideos?: RefCount
  image?: ImageRules
  video?: VideoRules
  llm?: LlmRules
  tts?: TtsRules
  asr?: AsrRules
  audioCaption?: AudioCaptionRules
  music?: MusicRules
}

export interface ExtraParam {
  key: string
  label: string
  type: 'string' | 'number' | 'integer' | 'boolean' | 'array' | 'object' | 'file'
  control: string
  target: { in: 'body' | 'query' | 'form'; name: string }
  default?: unknown
  options?: Array<{ value: string | number | boolean; label?: string }>
  min?: number
  max?: number
  step?: number
  required?: boolean
  advanced?: boolean
  help?: string
  order?: number
}

export function enabledValues(options: CapOption[] | undefined): string[] {
  return (options ?? []).filter(option => option.enabled !== false).map(option => option.value)
}

export function ensureImageRules(rules: CapabilityRules): ImageRules & { maskField: string } {
  return {
    // 先展开已有对象：group/layer/stream/search/native 等新字段不能被默认值覆盖丢失。
    ...rules.image,
    edit: rules.image?.edit ?? false,
    async: rules.image?.async ?? false,
    maskField: rules.image?.maskField?.trim() || '',
    tiers: rules.image?.tiers ?? [],
    aspects: rules.image?.aspects ?? [],
    pixels: rules.image?.pixels ?? {},
    counts: rules.image?.counts ?? [1],
    qualities: rules.image?.qualities ?? [],
  }
}
