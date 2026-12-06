import { describe, expect, it } from 'vitest'

import {
  PRESET_TIERS,
  fillPresetPixels,
  presetAspects,
  withImagePresetDefaults,
} from '@/pages/admin/model-service/capability/imagePresets'
import type { CapabilityRules } from '@/pages/admin/model-service/capability/rules'

describe('图片像素预设', () => {
  it('1K/2K/4K × 全部内置画幅都能补出合法像素', () => {
    const aspects = presetAspects()
    const result = fillPresetPixels({}, PRESET_TIERS, aspects, 'missing')

    expect(result.unfillable).toEqual([])
    expect(Object.keys(result.pixels)).toEqual(PRESET_TIERS)
    for (const tier of PRESET_TIERS) {
      for (const aspect of aspects) {
        expect(result.pixels[tier][aspect]).toMatch(/^\d+x\d+$/)
      }
    }
    // 4K 的 1:3 / 3:1 没有预设行，按长边推导兜底
    expect(result.pixels['4K']['1:3']).toBe('1280x3840')
    expect(result.pixels['4K']['3:1']).toBe('3840x1280')
  })

  it('新建图片模型带出默认画幅与 1K/2K/4K，并填满矩阵', () => {
    const rules: CapabilityRules = {
      kind: 'image',
      image: { edit: false, tiers: [], aspects: [], pixels: {}, counts: [1] },
    }
    const next = withImagePresetDefaults(rules)

    expect(next.image?.tiers.map((option) => option.value)).toEqual(PRESET_TIERS)
    expect(next.image?.aspects.map((option) => option.value)).toEqual(presetAspects())
    for (const tier of PRESET_TIERS) {
      for (const aspect of presetAspects()) {
        expect(next.image?.pixels[tier][aspect]).toBeTruthy()
      }
    }
  })

  it('1.5K 的 8 个官方像素可补全', () => {
    const aspects = presetAspects()
    const result = fillPresetPixels({}, ['1.5K'], aspects, 'missing')
    expect(result.unfillable).toEqual([])
    expect(result.pixels['1.5K']?.['1:1']).toBe('1536x1536')
    expect(result.pixels['1.5K']?.['16:9']).toBe('2048x1152')
    expect(result.pixels['1.5K']?.['21:9']).toBe('2352x1008')
  })

  it('能力新字段在编辑时不会丢失', () => {
    const rules: CapabilityRules = {
      kind: 'image',
      image: { edit: true, layer: true, native: true, stream: false, tiers: [], aspects: [], pixels: {}, counts: [1] },
    }
    const next = withImagePresetDefaults(rules)
    expect(next.image?.layer).toBe(true)
    expect(next.image?.native).toBe(true)
    expect(next.image?.stream).toBe(false)
  })

  it('已填像素不被覆盖', () => {
    const rules: CapabilityRules = {
      kind: 'image',
      image: {
        edit: false,
        tiers: [{ value: '2K' }],
        aspects: [{ value: '1:1' }],
        pixels: { '2K': { '1:1': '3000x3000' } },
        counts: [1],
      },
    }
    const next = withImagePresetDefaults(rules)
    expect(next.image?.pixels['2K']['1:1']).toBe('3000x3000')
  })
})
