import { useMemo } from "react";

import { Checkbox } from "@/components/common/Checkbox";
import { Tip } from "@/components/common/Tip";
import { Tag } from "@/components/common/StatusTag";
import type { SchemaCapability, SchemaEndpoint } from "@/lib/api/schema";
import { MODALITY_LABELS } from "@/lib/format";
import type { Modality } from "@/types";

/**
 * 端点编辑器（v4 单一结构，2026-12-01 方案）：
 *
 *   当前模态组 —— **直接平铺，不折叠**（组头 + 2-3 行；单端点模态自然只有
 *   1 行，「免选择器」由结构直接成立，不再有形态 A/B 判定）。
 *
 *   跨模态区 —— **增量添加器**：已勾选的跨模态端点以 chips 显示在明面
 *   （× 移除）；添加器是默认收起的原位 `<details>`，展开后按模态分组，
 *   组内只列**尚未勾选**的端点。绝大多数模型跨模态区视觉成本 ≈ 1 行。
 *
 * 行面定稿：32px 单行、key 用 mono、「推荐」小标只标当前模态的策划集、
 * 说明（desc + method path）收进问号 Tip。目录级能力引用**不显示**
 * （对当前模型零信息量，v4 D3）；唯一保留的自洽警示 = 模型自己声明了
 * 引用该端点的能力却未勾选 → 行下 warning 小字，不阻断保存。
 *
 * 语义（不变量，沿用 v3）：
 *   - 勾选 = 显式承诺（进文档、进 /v1/models、参与能力推断与绑定校验）；
 *     留空 = 隐式兜底（运行期按模态放行，文档不承诺）。
 *   - desc / recommended 都来自 catalog（后端 apidoc 是唯一真相源），
 *     前端零端点语义常量。
 *   - 不在闭集里的历史脏值：warning 芯片显示 + 「清理」，不静默丢弃。
 */

/**
 * 推荐集（预选策划集）的**唯一前端派生点**：从 catalog 的 `recommended`
 * 标记取当前模态的预选键。新建弹窗的一次性预填与「恢复推荐」都走这里。
 */
export function recommendedEndpointsOf(catalog: SchemaEndpoint[], modality: Modality): string[] {
  return catalog.filter((e) => e.modality === modality && e.recommended).map((e) => e.key);
}

/** 行面：checkbox ｜ key(mono) ｜ 推荐标 ｜ 问号 Tip；自洽缺口在行下另起一行。 */
function EndpointRow({
  endpoint,
  checked,
  showRecommended,
  missing,
  onToggle,
}: {
  endpoint: SchemaEndpoint;
  checked: boolean;
  showRecommended: boolean;
  missing: string[];
  onToggle: () => void;
}) {
  return (
    <>
      <div className="ms-ep-row">
        <Checkbox label={endpoint.key} checked={checked} onChange={onToggle} testId={`ep-${endpoint.key}`} />
        {showRecommended && endpoint.recommended ? <span className="ms-ep-badge">推荐</span> : null}
        <Tip text={[endpoint.desc, `${endpoint.method} ${endpoint.path}`].filter(Boolean).join(" · ")} />
      </div>
      {missing.length > 0 && (
        <div className="ms-ep-missing small">
          已声明能力 {missing.join(" · ")} 但未勾选其端点，文档不会出现该能力
        </div>
      )}
    </>
  );
}

