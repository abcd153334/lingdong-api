import { useEffect, useMemo, useRef, useState } from "react";
import { toast } from "sonner";

import { confirmDialog } from "@/components/common/ConfirmDialog";
import { Dialog } from "@/components/common/Dialog";
import { EmptyState } from "@/components/common/EmptyState";
import { EntityCell } from "@/components/common/EntityCell";
import { Field } from "@/components/common/Field";
import { SwitchRow } from "@/components/common/SwitchRow";
import { Tag } from "@/components/common/StatusTag";
import { useModelBindingsQuery, useApplyModelBindingsMutation } from "@/lib/api";
import { ApiError } from "@/lib/apiClient";
import type { ChannelItem, ModelBindingRow } from "@/types";

/**
 * 绑定渠道面板（整组 PUT，取代旧的单条 BindDialog）。
 *
 * 语义核心（见设计方案 §4）：整组保存 = "未提交即删除"。因此安全边界全在
 * **草稿的构造方式**上：
 *   - 草稿**只**由 GET 返回的 `bindings[]` 构造，渠道信息（名称/状态/分组）只用于
 *     展示与候选过滤，绝不参与草稿 —— 渠道列表少一行时草稿也不会跟着少一行，
 *     也就不会"渠道列表还没回来 → 整组保存静默解绑"（§4.3 / M1）。
 *   - 保存时只提交草稿里的 channel_id 集合，绝不按渲染的行重拼。
 *   - 版本 CAS（409 model_conflict）负责并发：别人先改 → 重取快照、保留草稿。
 *
 * 行状态机（§4.4）：未绑定候选 / 已绑定·启用 / 绑定停用 / 渠道停用 四态，
 * 只有"新增"受渠道状态与模态约束；存量绑定（哪怕渠道停用）都可改可解绑。
 */
