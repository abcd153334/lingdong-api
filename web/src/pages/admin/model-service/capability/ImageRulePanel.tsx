import { toast } from 'sonner'

import { Field } from '@/components/common/Field'
import { Input } from '@/components/common/Input'
import { SwitchRow } from '@/components/common/SwitchRow'

import { CapSection } from './CapSection'
import { fillPresetPixels } from './imagePresets'
import { OptionChips } from './OptionChips'
import { enabledValues, ensureImageRules, validateImageMaskField, type CapabilityRules } from './rules'

export function ImageRulePanel({
  rules,
  onChange,
  disabled,
  configured,
}: {
  rules: CapabilityRules
  onChange: (rules: CapabilityRules) => void
  disabled?: boolean
  /** 已保存过能力规则的模型：禁止“重置为预设”覆盖官方像素矩阵。 */
  configured?: boolean
}) {
  const image = ensureImageRules(rules)
  const tiers = enabledValues(image.tiers)
  const aspects = enabledValues(image.aspects)
  const refs = rules.referenceImages ?? { max: 0 }

  function patch(next: Partial<typeof image>): void {
    onChange({ ...rules, image: { ...image, ...next } })
  }

  function patchRefs(next: Partial<typeof refs>): void {
    onChange({ ...rules, referenceImages: { ...refs, ...next } })
  }

  /** 新增档位/画幅时同步补齐新增行或列的像素，避免保存时才报缺格。 */
  function setTiers(values: string[]): void {
    const nextTiers = values.map((value) => image.tiers.find((option) => option.value === value) ?? { value })
    const { pixels } = fillPresetPixels(image.pixels, values, aspects, 'missing')
    patch({ tiers: nextTiers, pixels })
  }

  function setAspects(values: string[]): void {
    const nextAspects = values.map(
      (value) => image.aspects.find((option) => option.value === value) ?? { value },
    )
    const { pixels } = fillPresetPixels(image.pixels, tiers, values, 'missing')
    patch({ aspects: nextAspects, pixels })
  }

  function setCell(tier: string, aspect: string, value: string): void {
    const pixels = { ...image.pixels }
    const row = { ...(pixels[tier] ?? {}) }
    if (value.trim()) row[aspect] = value.trim()
    else delete row[aspect]
    pixels[tier] = row
    patch({ pixels })
  }

  function fillPresets(mode: 'missing' | 'all'): void {
    const result = fillPresetPixels(image.pixels, tiers, aspects, mode)
    patch({ pixels: result.pixels })
    if (result.filled > 0) toast.success(`已按预设填充 ${result.filled} 格`)
    else if (result.unfillable.length) toast.warning(`${result.unfillable.length} 格没有内置预设，需手填`)
    else toast('像素矩阵已是预设值')
  }

  const maskFieldError = validateImageMaskField(image.maskField)
  const matrixReady = tiers.length > 0 && aspects.length > 0
  const missingCount = matrixReady
    ? tiers.reduce(
        (sum, tier) => sum + aspects.filter((aspect) => !image.pixels[tier]?.[aspect]?.trim()).length,
        0,
      )
    : 0

  return (
    <>
      <CapSection icon="image" title="出图规格">
        <div className="form-grid">
          <Field label="分辨率档">
            <OptionChips
              values={tiers}
              onChange={setTiers}
              placeholder="+ 档位，如 2K"
              disabled={disabled}
            />
          </Field>
          <Field label="画幅">
            <OptionChips
              values={aspects}
              onChange={setAspects}
              placeholder="+ 画幅，如 16:9"
              disabled={disabled}
            />
          </Field>
          <Field label="质量档">
            <OptionChips
              values={enabledValues(image.qualities)}
              onChange={(values) => patch({ qualities: values.map((value) => ({ value })) })}
              placeholder="+ 质量，如 high"
              disabled={disabled}
            />
          </Field>
          <Field label="可选张数">
            <OptionChips
              values={image.counts.map(String)}
              numeric
              onChange={(values) => patch({ counts: values.map(Number).filter((n) => n >= 1) })}
              placeholder="+ 张数，如 4"
              disabled={disabled}
            />
          </Field>
        </div>
      </CapSection>

      <CapSection
        icon="grid3x3"
        title="像素矩阵"
        action={
          <>
            <span className="cap-sec__note">
              {matrixReady ? `${tiers.length} 档 × ${aspects.length} 画幅` : '待配置'}
              {missingCount ? ` · ${missingCount} 格待填` : ''}
            </span>
            <button
              type="button"
              className="btn btn-sm"
              onClick={() => fillPresets('missing')}
              disabled={disabled || !matrixReady}
            >
              补全空格
            </button>
            <button
              type="button"
              className="btn btn-sm"
              onClick={() => fillPresets('all')}
              disabled={disabled || !matrixReady || configured}
              title={configured ? '已配置模型不允许用通用预设覆盖官方像素矩阵；只可补全空格' : undefined}
            >
              重置为预设
            </button>
          </>
        }
      >
        {matrixReady ? (
          <div className="price-matrix">
            <table>
              <thead>
                <tr>
                  <th>画幅 \ 档位</th>
                  {tiers.map((tier) => (
                    <th key={tier}>{tier}</th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {aspects.map((aspect) => (
                  <tr key={aspect}>
                    <th>{aspect}</th>
                    {tiers.map((tier) => (
                      <td key={tier}>
                        <Input
                          value={image.pixels[tier]?.[aspect] ?? ''}
                          placeholder="1024x1024 / auto"
                          aria-label={`${tier} ${aspect} 像素`}
                          disabled={disabled}
                          onChange={(e) => setCell(tier, aspect, e.target.value)}
                        />
                      </td>
                    ))}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <div className="cap-empty">先在上方添加档位和画幅</div>
        )}
      </CapSection>

      <CapSection icon="attach" title="参考素材">
        <div className="form-grid">
          <Field label="参考图上限">
            <Input
              type="number"
              min={0}
              max={99}
              value={refs.max}
              disabled={disabled}
              onChange={(e) => patchRefs({ max: Number(e.target.value) })}
            />
          </Field>
          <Field label="参考图下限">
            <Input
              type="number"
              min={0}
              max={99}
              value={refs.min ?? 0}
              disabled={disabled}
              onChange={(e) => patchRefs({ min: Number(e.target.value) })}
            />
          </Field>
        </div>
      </CapSection>

      <CapSection icon="sliders" title="行为">
        <div className="form-grid">
          <Field
            label="蒙版字段"
            hint={maskFieldError}
            hintWarn={Boolean(maskFieldError)}
          >
            <Input
              value={image.maskField}
              placeholder="留空按渠道默认"
              disabled={disabled}
              onChange={(e) => patch({ maskField: e.target.value })}
              onBlur={() => {
                const trimmed = image.maskField.trim()
                patch({ maskField: trimmed })
              }}
            />
          </Field>
        </div>
        <div className="cap-switch-grid">
          <SwitchRow
            label="支持图片编辑"
            checked={image.edit}
            onChange={(on) => patch(on ? { edit: true } : { edit: false, editMask: false, editRegion: false })}
            disabled={disabled}
          />
          <SwitchRow
            label="原生蒙版编辑（透明=可修改）"
            checked={image.edit === true && image.editMask === true}
            onChange={(on) => patch({ editMask: on })}
            disabled={disabled || !image.edit}
          />
          <SwitchRow
            label="坐标区域编辑（bbox）"
            checked={image.edit === true && image.editRegion === true}
            onChange={(on) => patch({ editRegion: on })}
            disabled={disabled || !image.edit}
          />
          <SwitchRow
            label="参考图必填"
            checked={refs.required === true}
            onChange={(on) => patchRefs({ required: on })}
            disabled={disabled}
          />
          <SwitchRow
            label="允许异步任务"
            checked={image.async === true}
            onChange={(on) => patch({ async: on })}
            disabled={disabled}
          />
          <SwitchRow
            label="支持组图"
            checked={image.group === true}
            onChange={(on) => patch({ group: on })}
            disabled={disabled}
          />
          <SwitchRow
            label="支持图层拆分"
            checked={image.layer === true}
            onChange={(on) => patch({ layer: on })}
            disabled={disabled}
          />
          <SwitchRow
            label="支持流式出图"
            checked={image.stream === true}
            onChange={(on) => patch({ stream: on })}
            disabled={disabled}
          />
          <SwitchRow
            label="支持联网搜索"
            checked={image.search === true}
            onChange={(on) => patch({ search: on })}
            disabled={disabled}
          />
          <SwitchRow
            label="接受原生参数"
            checked={image.native === true}
            onChange={(on) => patch({ native: on })}
            disabled={disabled}
          />
        </div>
      </CapSection>
    </>
  )
}
