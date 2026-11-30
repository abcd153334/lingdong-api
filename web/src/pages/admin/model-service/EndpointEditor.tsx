import { useMemo } from "react";

import { Checkbox } from "@/components/common/Checkbox";
import { Tag } from "@/components/common/StatusTag";
import type { SchemaCapability, SchemaEndpoint } from "@/lib/api/schema";
import { MODALITY_LABELS } from "@/lib/format";
import type { Modality } from "@/types";

/**
 * 端点编辑器：从 schema 目录渲染端点勾选。
 *
 * 语义（见设计方案 §3）：
 *   - 主文案用 **key**（`images/generations`，协议标识不翻译），副文案 `POST /v1/...`；
 *   - 分组头用前端 MODALITY_LABELS（与模态选择器同源，避免"音频 vs 语音"打架）；
 *   - 跨模态端点（逃生口）移入折叠区「其他模态」，不标红、不警告；
 *   - 每个端点后标注「被哪个能力引用」（只读提示，不阻断）；
 *   - 不在闭集里的历史脏值：以 warning 芯片显示，提供「清理」，不静默丢弃。
 */
export function EndpointEditor({
  catalog,
  capabilities,
  modality,
  value,
  onChange,
}: {
  catalog: SchemaEndpoint[];
  capabilities: SchemaCapability[];
  modality: Modality;
  value: string[];
  onChange: (endpoints: string[]) => void;
}) {
  const catalogKeys = useMemo(() => new Set(catalog.map((e) => e.key)), [catalog]);

  // 历史脏值：库里存在但不在闭集里的端点（保存只校验新增键，存量放行）。
  const stale = value.filter((k) => !catalogKeys.has(k));
  const currentModality = catalog.filter((e) => e.modality === modality);
  const otherModality = catalog.filter((e) => e.modality !== modality);

  const capByEndpoint = useMemo(() => {
    const m = new Map<string, string[]>();
    for (const c of capabilities) {
      if (!c.endpoint) continue;
      const arr = m.get(c.endpoint) ?? [];
      arr.push(c.label || c.key);
      m.set(c.endpoint, arr);
    }
    return m;
  }, [capabilities]);

  const toggle = (key: string) => {
    onChange(value.includes(key) ? value.filter((k) => k !== key) : [...value, key]);
  };
  const cleanStale = () => onChange(value.filter((k) => catalogKeys.has(k)));

  const renderRow = (e: SchemaEndpoint) => {
    const refs = capByEndpoint.get(e.key);
    return (
      <div key={e.key} className="ms-ep-row">
        <Checkbox
          label={e.key}
          sublabel={`${e.method} ${e.path}`}
          checked={value.includes(e.key)}
          onChange={() => toggle(e.key)}
          testId={`ep-${e.key}`}
        />
        {refs?.length ? <span className="ms-ep-ref muted small">← 能力 {refs.join(" · ")}</span> : null}
      </div>
    );
  };

  return (
    <div className="ms-endpoints">
      <div className="ms-ep-group">
        <div className="ms-ep-group__head">{MODALITY_LABELS[modality] ?? modality}</div>
        {currentModality.length ? (
          currentModality.map(renderRow)
        ) : (
          <span className="muted small">该模态没有可声明的端点</span>
        )}
      </div>
      {otherModality.length > 0 && (
        <details className="ms-ep-group ms-ep-group--folded">
          <summary className="ms-ep-group__head">其他模态（跨模态复用） · {otherModality.length} 项</summary>
          {otherModality.map(renderRow)}
        </details>
      )}
      {stale.length > 0 && (
        <div className="ms-ep-stale">
          <span className="muted small">不在平台清单里的写法：</span>
          {stale.map((k) => (
            <Tag key={k} tone="warning">
              {k}
            </Tag>
          ))}
          <button type="button" className="btn btn-sm" onClick={cleanStale}>
            清理
          </button>
        </div>
      )}
    </div>
  );
}
