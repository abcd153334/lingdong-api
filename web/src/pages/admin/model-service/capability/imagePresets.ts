import type { CapOption } from './rules'
import { ensureImageRules, type CapabilityRules } from './rules'

/**
 * 图片像素预设（与桌面端 `packages/ai-core/src/meta/pixel-presets.json` 对齐）。
 *
 * 预设表只服务**新建通用图片模型**的空值填充；Seedream 的权威像素矩阵来自
 * 后端 `rules.pixels`（官方 facts 表），已配置模型不允许用本表覆盖。
 * 表里没有的组合按长边推导。
 */
export const AUTO_ASPECTS = new Set(['auto', 'adaptive'])

const PRESET_PIXELS: Record<string, Record<string, string>> = {
  '1K': {
    '1:1': '1024x1024',
    '16:9': '1280x720',
    '9:16': '720x1280',
    '4:3': '1152x864',
    '3:4': '864x1152',
    '3:2': '1536x1024',
    '2:3': '1024x1536',
    '5:4': '1120x896',
    '4:5': '896x1120',
    '21:9': '1456x624',
    '9:21': '624x1456',
    '1:3': '688x2048',
    '3:1': '2048x688',
    '2:1': '1536x768',
    '1:2': '768x1536',
  },
  // 1.5K 是 Seedream 5.5 / 5.0 pro / flash 的正式档位（与 1K 同价）。
  // 这里只服务“补全空格”；Seedream 的权威矩阵来自后端 rules.pixels。
  '1.5K': {
    '1:1': '1536x1536',
    '4:3': '1792x1344',
    '3:4': '1344x1792',
    '16:9': '2048x1152',
    '9:16': '1152x2048',
    '3:2': '1872x1248',
    '2:3': '1248x1872',
    '21:9': '2352x1008',
    '4:5': '1344x1680',
    '5:4': '1680x1344',
  },
  '2K': {
    '1:1': '2048x2048',
    '16:9': '2048x1152',
    '9:16': '1152x2048',
    '4:3': '2304x1728',
    '3:4': '1728x2304',
    '3:2': '2048x1360',
    '2:3': '1360x2048',
    '5:4': '2240x1792',
    '4:5': '1792x2240',
    '21:9': '2912x1248',
    '9:21': '1248x2912',
    '1:3': '1280x3840',
    '3:1': '3840x1280',
    '2:1': '3072x1536',
    '1:2': '1536x3072',
  },
  '4K': {
    '1:1': '2880x2880',
    '16:9': '3840x2160',
    '9:16': '2160x3840',
    '4:3': '3264x2448',
    '3:4': '2448x3264',
    '3:2': '3504x2336',
    '2:3': '2336x3504',
    '5:4': '3200x2560',
    '4:5': '2560x3200',
    '21:9': '3840x1648',
    '9:21': '1648x3840',
    '2:1': '3840x1920',
    '1:2': '1920x3840',
  },
}

export const PRESET_TIERS = ['1K', '2K', '4K']

const TIER_LONG_EDGE: Record<string, number> = {
  '1K': 1024,
  '1.5K': 1536,
  '2K': 2048,
  '3K': 3072,
  '4K': 4096,
  '5K': 5120,
}

const DERIVE_MAX_EDGE = 3840

function align16(n: number): number {
  return Math.max(16, Math.round(n / 16) * 16)
}

function parseAspect(aspect: string): { w: number; h: number } | undefined {
  const match = /^(\d+)\s*:\s*(\d+)$/.exec(aspect.trim())
  if (!match) return undefined
  const w = Number(match[1])
  const h = Number(match[2])
  return w > 0 && h > 0 ? { w, h } : undefined
}

export function presetAspects(): string[] {
  return Object.keys(PRESET_PIXELS['1K'])
}

export function derivePixel(tier: string, aspect: string): string | undefined {
  if (AUTO_ASPECTS.has(aspect)) return 'auto'
  const preset = PRESET_PIXELS[tier]?.[aspect]
  if (preset) return preset

  const longEdge = TIER_LONG_EDGE[tier]
  const parsed = parseAspect(aspect)
  if (!longEdge || !parsed) return undefined

  const base = Math.min(longEdge, DERIVE_MAX_EDGE)
  const width = parsed.w >= parsed.h ? align16(base) : align16((base * parsed.w) / parsed.h)
  const height = parsed.w >= parsed.h ? align16((base * parsed.h) / parsed.w) : align16(base)
  return `${width}x${height}`
}

/** 按预设补格：`missing` 只补空格，`all` 覆盖已有值。 */
export function fillPresetPixels(
  pixels: Record<string, Record<string, string>>,
  tiers: readonly string[],
  aspects: readonly string[],
  mode: 'missing' | 'all',
): { pixels: Record<string, Record<string, string>>; filled: number; unfillable: string[] } {
  const next: Record<string, Record<string, string>> = {}
  for (const [tier, row] of Object.entries(pixels)) next[tier] = { ...row }

  const unfillable: string[] = []
  let filled = 0
  for (const tier of tiers) {
    const row = next[tier] ?? {}
    for (const aspect of aspects) {
      if (mode === 'missing' && row[aspect]?.trim()) continue
      const value = derivePixel(tier, aspect)
      if (!value) {
        unfillable.push(`${tier} × ${aspect}`)
        continue
      }
      if (row[aspect] !== value) {
        row[aspect] = value
        filled++
      }
    }
    next[tier] = row
  }
  return { pixels: next, filled, unfillable }
}

function mergeOptions(existing: CapOption[], presets: readonly string[]): CapOption[] {
  const byValue = new Map(existing.map((option) => [option.value, option]))
  const merged = presets.map((value) => byValue.get(value) ?? { value })
  for (const option of existing) {
    if (!presets.includes(option.value)) merged.push(option)
  }
  return merged
}

/**
 * 新建图片模型时的默认能力：预置桌面端画幅、1K/2K/4K 档位，并把矩阵填满。
 * 已有配置只并入缺失的档位/画幅，不覆盖管理员已填的像素。
 */
export function withImagePresetDefaults(rules: CapabilityRules): CapabilityRules {
  const image = ensureImageRules(rules)
  const tiers = mergeOptions(image.tiers, PRESET_TIERS)
  const aspects = mergeOptions(image.aspects, presetAspects())
  const activeTiers = tiers.filter((option) => option.enabled !== false).map((option) => option.value)
  const activeAspects = aspects.filter((option) => option.enabled !== false).map((option) => option.value)
  const { pixels } = fillPresetPixels(image.pixels, activeTiers, activeAspects, 'missing')
  return { ...rules, kind: 'image', image: { ...image, tiers, aspects, pixels } }
}
