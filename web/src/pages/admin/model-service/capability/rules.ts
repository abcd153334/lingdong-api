/** 能力规则的作者数据形状（与后端 modelcap.Rules 一致；也是桌面端 AiModelCapabilities 的子集）。 */
export interface CapOption {
  value: string
  label?: string
  enabled?: boolean
}

export interface RefImages {
  max: number
  min?: number
  required?: boolean
}

export interface RefCount {
  max: number
}

export interface ImageRules {
  edit: boolean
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

export interface TtsRules {
  voices: CapOption[]
  formats: CapOption[]
  speedRange?: { min: number; max: number }
  emotionModes?: CapOption[]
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
  kind: 'llm' | 'image' | 'video' | 'tts' | 'music' | string
  mode?: string
  referenceImages?: RefImages
  referenceAudios?: RefCount
  referenceVideos?: RefCount
  image?: ImageRules
  video?: VideoRules
  llm?: LlmRules
  tts?: TtsRules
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

export const REASONING_LEVELS: Array<[string, string]> = [
  ['minimal', '极低'],
  ['low', '低'],
  ['medium', '中'],
  ['high', '高'],
  ['xhigh', '极高'],
  ['max', '最高'],
]

export function enabledValues(options: CapOption[] | undefined): string[] {
  return (options ?? []).filter(option => option.enabled !== false).map(option => option.value)
}

export function ensureImageRules(rules: CapabilityRules): ImageRules {
  return {
    // 先展开已有对象：group/layer/stream/search/native 等新字段不能被默认值覆盖丢失。
    ...rules.image,
    edit: rules.image?.edit ?? false,
    async: rules.image?.async ?? false,
    tiers: rules.image?.tiers ?? [],
    aspects: rules.image?.aspects ?? [],
    pixels: rules.image?.pixels ?? {},
    counts: rules.image?.counts ?? [1],
    qualities: rules.image?.qualities ?? [],
  }
}