export function EndpointEditor({
  catalog,
  capabilities,
  modality,
  value,
  onChange,
  declaredCapabilities = [],
  inSale = false,
}: {
  catalog: SchemaEndpoint[];
  capabilities: SchemaCapability[];
  modality: Modality;
  value: string[];
  onChange: (endpoints: string[]) => void;
  /** 模型**自己声明**的能力 key（编辑态来自库存；新建为空 —— 能力由预设写入，本页不编辑）。 */
  declaredCapabilities?: string[];
  /** 编辑态且模型启用中（在售）：扩大声明集保存时，每个端点仍需启用绑定承接。 */
  inSale?: boolean;
}) {
  const catalogKeys = useMemo(() => new Set(catalog.map((e) => e.key)), [catalog]);

  const stale = value.filter((k) => !catalogKeys.has(k));
  const currentModality = useMemo(() => catalog.filter((e) => e.modality === modality), [catalog, modality]);
  const otherModality = useMemo(() => catalog.filter((e) => e.modality !== modality), [catalog, modality]);

  // 自洽缺口：模型声明的能力里，引用了某端点但该端点未勾选。
  // 只看「本模型声明」的能力——目录级引用与当前模型无关，不显示（v4 D3）。
  const missingByEndpoint = useMemo(() => {
    const m = new Map<string, string[]>();
    for (const c of capabilities) {
      if (!c.endpoint || !declaredCapabilities.includes(c.key)) continue;
      if (value.includes(c.endpoint)) continue;
      const arr = m.get(c.endpoint) ?? [];
      arr.push(c.label || c.key);
      m.set(c.endpoint, arr);
    }
    return m;
  }, [capabilities, declaredCapabilities, value]);

  const toggle = (key: string) => {
    onChange(value.includes(key) ? value.filter((k) => k !== key) : [...value, key]);
  };
  const cleanStale = () => onChange(value.filter((k) => catalogKeys.has(k)));
  const restoreRecommended = () => onChange(recommendedEndpointsOf(catalog, modality));

  // 已勾选的跨模态端点 = 明面 chips（× 移除）。
  const crossSelected = value.filter((k) => catalogKeys.has(k) && !currentModality.some((e) => e.key === k));

  // 添加器分组：其他模态中**尚未勾选**的端点，按模态分组（组头用中文名）。
  const adderGroups = useMemo(() => {
    const groups = new Map<string, SchemaEndpoint[]>();
    for (const e of otherModality) {
      if (value.includes(e.key)) continue;
      const arr = groups.get(e.modality) ?? [];
      arr.push(e);
      groups.set(e.modality, arr);
    }
    return [...groups.entries()];
  }, [otherModality, value]);

  const renderRow = (e: SchemaEndpoint, inCurrentModality: boolean) => (
    <EndpointRow
      key={e.key}
      endpoint={e}
      checked={value.includes(e.key)}
      showRecommended={inCurrentModality}
      missing={missingByEndpoint.get(e.key) ?? []}
      onToggle={() => toggle(e.key)}
    />
  );

  const staleBlock =
    stale.length > 0 ? (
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
    ) : null;

  const noneDeclaredInModality = currentModality.length > 0 && !currentModality.some((e) => value.includes(e.key));

  return (
    <div className="ms-endpoints">
      {/* 当前模态组：直接平铺，不折叠（v4 D1） */}
      <div className="ms-ep-group">
        <div className="ms-ep-group__head">
          <span>
            {MODALITY_LABELS[modality] ?? modality}端点 · {currentModality.length} 项
          </span>
          <span className="ms-ep-group__tools">
            {inSale && <span className="muted small">保存时每个已声明端点仍需有启用绑定承接</span>}
            <button type="button" className="btn btn-sm" onClick={restoreRecommended} data-testid="ep-restore">
              恢复推荐
            </button>
          </span>
        </div>
        {currentModality.length ? (
          currentModality.map((e) => renderRow(e, true))
        ) : (
          <span className="muted small">该模态没有可声明的端点</span>
        )}
        {noneDeclaredInModality && (
          <span className="ms-ep-ref muted small">未勾选 = 运行按模态兜底，不会出现在接入文档里</span>
        )}
      </div>

      {/* 跨模态增量添加器：已选 chips 明面 + 默认收起的分组 details（v4 D2） */}
      {otherModality.length > 0 && (
        <div className="ms-ep-cross">
          {crossSelected.length > 0 && (
            <div className="ms-ep-chips">
              {crossSelected.map((k) => (
                <span key={k} className="ms-ep-chip">
                  {k}
                  <button
                    type="button"
                    className="ms-ep-chip__x"
                    aria-label={`移除 ${k}`}
                    data-testid={`ep-remove-${k}`}
                    onClick={() => toggle(k)}
                  >
                    ×
                  </button>
                </span>
              ))}
            </div>
          )}
          <details className="ms-ep-fold">
            <summary>
              跨模态端点 · 按模态添加
              {adderGroups.length === 0 && <span className="muted small">（已全部添加）</span>}
            </summary>
            <div className="ms-ep-fold__body">
              {adderGroups.length === 0 ? (
                <span className="muted small">其余模态的端点都已添加，移除上方标签后可重新选择</span>
              ) : (
                adderGroups.map(([mod, eps]) => (
                  <div key={mod} className="ms-ep-fold__group">
                    <div className="ms-ep-fold__ghead">{MODALITY_LABELS[mod as Modality] ?? mod}</div>
                    {eps.map((e) => renderRow(e, false))}
                  </div>
                ))
              )}
            </div>
          </details>
        </div>
      )}

      {staleBlock}
    </div>
  );
}
