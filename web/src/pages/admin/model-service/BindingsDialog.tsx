import { useEffect, useMemo, useReducer, useRef } from "react";
import { toast } from "sonner";

import { confirmDialog } from "@/components/common/ConfirmDialog";
import { Dialog } from "@/components/common/Dialog";
import { EmptyState } from "@/components/common/EmptyState";
import { EntityCell } from "@/components/common/EntityCell";
import { Field } from "@/components/common/Field";
import { Select } from "@/components/common/Select";
import { Tag } from "@/components/common/StatusTag";
import { useModelBindingsQuery, useApplyModelBindingsMutation } from "@/lib/api";
import { ApiError } from "@/lib/apiClient";
import {
  autodlLegacyUpstreamHint,
  autodlUpstreamError,
  autodlUpstreamLabel,
  autodlUpstreamPlaceholder,
  isAutodlAdapter,
} from "@/lib/autodlBinding";
import type { ChannelItem, ModelBindingRow } from "@/types";

/**
 * 用户操作覆盖层（overlay）里的一条编辑意图。
 *  - FieldOp：该渠道行的期望字段值（勾选新增 / 字段修改）；
 *  - "removed"：用户解除了 base 里存在的绑定（保存后即删除）。
 */
type FieldOp = { adapter_id: string; upstream_model: string; weight: number; priority: number };
type EditOp = FieldOp | "removed";

/** 组件里唯一的本地状态：用户意图 + 409 横幅。服务端真相只在 query 缓存里。 */
interface OverlayState {
  /** key = channel_id；Map 本身不可变，每次变更产生新 Map。 */
  edits: Map<number, EditOp>;
  /** 409 冲突横幅；保存成功或重开时清除。 */
  conflict: boolean;
}

type OverlayAction =
  | { type: "add"; ch: number }
  /** 勾选被自己移除的 base 绑定 / 撤销纯新增：删掉覆盖，还原为服务端原值。 */
  | { type: "revert"; ch: number }
  | { type: "remove"; ch: number }
  | { type: "field"; ch: number; op: FieldOp }
  | { type: "saved" }
  | { type: "conflict" }
  | { type: "reset" };

function overlayReducer(state: OverlayState, action: OverlayAction): OverlayState {
  switch (action.type) {
    case "add":
      return {
        ...state,
        edits: new Map(state.edits).set(action.ch, { adapter_id: "", upstream_model: "", weight: 1, priority: 1 }),
      };
    case "revert": {
      if (!state.edits.has(action.ch)) return state;
      const edits = new Map(state.edits);
      edits.delete(action.ch);
      return { ...state, edits };
    }
    case "remove": {
      const edits = new Map(state.edits);
      edits.set(action.ch, "removed");
      return { ...state, edits };
    }
    case "field":
      return { ...state, edits: new Map(state.edits).set(action.ch, action.op) };
    case "saved":
      return { edits: new Map(), conflict: false };
    case "conflict":
      return { ...state, conflict: true };
    case "reset":
      return { edits: new Map(), conflict: false };
  }
}

