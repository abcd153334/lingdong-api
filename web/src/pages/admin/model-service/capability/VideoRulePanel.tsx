import { Checkbox } from '@/components/common/Checkbox'
import { Field } from '@/components/common/Field'
import { Input } from '@/components/common/Input'
import { SwitchRow } from '@/components/common/SwitchRow'

import { CapSection } from './CapSection'
import { DurationRangeField } from './DurationRangeField'
import { OptionChips } from './OptionChips'
import { enabledValues, type CapabilityRules, type DurationGroup, type VideoRules } from './rules'

function ensureVideo(rules: CapabilityRules): VideoRules {
  return {
    aspects: rules.video?.aspects ?? [],
    resolutions: rules.video?.resolutions ?? [],
    durationGroups: rules.video?.durationGroups ?? [],
    audio: rules.video?.audio ?? false,
    firstLastFrame: rules.video?.firstLastFrame ?? false,
  }
}

export function VideoRulePanel({
  rules,
  onChange,
  disabled,
}: {
  rules: CapabilityRules
  onChange: (rules: CapabilityRules) => void
  disabled?: boolean
}) {
  const video = ensureVideo(rules)
  const aspectValues = enabledValues(video.aspects)
  const resolutionValues = enabledValues(video.resolutions)
  const refImages = rules.referenceImages ?? { max: 0 }
  const refAudios = rules.referenceAudios ?? { max: 0 }
  const refVideos = rules.referenceVideos ?? { max: 0 }

  function patch(next: Partial<VideoRules>): void {
    onChange({ ...rules, video: { ...video, ...next } })
  }

  function patchGroup(index: number, next: Partial<DurationGroup>): void {
    const groups = video.durationGroups.map((group, i) => (i === index ? { ...group, ...next } : group))
    patch({ durationGroups: groups })
  }

  return (
    <>
      <CapSection icon="video" title="出片规格">
        <div className="form-grid">
          <Field label="画幅">
            <OptionChips
              values={aspectValues}
              onChange={(values) => patch({ aspects: values.map((value) => ({ value })) })}
              placeholder="+ 画幅，如 16:9"
              disabled={disabled}
            />
          </Field>
          <Field label="分辨率">
            <OptionChips
              values={resolutionValues}
              onChange={(values) => patch({ resolutions: values.map((value) => ({ value })) })}
              placeholder="+ 分辨率，如 1080p"
              disabled={disabled}
            />
          </Field>
        </div>
      </CapSection>

      <CapSection
        icon="clock"
        title="时长组合"
        action={
          <button
            type="button"
            className="btn btn-sm"
            disabled={disabled}
            onClick={() =>
              patch({
                durationGroups: [...video.durationGroups, { durations: [], resolutions: [...resolutionValues] }],
              })
            }
          >
            添加组合
          </button>
        }
      >
        {video.durationGroups.length === 0 ? <div className="cap-empty">还没有时长组合</div> : null}
        {video.durationGroups.map((group, index) => (
          <div key={index} className="cap-sub">
            <div className="cap-sub__head">
              <span>组合 {index + 1}</span>
              <button
                type="button"
                className="btn btn-sm"
                disabled={disabled}
                onClick={() => patch({ durationGroups: video.durationGroups.filter((_, i) => i !== index) })}
              >
                删除
              </button>
            </div>
            <Field label="时长范围（秒）">
              <DurationRangeField
                values={group.durations}
                disabled={disabled}
                onChange={(values) => patchGroup(index, { durations: values })}
              />
            </Field>
            <Field label="支持的分辨率">
              {resolutionValues.length ? (
                <div className="cap-check-grid">
                  {resolutionValues.map((resolution) => (
                    <Checkbox
                      key={resolution}
                      label={resolution}
                      checked={group.resolutions.includes(resolution)}
                      disabled={disabled}
                      onChange={(on) =>
                        patchGroup(index, {
                          resolutions: on
                            ? [...group.resolutions, resolution]
                            : group.resolutions.filter((item) => item !== resolution),
                        })
                      }
                    />
                  ))}
                </div>
              ) : (
                <span className="cap-empty">先在上方配置分辨率</span>
              )}
            </Field>
          </div>
        ))}
      </CapSection>

      <CapSection icon="sliders" title="生成行为">
        <div className="cap-switch-grid">
          <SwitchRow
            label="支持首尾帧"
            checked={video.firstLastFrame === true}
            disabled={disabled}
            onChange={(on) => patch({ firstLastFrame: on })}
          />
          <SwitchRow
            label="音画同步"
            checked={video.audio}
            disabled={disabled}
            onChange={(on) => patch({ audio: on })}
          />
        </div>
      </CapSection>

      <CapSection icon="attach" title="参考素材">
        <div className="form-grid">
          <Field label="参考图上限">
            <Input
              type="number"
              min={0}
              max={99}
              value={refImages.max}
              disabled={disabled}
              onChange={(e) => onChange({ ...rules, referenceImages: { ...refImages, max: Number(e.target.value) } })}
            />
          </Field>
          <Field label="参考音频上限">
            <Input
              type="number"
              min={0}
              max={99}
              value={refAudios.max}
              disabled={disabled}
              onChange={(e) => onChange({ ...rules, referenceAudios: { ...refAudios, max: Number(e.target.value) } })}
            />
          </Field>
          <Field label="参考视频上限">
            <Input
              type="number"
              min={0}
              max={99}
              value={refVideos.max}
              disabled={disabled}
              onChange={(e) => onChange({ ...rules, referenceVideos: { ...refVideos, max: Number(e.target.value) } })}
            />
          </Field>
        </div>
      </CapSection>
    </>
  )
}