export function BindingsDialog({
  open,
  modelId,
  channels,
  highlightChannelId,
  onClose,
  onSaved,
}: {
  open: boolean;
  /** 要编辑的模型 id；null 时不请求（面板常驻，关闭态不发请求） */
  modelId: string | null;
  /** 全量渠道（来自页面顶部 page:0 拉取）；只用于展示与候选过滤，不参与草稿 */
  channels: ChannelItem[];
  /** 从渠道视图打开时，高亮当前渠道这一行 */
  highlightChannelId?: number | null;
  onClose: () => void;
  /** 保存成功回调（列表据此失效/刷新；本组件自身也会失效绑定缓存） */
  onSaved?: () => void;
}) {
  const q = useModelBindingsQuery(open ? modelId : null);
  const apply = useApplyModelBindingsMutation();

  /** 草稿：由 GET 的 bindings[] 构造，key = channel_id。 */
  const [draft, setDraft] = useState<Map<number, ModelBindingRow> | null>(null);
  /** 快照：打开时 GET 返回的那一份，用于"无改动禁用"与"关闭二次确认"。 */
  const [snapshot, setSnapshot] = useState<Map<number, ModelBindingRow> | null>(null);
  /** 保存后回填的新版本号（GET 的 model.version 只是打开那一刻的）。 */
  const [version, setVersion] = useState<number>(0);
  /** 409 后的刷新横幅：保留草稿、覆盖快照。 */
  const [conflict, setConflict] = useState(false);
  /** 关闭时弹过二次确认的话，这次 onClose 直接放行（避免死循环）。 */
  const closingRef = useRef(false);

  /** 是否已经完成过首次草稿构造（区分初始加载 vs 409 冲突后的 refetch）。 */
  const initializedRef = useRef(false);

  // 打开模型变化时重置面板：草稿/快照都清空，等 GET 回来再构造。
  useEffect(() => {
    if (open) {
      initializedRef.current = false;
      setDraft(null);
      setSnapshot(null);
      setVersion(0);
      setConflict(false);
      closingRef.current = false;
    }
  }, [open, modelId]);

  // GET 成功 → 构造草稿与快照（两者都是 bindings[] 的副本；只有一次构造，M1）。
  //
  // 区分两种情形：
  //   - 初始加载：草稿与快照都从 GET 构造；
  //   - 409 冲突后的 refetch：**只**更新快照与新版本，草稿保留
  //     （否则一次刷新就把用户没保存的改动冲掉，违背 §4.7「保留草稿」）。
  useEffect(() => {
    if (!open || !q.data) return;
    const map = new Map<number, ModelBindingRow>();
    for (const b of q.data.bindings) map.set(b.channel_id, b);
    if (!initializedRef.current) {
      setDraft(new Map(map));
      setConflict(false);
      initializedRef.current = true;
    }
    setSnapshot(new Map(map));
    setVersion(q.data.model.version);
  }, [open, q.data]);

  const channelById = useMemo(() => {
    const m = new Map<number, ChannelItem>();
    for (const c of channels) m.set(c.id, c);
    return m;
  }, [channels]);

  /** 该渠道是否在草稿里被勾选（有绑定行）。 */
  const isBound = (ch: number) => draft?.has(ch) ?? false;

  /** 是否有未保存改动（逐行比，D6）。 */
  const dirty = useMemo(() => {
    if (!draft || !snapshot) return false;
    if (draft.size !== snapshot.size) return true;
    for (const [ch, b] of draft) {
      const s = snapshot.get(ch);
      if (!s) return true;
      if (
        s.upstream_model !== b.upstream_model ||
        s.weight !== b.weight ||
        s.priority !== b.priority ||
        s.enabled !== b.enabled
      ) {
        return true;
      }
    }
    return false;
  }, [draft, snapshot]);

  const model = q.data?.model;
  const fit = q.data?.fit ?? {};

  // 端点覆盖（§4.6）：已声明端点逐个检查是否有「勾选 ∧ 启用 ∧ 渠道启用 ∧ fit 覆盖」的行。
  const coverageGap = useMemo(() => {
    if (!model || !draft) return [] as string[];
    if (model.endpoints.length === 0) return [];
    const endpoints = model.endpoints;
    const missing: string[] = [];
    for (const ep of endpoints) {
      let covered = false;
      for (const [ch, b] of draft) {
        if (!b.enabled) continue;
        const c = channelById.get(ch);
        if (!c || c.status !== 1) continue;
        const f = fit[c.adapter_id];
        if (f && f.modality_ok && !f.missing_endpoints.includes(ep)) {
          covered = true;
          break;
        }
      }
      if (!covered) missing.push(ep);
    }
    return missing;
  }, [model, draft, channelById, fit]);

  /** 当前模型是否"零可用"（没有任何启用绑定落在启用渠道上）。 */
  const usableCount = useMemo(() => {
    if (!draft) return 0;
    let n = 0;
    for (const [ch, b] of draft) {
      if (!b.enabled) continue;
      const c = channelById.get(ch);
      if (c && c.status === 1) n++;
    }
    return n;
  }, [draft, channelById]);

  /** 预计占比：同优先级内 (w+10)/Σ(w+10)，按渠道权重现算，不写死。 */
  const weightShare = (ch: number, w: number, priority: number): number | null => {
    if (!draft) return null;
    let sum = 0;
    let target = 0;
    for (const [id, b] of draft) {
      if (b.priority !== priority) continue;
      const c = channelById.get(id);
      if (!c || c.status !== 1) continue;
      sum += b.weight + 10;
      if (id === ch) target = b.weight + 10;
    }
    return sum > 0 ? target / sum : null;
  };

  // 候选渠道（§4.5）：可新增 = status=1 ∧ fit.modality_ok ∧ 未绑定。
  const candidateChannels = useMemo(() => {
    return channels.filter((c) => {
      if (isBound(c.id)) return false;
      if (c.status !== 1) return false;
      const f = fit[c.adapter_id];
      return !!f && f.modality_ok;
    });
  }, [channels, draft, fit]);

  // 已绑定渠道（含停用渠道的存量绑定，§4.4 必须列出且可改可解绑）。
  const boundChannels = useMemo(() => {
    const out: ChannelItem[] = [];
    if (!draft) return out;
    for (const [ch] of draft) {
      const c = channelById.get(ch);
      if (c) {
        out.push(c);
      } else {
        // 渠道已被删除：仍保留这一行以便解绑（整组保存时它会被差量删除）。
        out.push({
          id: ch,
          name: `#${ch}`,
          icon: "",
          icon_url: "",
          adapter_id: "",
          base_url: "",
          multi_key_mode: "polling" as ChannelItem["multi_key_mode"],
          groups: [],
          weight: 1,
          priority: 1,
          rpm_limit: 0,
          max_concurrency: 0,
          inflight: 0,
          inflight_limit: 0,
          status: 2,
          auto_ban: false,
          balance_cny: null,
          key_count: 0,
          key_enabled_count: 0,
          switch_key_retry: false,
          version: 0,
          health: { fail_rate: 0, success_count: 0, fail_count: 0 } as ChannelItem["health"],
          adapter_config: {},
          bound_models: [],
        });
      }
    }
    return out;
  }, [draft, channelById]);

  // "没列出来的"（§4.5 底部汇总）：停用/不承接模态的渠道数。
  const hiddenCount = useMemo(() => {
    return channels.filter((c) => {
      if (isBound(c.id)) return false;
      if (c.status !== 1) return true;
      const f = fit[c.adapter_id];
      return !f || !f.modality_ok;
    }).length;
  }, [channels, draft, fit]);

  const toggleBound = (ch: number) => {
    setDraft((prev) => {
      if (!prev) return prev;
      const next = new Map(prev);
      if (next.has(ch)) {
        next.delete(ch);
      } else {
        next.set(ch, { channel_id: ch, upstream_model: "", weight: 1, priority: 1, enabled: true });
      }
      return next;
    });
  };

  const updateField = (ch: number, patch: Partial<ModelBindingRow>) => {
    setDraft((prev) => {
      if (!prev) return prev;
      const next = new Map(prev);
      const cur = next.get(ch);
      if (cur) next.set(ch, { ...cur, ...patch });
      return next;
    });
  };

  /** 全取消勾选（§4.8）：在售模型禁用保存 + 指引先停用；停用模型允许清空。 */
  const inSale = model?.enabled ?? true;
  const allUnchecked = draft != null && draft.size === 0;
  const saveBlocked =
    allUnchecked && inSale
      ? "要全部解绑，请先在列表的状态列停用该模型"
      : coverageGap.length > 0 && usableCount > 0
        ? `端点无承接：${coverageGap.join("、")}`
        : "";

  const save = () => {
    if (!model || !draft) return;
    if (!dirty) return;
    const bindings = [...draft.values()];
    apply.mutate(
      { modelId: model.id, version, bindings },
      {
        onSuccess: (res) => {
          // 就地重置快照：bindings 回服务端最终集合（含归一），version 回新版本（D2）。
          const map = new Map<number, ModelBindingRow>();
          for (const b of res.bindings) map.set(b.channel_id, b);
          setDraft(new Map(map));
          setSnapshot(new Map(map));
          setVersion(res.version);
          setConflict(false);
          for (const n of res.notes ?? []) toast.warning(n.message);
          toast.success("绑定已保存");
          onSaved?.();
        },
        onError: (e) => {
          if (e instanceof ApiError && e.code === 409) {
            // 别人先改：保留草稿，覆盖快照 + 新版本，顶部横幅提示核对。
            setConflict(true);
            void q.refetch();
            return;
          }
          if (e instanceof ApiError && e.code === 404) {
            toast.error("模型已被删除");
            onClose();
            return;
          }
          toast.error(e instanceof ApiError ? e.message : "保存失败，请稍后重试");
        },
      },
    );
  };

  const requestClose = async () => {
    if (closingRef.current) return;
    if (dirty && !conflict) {
      const ok = await confirmDialog({
        title: "放弃未保存的改动？",
        body: <p>面板里有未保存的绑定改动，关闭将丢失这些修改。</p>,
        okText: "放弃改动",
        okVariant: "danger",
      });
      if (!ok) return;
    }
    closingRef.current = true;
    onClose();
  };

  const renderRow = (ch: ChannelItem) => {
    const b = draft?.get(ch.id);
    const bound = !!b;
    const chanDisabled = ch.status !== 1;
    const f = fit[ch.adapter_id];
    const highlight = highlightChannelId != null && highlightChannelId === ch.id;
    const share = b ? weightShare(ch.id, b.weight, b.priority) : null;

    // 行状态机（§4.4）。
    const stateTag = !bound ? null : !b.enabled ? (
      <Tag tone="warning">已停用</Tag>
    ) : chanDisabled ? (
      <Tag tone="gray" title="渠道已停用，不参与选路">
        渠道已停用
      </Tag>
    ) : null;

    return (
      <div key={ch.id} className={`ms-bind-row${highlight ? " ms-bind-row--hl" : ""}`}>
        <div className="ms-bind-row__head">
          <label className="checkbox-row">
            <input
              type="checkbox"
              data-testid={`bind-${ch.id}`}
              aria-label={`${ch.name} 绑定`}
              checked={bound}
              onChange={() => toggleBound(ch.id)}
            />
            <span className="checkbox-row__text">
              <EntityCell iconUrl={ch.icon_url} name={ch.name}>
                <span className="mono small muted">#{ch.id}</span>
              </EntityCell>
            </span>
          </label>
          <span className="ms-bind-row__tags">
            {stateTag}
            {!bound && chanDisabled ? (
              <span className="muted small" title="先启用渠道再绑定">
                先启用渠道再绑定
              </span>
            ) : !bound && f && !f.modality_ok ? (
              <span className="muted small">不承接该模态</span>
            ) : null}
          </span>
        </div>

        {bound ? (
          <div className="ms-bind-row__fields">
            <Field label="上游模型名" hint="留空 = 与本模型同名">
              <input
                type="text"
                className="mono"
                placeholder={model?.id ?? ""}
                value={b.upstream_model}
                onChange={(e) => updateField(ch.id, { upstream_model: e.target.value })}
              />
            </Field>
            <div className="form-grid">
              <Field
                label="权重"
                hint={share != null ? `预计占比 ${Math.round(share * 100)}%` : "同优先级渠道按权重分摊流量"}
              >
                <input
                  type="number"
                  min={1}
                  max={1000}
                  value={b.weight}
                  onChange={(e) => updateField(ch.id, { weight: Number(e.target.value) })}
                />
              </Field>
              <Field label="分层优先级" hint="数字小的先被选中">
                <input
                  type="number"
                  min={1}
                  max={1000}
                  value={b.priority}
                  onChange={(e) => updateField(ch.id, { priority: Number(e.target.value) })}
                />
              </Field>
            </div>
            <SwitchRow
              id={`bind-enabled-${ch.id}`}
              label="启用这条绑定"
              tip="停用后该模型在本渠道上不参与选路，绑定本身保留"
              checked={b.enabled}
              onChange={(v) => updateField(ch.id, { enabled: v })}
            />
            {chanDisabled ? (
              <p className="muted small">渠道已停用，不参与选路（存量绑定仍可改、可解绑）。</p>
            ) : f && f.missing_endpoints.length > 0 ? (
              <p className="muted small">该渠道不承接：{f.missing_endpoints.join("、")}</p>
            ) : null}
          </div>
        ) : null}
      </div>
    );
  };

  return (
    <Dialog
      open={open}
      onClose={() => void requestClose()}
      title={model ? `渠道绑定 · ${model.id}` : "渠道绑定"}
      size="xl"
      actions={[
        { label: "关闭", onClick: () => void requestClose() },
        {
          label: "保存",
          variant: "primary",
          disabled:
            q.isLoading ||
            !draft ||
            !dirty ||
            !!saveBlocked ||
            apply.isPending ||
            channels.length === 0,
          onClick: save,
        },
      ]}
    >
      {!open ? null : q.isLoading ? (
        <EmptyState variant="loading" title="加载中…" />
      ) : q.isError ? (
        <EmptyState
          variant="error"
          title="绑定加载失败"
          desc="拉取当前绑定集合失败，无法进入编辑态（避免整组保存静默解绑）。"
          action={
            <button type="button" className="btn" onClick={() => void q.refetch()}>
              重试
            </button>
          }
        />
      ) : !draft ? (
        <EmptyState variant="loading" title="准备中…" />
      ) : (
        <div className="ms-bind">
          {conflict ? (
            <div className="alert-banner warn" role="status">
              <span>
                <b>模型已被他人修改，已刷新最新绑定</b>
                <span className="small">你的改动保留在下面，请核对后再次保存。</span>
              </span>
            </div>
          ) : null}

          {boundChannels.length === 0 && candidateChannels.length === 0 ? (
            <EmptyState
              title="没有可绑定的渠道"
              desc={
                channels.length === 0
                  ? "渠道列表尚未就绪，暂不能编辑绑定。"
                  : "所有渠道要么已停用、要么不承接该模态。先启用渠道，或确认适配器支持此模态。"
              }
            />
          ) : (
            <div className="ms-bind__list">
              {boundChannels.map(renderRow)}
              {candidateChannels.map(renderRow)}
            </div>
          )}

          {hiddenCount > 0 ? (
            <p className="muted small">另有 {hiddenCount} 条渠道已停用或不承接该模态，未列出。</p>
          ) : null}

          {coverageGap.length > 0 && usableCount > 0 ? (
            <p className="ms-bind__error" role="alert">
              端点无承接：{coverageGap.join("、")} —— 至少要有「勾选 ∧ 启用 ∧ 渠道启用」的绑定能承接这些端点，否则文档会承诺一个没人能用的接口。
            </p>
          ) : usableCount === 0 ? (
            <p className="muted small">当前没有可用渠道，模型不会对外提供。</p>
          ) : null}

          {saveBlocked && allUnchecked && inSale ? (
            <p className="ms-bind__error" role="alert">
              要全部解绑，请先在列表的状态列停用该模型。
            </p>
          ) : null}
        </div>
      )}
    </Dialog>
  );
}