/**
 * 绑定渠道面板（整组 PUT，取代旧的单条 BindDialog）。
 *
 * 数据链路（§3 目标架构）：**单一真相 + 覆盖层，一条直线**。
 *   - 服务端真相（唯一）：query 缓存 `["admin","model-bindings",modelId]`；
 *   - 本地意图（唯一）：`useReducer({edits, conflict})`，edits 是用户操作覆盖层；
 *   - 一切展示态纯派生（useMemo），**没有任何写本地状态的"对齐 effect"**：
 *       baseRows  = q.data.bindings 归一（enabled:true）
 *       draftRows = baseRows ⊕ edits        ← refetch 竞态自动 rebase
 *       dirty     = edits.size > 0          ← 不比较两张 Map
 *       version   = q.data.model.version    ← 无本地版本副本
 *   - 保存成功：mutation 用 PUT 响应 `setQueryData` 回写缓存（api/index.ts §6），
 *     组件只清空 edits —— 缓存即最终值，重开立即正确、无 refetch 窗口。
 *
 * 历史教训（v3 方案 §2.3）：旧架构的草稿/快照/版本三个本地副本靠
 * effect 与查询缓存对齐，最终状态取决于时序；上一轮的"对齐规则"更是引入了
 * deps 含被写状态的渲染死循环（点击被重建周期吞掉）。覆盖层架构下这类循环
 * 在结构上不可能存在：派生不写状态，事件只经 reducer 一处入口。
 *
 * 保存语义（§4）：整组保存 = "未提交即删除"。载荷 = [...draftRows.values()]，
 * 只由服务端 bindings ⊕ edits 构成，渠道信息只用于展示，绝不参与载荷 ——
 * 渠道列表没回来时不会静默解绑（§4.3 / M1）。并发由版本 CAS（409）负责：
 * 冲突时 edits 保留、draftRows 自动 rebase 到服务端最新。
 *
 * 行状态机：未绑定候选 / 已勾选（绑定且启用）/ 渠道停用 三态。人工路径没有
 * "停用绑定"这个第二状态；只有"新增"受渠道状态与模态约束，存量绑定（哪怕
 * 渠道停用）都可改可解绑。所有行渲染在**单容器**里（勾选置顶是原子 move），
 * 消除旧双容器勾选搬家的 remount 竞态。
 */
export function BindingsDialog({
  open,
  modelId,
  channels = [],
  highlightChannelId,
  onClose,
  onSaved,
}: {
  open: boolean;
  /** 要编辑的模型 id；null 时不请求（面板常驻，关闭态不发请求） */
  modelId: string | null;
  /** 全量渠道（来自页面顶部 page:0 拉取）；只用于展示与候选过滤，不参与载荷 */
  channels: ChannelItem[];
  /** 从渠道视图打开时，高亮当前渠道这一行 */
  highlightChannelId?: number | null;
  onClose: () => void;
  /** 保存成功回调（列表据此失效/刷新；本组件自身也会失效绑定缓存） */
  onSaved?: () => void;
}) {
  const q = useModelBindingsQuery(open ? modelId : null);
  const apply = useApplyModelBindingsMutation();
  const [overlay, dispatch] = useReducer(overlayReducer, {
    edits: new Map<number, EditOp>(),
    conflict: false,
  });
  /** 关闭时弹过二次确认的话，这次 onClose 直接放行（避免死循环）。 */
  const closingRef = useRef(false);

  // 全组件唯一保留的 effect（§7 D-2）：重开/切模型时重置用户意图。语义是
  // "重置"，不是"对齐"——它不读查询数据、不写任何派生状态，不存在循环可能。
  useEffect(() => {
    if (open) {
      dispatch({ type: "reset" });
      closingRef.current = false;
    }
  }, [open, modelId]);

  /** 服务端真相行集：GET 的 bindings[]（enabled 归一：老库认领渠道上可能还有 false）。 */
  const baseRows = useMemo(() => {
    const map = new Map<number, ModelBindingRow>();
    if (q.data) for (const b of q.data.bindings) map.set(b.channel_id, { ...b, enabled: true });
    return map;
  }, [q.data]);

  /** 生效草稿 = baseRows ⊕ edits。唯一的对齐公式（§3）：refetch 落地时自动 rebase。 */
  const draftRows = useMemo(() => {
    const map = new Map<number, ModelBindingRow>();
    for (const [ch, b] of baseRows) map.set(ch, b);
    for (const [ch, op] of overlay.edits) {
      if (op === "removed") map.delete(ch);
      else
        map.set(ch, {
          channel_id: ch,
          adapter_id: op.adapter_id,
          upstream_model: op.upstream_model,
          weight: op.weight,
          priority: op.priority,
          enabled: true,
        });
    }
    return map;
  }, [baseRows, overlay.edits]);

  /** 未保存改动 = 覆盖层非空。不再比较草稿与服务端快照两张 Map。 */
  const dirty = overlay.edits.size > 0;
  /** CAS 版本号唯一来源：缓存里的 model.version（保存成功由 setQueryData 更新）。 */
  const version = q.data?.model.version ?? 0;
  const model = q.data?.model;
  const fit = q.data?.fit ?? {};

  const channelById = useMemo(() => {
    const m = new Map<number, ChannelItem>();
    for (const c of channels) m.set(c.id, c);
    return m;
  }, [channels]);

  /** 行级生效适配器：绑定覆盖 > 默认协议 > 渠道适配器（与渲染同一口径）。 */
  const effectiveAdapterOf = (ch: number, b: ModelBindingRow): string =>
    b.adapter_id || fit[String(ch)]?.default_adapter_id || channelById.get(ch)?.adapter_id || "";

  /** 是否存在非法 AutoDL 工作流 ID（阻止保存并就地提示）。 */
  let hasInvalidUpstream = false;
  for (const [ch, b] of draftRows) {
    if (autodlUpstreamError(effectiveAdapterOf(ch, b), b.upstream_model)) {
      hasInvalidUpstream = true;
      break;
    }
  }

  // 端点覆盖（§4.6）：已声明端点逐个检查是否有「勾选 ∧ 启用 ∧ 渠道启用 ∧ fit 覆盖」的行。
  const coverageGap = useMemo(() => {
    if (!model) return [] as string[];
    // 契约尚未编译（或旧库缺列）时 endpoints 可能是 null：不能直接读 .length。
    const endpoints = model.endpoints ?? [];
    if (endpoints.length === 0) return [];
    const missing: string[] = [];
    for (const ep of endpoints) {
      let covered = false;
      for (const [ch, binding] of draftRows) {
        const c = channelById.get(ch);
        if (!c || c.status !== 1) continue;
        const f = fit[String(c.id)];
        const selected = binding.adapter_id || f?.default_adapter_id;
        const opt = f?.adapter_options?.find((o) => o.id === selected);
        const missing = opt?.missing_endpoints ?? f?.missing_endpoints ?? [];
        if ((opt?.modality_ok ?? f?.modality_ok) && !missing.includes(ep)) {
          covered = true;
          break;
        }
      }
      if (!covered) missing.push(ep);
    }
    return missing;
  }, [model, draftRows, channelById, fit]);

  /** 当前模型是否"零可用"（没有任何启用绑定落在启用渠道上）。 */
  const usableCount = useMemo(() => {
    let n = 0;
    for (const [ch] of draftRows) {
      const c = channelById.get(ch);
      if (c && c.status === 1) n++;
    }
    return n;
  }, [draftRows, channelById]);

  /** 预计占比：同优先级内 (w+10)/Σ(w+10)，按渠道权重现算，不写死。 */
  const weightShare = (ch: number, w: number, priority: number): number | null => {
    let sum = 0;
    let target = 0;
    for (const [id, b] of draftRows) {
      if (b.priority !== priority) continue;
      const c = channelById.get(id);
      if (!c || c.status !== 1) continue;
      sum += b.weight + 10;
      if (id === ch) target = b.weight + 10;
    }
    return sum > 0 ? target / sum : null;
  };

  /**
   * 单容器稳定行列表（§5）：已勾选置顶（draftRows 顺序），其余候选渠道按
   * channels 现有顺序跟在后面。勾选/取消只改变行内容与排序位置，React 在
   * 同容器内按 key 原子 move、节点不卸载——快速连点不会落在被卸载的旧节点上。
   * 停用且未绑定 / 不承接模态的渠道不渲染（由 hiddenCount 汇总，口径不变）。
   */
  const listRows = useMemo(() => {
    const out: ChannelItem[] = [];
    const listed = new Set<number>();
    for (const [ch] of draftRows) {
      const c = channelById.get(ch);
      if (c) {
        out.push(c);
        listed.add(ch);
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
    for (const c of channels) {
      if (listed.has(c.id)) continue;
      if (c.status !== 1) continue;
      // 绑定级适配器后，所有启用渠道都可选：原生不支持时由 OpenAI 兜底，
      // 两者都不支持也只告警、不隐藏（管理员负责）。
      out.push(c);
    }
    return out;
  }, [draftRows, channelById, channels]);

  // "没列出来的"只剩停用渠道：不承接模态的渠道现在也要展示（可保存 + 告警）。
  const hiddenCount = useMemo(() => {
    return channels.filter((c) => !draftRows.has(c.id) && c.status !== 1).length;
  }, [channels, draftRows]);

  /** 勾选/取消勾选（§4 事件表：四次分派对应四种 base×effective 组合）。 */
  const toggleBound = (ch: number) => {
    const effective = draftRows.has(ch);
    const inBase = baseRows.has(ch);
    if (effective) {
      // 取消勾选：base 有的标记移除；纯新增（base 无）撤掉覆盖。
      dispatch({ type: inBase ? "remove" : "revert", ch });
    } else if (inBase) {
      // 勾选此前被自己移除的绑定：还原为服务端原值（优于重置为默认值）。
      dispatch({ type: "revert", ch });
    } else {
      // 勾选纯新增：默认字段。
      dispatch({ type: "add", ch });
    }
  };

  /** 字段编辑：基于当前生效值打补丁（§4：edits.set(ch, {...当前生效值, ...patch})）。 */
  const updateField = (ch: number, patch: Partial<FieldOp>) => {
    const cur = draftRows.get(ch);
    if (!cur) return;
    dispatch({
      type: "field",
      ch,
      op: {
        adapter_id: cur.adapter_id ?? "",
        upstream_model: cur.upstream_model,
        weight: cur.weight,
        priority: cur.priority,
        ...patch,
      },
    });
  };

  /** 全取消勾选：在售模型清空前需二次确认（后端会在同一事务自动停用模型）；端点覆盖仍由 saveBlocked 拦截。 */
  const inSale = model?.enabled ?? true;
  const allUnchecked = q.data != null && draftRows.size === 0;
  const anyModalityOK = [...draftRows].some(([ch, b]) => {
    const f = fit[String(ch)];
    const selected = b.adapter_id || f?.default_adapter_id;
    const opt = f?.adapter_options?.find((o) => o.id === selected);
    return opt?.modality_ok ?? f?.modality_ok ?? false;
  });
  const saveBlocked =
    coverageGap.length > 0 && usableCount > 0 && anyModalityOK
      ? `端点无承接：${coverageGap.join("、")}`
      : "";

  const save = async () => {
    if (!q.data) return;
    if (!dirty || apply.isPending) return;
    for (const [ch, b] of draftRows) {
      const upstreamErr = autodlUpstreamError(effectiveAdapterOf(ch, b), b.upstream_model);
      if (upstreamErr) {
        toast.error(upstreamErr);
        return;
      }
    }
    const bindings = [...draftRows.values()];
    if (allUnchecked && inSale) {
      const ok = await confirmDialog({
        title: "清空全部绑定",
        body: (
          <p>清空后将解除该模型的全部渠道绑定，并自动停用模型（所有渠道下线）。是否继续？</p>
        ),
        okText: "清空并停用",
        okVariant: "danger",
      });
      if (!ok) return;
    }
    apply.mutate(
      { modelId: q.data.model.id, version, bindings },
      {
        onSuccess: (res) => {
          // 缓存已由 mutation 的 setQueryData 回写成响应值；这里只清用户意图。
          dispatch({ type: "saved" });
          for (const n of res.notes ?? []) toast.warning(n.message);
          toast.success(res.auto_disabled ? "绑定已清空，模型已自动停用" : "绑定已保存");
          onSaved?.();
        },
        onError: (e) => {
          if (e instanceof ApiError && e.code === 409) {
            // 别人先改：edits 原样保留，draftRows 会在 refetch 落地后自动 rebase
            // 到服务端最新（§4 事件表）；横幅提示核对，CAS 版本随缓存更新。
            dispatch({ type: "conflict" });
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
    if (dirty) {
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
    const b = draftRows.get(ch.id);
    const bound = !!b;
    const chanDisabled = ch.status !== 1;
    const f = fit[String(ch.id)];
    const highlight = highlightChannelId != null && highlightChannelId === ch.id;
    const share = b ? weightShare(ch.id, b.weight, b.priority) : null;
    const currentAdapter = b?.adapter_id || f?.default_adapter_id || ch.adapter_id;
    const adapterOptions = (() => {
      const opts = (f?.adapter_options ?? []).map((o) => ({ ...o }));
      if (currentAdapter && !opts.some((o) => o.id === currentAdapter)) {
        opts.push({ id: currentAdapter, label: currentAdapter, modality_ok: true, missing_endpoints: [] });
      }
      return opts;
    })();
    const adapterBad = adapterOptions.some((o) => o.id === currentAdapter && !o.modality_ok);
    const missingEndpoints =
      adapterOptions.find((o) => o.id === currentAdapter)?.missing_endpoints ??
      f?.missing_endpoints ??
      [];

    // 行状态机（§4.4）。
    const stateTag = !bound ? null : chanDisabled ? (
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
            <Field
              label={autodlUpstreamLabel(currentAdapter)}
              hint={
                autodlUpstreamError(currentAdapter, b.upstream_model) ||
                autodlLegacyUpstreamHint(currentAdapter, b.upstream_model) ||
                (isAutodlAdapter(currentAdapter) ? "留空走渠道四模式映射" : "留空 = 与本模型同名")
              }
              hintWarn={!!autodlUpstreamError(currentAdapter, b.upstream_model)}
            >
              <input
                type="text"
                className="mono"
                placeholder={autodlUpstreamPlaceholder(currentAdapter, model?.id ?? "")}
                value={b.upstream_model}
                onChange={(e) => updateField(ch.id, { upstream_model: e.target.value })}
              />
            </Field>
            {adapterOptions.length > 0 ? (
              <Field
                label="接入协议"
                hint={adapterBad ? "该协议不支持此模态，调用可能失败" : undefined}
                hintWarn={adapterBad}
              >
                <Select
                  items={adapterOptions.map((o) => [o.id, o.label] as [string, string])}
                  value={currentAdapter}
                  onChange={(e) => updateField(ch.id, { adapter_id: e.target.value })}
                />
              </Field>
            ) : null}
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
              <Field
                label="分层优先级"
                tip="数字小的先被选中；备用线路设为 2，主线路全部失败才会用到"
                hint="同优先级内按权重分摊流量"
              >
                <input
                  type="number"
                  min={1}
                  max={1000}
                  value={b.priority}
                  onChange={(e) => updateField(ch.id, { priority: Number(e.target.value) })}
                />
              </Field>
            </div>
            {chanDisabled ? (
              <p className="muted small">渠道已停用，不参与选路（存量绑定仍可改、可解绑）。</p>
            ) : missingEndpoints.length > 0 ? (
              <p className="muted small">该协议不承接：{missingEndpoints.join("、")}</p>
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
            !q.data ||
            !dirty ||
            !!saveBlocked ||
            hasInvalidUpstream ||
            apply.isPending ||
            channels.length === 0,
          onClick: () => void save(),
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
      ) : !q.data ? (
        <EmptyState variant="loading" title="准备中…" />
      ) : (
        <div className="ms-bind">
          {overlay.conflict ? (
            <div className="alert-banner warn" role="status">
              <span>
                <b>模型已被他人修改，已刷新最新绑定</b>
                <span className="small">你的改动保留在下面，请核对后再次保存。</span>
              </span>
            </div>
          ) : null}

          <p className="muted small">
            勾选即绑定并启用，取消勾选即解绑；清空全部绑定会自动停用模型。需要主备时把备用渠道的「分层优先级」设为 2
            ，主线路全部失败才会用到。
          </p>

          {listRows.length === 0 ? (
            <EmptyState
              title="没有可绑定的渠道"
              desc={
                channels.length === 0
                  ? "渠道列表尚未就绪，暂不能编辑绑定。"
                  : "所有渠道要么已停用、要么不承接该模态。先启用渠道，或确认适配器支持此模态。"
              }
            />
          ) : (
            <div className="ms-bind__list">{listRows.map(renderRow)}</div>
          )}

          {hiddenCount > 0 ? (
            <p className="muted small">另有 {hiddenCount} 条渠道已停用或不承接该模态，未列出。</p>
          ) : null}

          {coverageGap.length > 0 && usableCount > 0 ? (
            <p className="ms-bind__error" role="alert">
              端点无承接：{coverageGap.join("、")} —— 至少要有「已勾选且渠道启用」的绑定能承接这些端点，否则文档会承诺一个没人能用的接口。
            </p>
          ) : usableCount === 0 ? (
            <p className="muted small">当前没有可用渠道，模型不会对外提供。</p>
          ) : null}
        </div>
      )}
    </Dialog>
  );
}
