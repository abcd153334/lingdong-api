import { useCallback, useEffect, useMemo, useState, type ReactNode } from "react";
import type { ColumnDef, SortingState } from "@tanstack/react-table";
import { toast } from "sonner";

import { VendorManagerDialog } from "@/components/admin/VendorManagerDialog";
import { confirmDialog } from "@/components/common/ConfirmDialog";
import { DataTable } from "@/components/common/DataTable";
import { EmptyState } from "@/components/common/EmptyState";
import { EntityCell } from "@/components/common/EntityCell";
import { EntityIcon } from "@/components/common/EntityIcon";
import { EntitySelect } from "@/components/common/EntitySelect";
import { FilterBar, type FilterField } from "@/components/common/FilterBar";
import { Icon } from "@/components/common/Icon";
import { SwitchRow } from "@/components/common/SwitchRow";
import { Tag } from "@/components/common/StatusTag";
import {
  useAdminModelsQuery,
  useDeleteAdminChannelMutation,
  useSetChannelStatusMutation,
  useTestChannelMutation,
  useToggleAdminModelMutation,
} from "@/lib/api";
import { ApiError, DEFAULT_PAGE_SIZE } from "@/lib/apiClient";
import { actionsCol } from "@/lib/table";
import type { AdminModelItem, ChannelItem, TagColorOption } from "@/types";

import { BindingsDialog } from "./BindingsDialog";
import { CapabilityDialog } from "./capability/CapabilityDialog";
import { ModelDialog } from "./ModelDialog";
import { UpstreamModelsDialog } from "./UpstreamModelsDialog";
import { priceSummary } from "./modelForm";
import { channelStatusLabel } from "./grouping";

const EMPTY_FILTERS = { fKw: "", fEnabled: "", fVendor: "", fBinding: "" };

/**
 * 右栏顶条：三态（渠道 / 适配器总览 / 根提示）共用一条壳。
 *
 * 三处各写一遍的结果是「同一件事三种排布」：渠道条有四个动作、总览条有一个、
 * 根提示只有一句话 —— 但它们的左对齐、间距、分隔线必须完全一样，否则切一次视图
 * 顶条就跳一下。窄屏的抽屉开关也放在这里：两个视图都有它，用户不用先找。
 */
function MainBar({
  leading,
  title,
  meta,
  actions,
  onOpenRail,
}: {
  leading: ReactNode;
  title: ReactNode;
  meta?: ReactNode;
  actions?: ReactNode;
  onOpenRail: () => void;
}) {
  return (
    <div className="ms-main__bar ms-chanbar">
      <button
        type="button"
        className="icon-btn ms-rail-toggle"
        aria-label="打开适配器列表"
        onClick={onOpenRail}
      >
        <Icon name="rows" size={18} />
      </button>
      <div className="ms-chanbar__id">
        {leading}
        <b>{title}</b>
        {meta}
      </div>
      {actions ? <div className="row-acts">{actions}</div> : null}
    </div>
  );
}

/**
 * 右栏：选中渠道下的模型列表 + 该渠道的操作台。
 *
 * 四条语义必须写在界面上（否则运营会按错误的心智模型操作）：
 *  1. 模型与价格是**全局**的，一个模型可挂多条渠道；这里改的只是本渠道的绑定；
 *  2. 解绑 ≠ 删除模型 —— 文案必须点明"其他渠道不受影响"；
 *  3. 渠道的启停/测试/删除只能从**渠道条**做（左栏是导航，不是操作面板）；
 *  4. **新建模型只在渠道内**：模型必须在一个事务里带着 `initial_binding` 落库。
 *     全部模型视图没有渠道上下文，在那里新建等于生产一个绑不上、也没人能用上的孤儿模型。
 */
export function ModelPanel({
  channel,
  channelPending,
  channels,
  onEditChannel,
  onChannelDeleted,
  onOpenRail,
}: {
  channel: ChannelItem | null;
  /**
   * `?c` 已写但渠道列表还没回来（深链 / 刚刷新）。
   *
   * 这一位存在是为了**避免打两次请求**：此时 `channel` 还是 null，若直接按
   * “无 channel_id” 发一次，拿到的会是全量模型，等列表回来后立刻再发一次带
   * channel_id 的 —— 首屏闪一下全站数据，还多一次慢查询。
   */
  channelPending: boolean;
  /** 全量渠道（页面顶部 page:0 拉取）；绑定面板据此展示候选与渠道状态，只读不参与草稿 */
  channels: ChannelItem[];
  onEditChannel: (ch: ChannelItem) => void;
  /** 渠道被删除：页面清 `c` 回到全部模型 */
  onChannelDeleted: (adapterId: string) => void;
  /** ≤899 打开左栏抽屉（按钮在桌面被 CSS 隐藏） */
  onOpenRail: () => void;
}) {
  const [filters, setFilters] = useState(EMPTY_FILTERS);
  const [page, setPage] = useState(1);
  const [sorting, setSorting] = useState<SortingState>([]);
  /** 保存后的价格告警：留在列表上方而不是只弹 toast —— toast 几秒就没了，而它说的是"合法但会长期少收/多收"。 */
  const [warnings, setWarnings] = useState<string[]>([]);

  // 弹窗目标：model = 编辑对象（null 且 open 时为新建）
  const [dialog, setDialog] = useState<{ open: boolean; model: AdminModelItem | null }>({
    open: false,
    model: null,
  });
  // 绑定面板：模型视角（整组），不再是"某渠道的单条绑定"。
  const [bindOpen, setBindOpen] = useState<{ open: boolean; modelId: string | null }>({
    open: false,
    modelId: null,
  });
  const [vendorOpen, setVendorOpen] = useState(false);
  const [contractModel, setContractModel] = useState<AdminModelItem | null>(null);
  const [testingId, setTestingId] = useState<number | null>(null);
  const [pullOpen, setPullOpen] = useState(false);

  const params = useMemo(
    () => ({
      keyword: filters.fKw.trim() || undefined,
      // 三态："" = 不限；"true"/"false" = 模型自身启停
      enabled: filters.fEnabled === "" ? undefined : filters.fEnabled === "true",
      vendor: filters.fVendor || undefined,
      binding_state: (filters.fBinding || undefined) as
        | "usable"
        | "bound_disabled"
        | "unbound"
        | undefined,
      channel_id: channel?.id,
      page,
      page_size: DEFAULT_PAGE_SIZE,
      sort: sorting[0]?.id,
      order: sorting[0] ? ((sorting[0].desc ? "desc" : "asc") as "desc" | "asc") : undefined,
    }),
    [filters, page, sorting, channel?.id],
  );

  // 两态都发请求：无 channel_id = 跨渠道全量（后端原生支持）。
  // 唯一要挡住的是 `?c` 尚未解析完的那一帧（见 channelPending 的注释）。
  const q = useAdminModelsQuery(params, !channelPending);
  const rows = q.data?.items ?? [];
  const total = q.data?.total ?? 0;
  const summary = q.data?.summary;

  /**
   * 切渠道 → 回到第 1 页。
   *
   * 没有这一行就是**数据错**（不是样式问题）：在全部模型翻到第 5 页，再点进一条
   * 只有 2 个模型的渠道，请求带 page=5 → 空表 + 「这个渠道还没有模型」，
   * 而用户看到的是"明明刚才还列着"。
   *
   * 价格告警一起清：它说的是"上一次保存"，切走之后还挂在列表上方，
   * 会让人以为当前渠道刚保存过（保存成功的告警本来就只在保存现场有意义）。
   */
  useEffect(() => {
    setPage(1);
    setWarnings([]);
  }, [channel?.id]);
  // 供应商列表随 /admin/models 一起下发，**不再单独请求 /admin/vendors**：
  // 那是同一份数据，两个请求只会在改分组后短暂显示不一致。
  const vendors = q.data?.vendors ?? [];
  const tagPalette = (q.data?.tag_palette ?? []) as TagColorOption[];

  const deleteChannel = useDeleteAdminChannelMutation();
  const statusMut = useSetChannelStatusMutation();
  const testMut = useTestChannelMutation();
  const toggleModel = useToggleAdminModelMutation();

  const runTest = (ch: ChannelItem) => {
    setTestingId(ch.id);
    testMut.mutate(ch.id, {
      onSuccess: (data) => {
        const r = data.result;
        if (r.ok) {
          const msg = `${ch.name}：${r.message}（${r.latency_ms}ms）`;
          // 上游没有 /models 时是“可达但未验证鉴权”，必须与完整成功区分展示。
          if (r.warning) toast.warning(`${msg}；${r.warning}`);
          else toast.success(msg);
        } else {
          toast.error(`${ch.name} 连通失败：${r.message}`);
        }
      },
      onError: (e) => toast.error(e instanceof ApiError ? e.message : "测试失败，请稍后重试"),
      onSettled: () => setTestingId(null),
    });
  };

  /**
   * 渠道启停（渠道条上的实体开关）。
   *
   * 不给二次确认：这是可一键回退的动作，弹窗只会拖慢日常运维。真正的守卫在**后端**——
   * 空密钥池 / 密钥全坏 / 全被禁用时启用会被拒（否则该渠道必然 100% 失败并触发熔断），
   * 前端原样把那条文案弹出来即可。
   *
   * `status=3`（自动停用）拨到"开"等于手动恢复：这正是运营想要的语义。
   */
  const toggleChannelStatus = (ch: ChannelItem, on: boolean) => {
    statusMut.mutate(
      { id: ch.id, status: on ? 1 : 2 },
      {
        // 停用时把影响面说清楚（不阻断）：这条渠道上的绑定会一起不可路由。
        // 仍然不做二次确认 —— 启停可一键回退，加弹窗与既有决策冲突。
        // 用 warning 而不是 success：运营常常忘了这一步会让一批模型从目录消失。
        onSuccess: () => {
          if (on) {
            toast.success(`${ch.name} 已启用`);
            return;
          }
          const n = ch.bound_models?.length ?? 0;
          if (n > 0) {
            toast.warning(
              `${ch.name} 已停用：${n} 个模型的绑定不再参与选路（模型还有别的启用渠道则不受影响）`,
            );
            return;
          }
          toast.success(`${ch.name} 已停用`);
        },
        onError: (e) => toast.error(e instanceof ApiError ? e.message : "操作失败，请稍后重试"),
      },
    );
  };

  const removeChannel = async (ch: ChannelItem) => {
    if (ch.bound_models.length) {
      // 与后端判据逐字一致：**任意绑定（含停用）**都拦住删除。
      // 少于这条判据的表现是前端放行、后端 409，运营看到「空渠道却删不掉」。
      toast.error(`「${ch.name}」仍绑定 ${ch.bound_models.length} 个模型，请先解绑`);
      return;
    }
    const ok = await confirmDialog({
      title: "删除渠道",
      body: (
        <div>
          <p>
            将删除渠道 <b>#{ch.id} {ch.name}</b>（{ch.adapter_id}，{ch.key_count} 个密钥）。
          </p>
          <p className="muted small">密钥池与健康快照一并移除，删除后无法恢复。</p>
        </div>
      ),
      okText: "删除",
      okVariant: "danger",
    });
    if (!ok) return;
    deleteChannel.mutate(ch.id, {
      onSuccess: () => {
        toast.success("渠道已删除");
        onChannelDeleted(ch.adapter_id);
      },
      onError: (e) => toast.error(e instanceof ApiError ? e.message : "删除失败，请稍后重试"),
    });
  };

  /**
   * 模型级启停（**全局**：所有渠道一起生效）。
   *
   * 停用要在渠道视图里二次确认：这里的上下文是"某条渠道"，而这条动作关的是整个模型 ——
   * 不点明就会变成"我只想让它别走这条线路"，实际把其他渠道也一起下线了。
   * 只想关本渠道有另一条动作：行内「绑定设置」→ 取消勾选该渠道。
   * 启用没有这种歧义，不拦。
   */
  const requestToggle = useCallback(
    async (m: AdminModelItem) => {
      if (channel && m.enabled) {
        const ok = await confirmDialog({
          title: "停用模型（全部渠道）",
          body: (
            <div>
              <p>
                停用后 <b>{m.id}</b> 在<b>所有渠道</b>上立即停止服务，不只是「{channel.name}」。
              </p>
              <p className="muted small">
                只想让本渠道不再使用它，请用行内的「绑定设置」取消勾选该渠道。
              </p>
            </div>
          ),
          okText: "全部渠道停用",
          okVariant: "danger",
        });
        if (!ok) return;
      }
      toggleModel.mutate(
        { id: m.id, enabled: !m.enabled },
        {
          onSuccess: (data) => toast(data?.enabled ? `已启用 ${m.id}` : `已禁用 ${m.id}`),
          onError: (e) => toast.error(e instanceof ApiError ? e.message : "操作失败"),
        },
      );
    },
    [channel, toggleModel],
  );

  const columns = useMemo<ColumnDef<AdminModelItem, unknown>[]>(() => {
    const base: ColumnDef<AdminModelItem, unknown>[] = [
      {
        id: "display_name",
        accessorKey: "display_name",
        enableSorting: true,
        meta: { label: "模型" },
        cell: ({ row }) => {
          const contractVersion = row.original.contract_version;
          return (
            <div className="ms-model-cell">
              <EntityCell
                iconUrl={row.original.icon_url}
                name={row.original.display_name || row.original.id}
              >
                <span className="mono small muted">{row.original.id}</span>
              </EntityCell>
              {/* 能力 / 参数 / 操作 shape 只在契约里编辑；这里只显示契约是否已配置。 */}
              {contractVersion && contractVersion > 0 ? (
                <span className="small muted">契约 v{contractVersion}</span>
              ) : (
                <span className="small">
                  <Tag tone="warning">未配置契约</Tag>
                </span>
              )}
            </div>
          );
        },
      },
      {
        id: "vendor",
        accessorKey: "vendor_name",
        enableSorting: true,
        // 900px 下左栏 200 + 6 列会横向溢出：按"越靠上下文越可省"降级，
        // 先收供应商（priority 2），再收计费（priority 3）。状态与可路由渠道必须留着 ——
        // 这一页要回答的就是"这个模型挂在哪、能不能用"。
        meta: { label: "供应商", priority: 2 },
        cell: ({ row }) => (
          <span className="small">{row.original.vendor_name || row.original.vendor}</span>
        ),
      },
      {
        id: "billing_mode",
        accessorKey: "billing_mode",
        enableSorting: true,
        meta: { label: "计费", priority: 3 },
        cell: ({ row }) => (
          <span className="small">
            {row.original.price_ready === false ? (
              <Tag tone="warning" title="先填写完整价格再启用">待定价</Tag>
            ) : (
              <>
                {priceSummary(row.original)}
                {row.original.is_free ? <Tag tone="success">免费</Tag> : null}
              </>
            )}
          </span>
        ),
      },
    ];
    // 两态的第四列不同源，但**都可点**，都打开同一个绑定面板（§4.1）：
    //  - 有渠道 → 「本渠道」读 binding（该渠道上的上游名/权重/启停），点开面板并高亮当前渠道；
    //  - 无渠道 → 「绑定渠道」读 bindings（计数），因为全量查询不下发逐条绑定。
    if (channel) {
      base.push({
        id: "binding",
        enableSorting: false,
        meta: { label: "本渠道" },
        cell: ({ row }) => {
          const b = row.original.binding;
          // 空 = 与模型 ID 同名。派生显示，不把默认值写回库：
          // 空值本身是"运营没配过"的证据，写回去就永久丢失了。
          const upstream = b ? b.upstream_model || row.original.id : "";
          return (
            <button
              type="button"
              className="link-btn"
              aria-haspopup="dialog"
              aria-label={`管理 ${row.original.id} 的渠道绑定`}
              onClick={() => setBindOpen({ open: true, modelId: row.original.id })}
            >
              {b ? (
                <span className="small mono">
                  {upstream}
                  {b.upstream_model ? null : <span className="muted">（同名）</span>}
                  {b.weight !== 1 ? <span className="muted"> · 权重 {b.weight}</span> : null}
                  {b.adapter_id && channel && b.adapter_id !== channel.adapter_id ? (
                    <span className="muted small" title="该绑定的出站适配器">
                      {" "}
                      · {b.adapter_id}
                    </span>
                  ) : null}
                  {b.enabled ? null : <Tag tone="warning">已停用</Tag>}
                </span>
              ) : (
                <span className="muted small">未绑定 ›</span>
              )}
            </button>
          );
        },
      });
    } else {
      /**
       * 列名必须说「可路由」而不是「绑定」。
       *
       * 全量查询下发的 `bindings` 是**可路由**的绑定数（启用绑定 ∩ 启用渠道），
       * 不是绑定总条数：一个模型挂在一条停用渠道上时它会是 0。叫「绑定渠道」再显示
       * 「未绑定」就是在说反话 —— 运营会据此认为模型是孤儿（去删，被 409；
       * 去重建，被 409），而它其实只是这条线路当前不可用。
       *
       * 三态（`bindings_total` 是绑定行数，含停用渠道/停用绑定）：
       *   有可路由 → N 条可用
       *   有绑定但都不可路由 → 「N 条已绑定 · 线路未启用」（渠道停用/熔断，或认领渠道上的停用绑定）
       *   一条绑定都没有 → 「未绑定」
       * 只有两态时，第二种会被显示成"未绑定"，运营去建绑定又被 409 拦住。
       */
      base.push({
        id: "bindings",
        accessorKey: "bindings",
        enableSorting: false,
        meta: { label: "可路由渠道" },
        cell: ({ row }) => {
          const usable = row.original.bindings;
          const total = row.original.bindings_total ?? 0;
          const label = usable > 0 ? `${usable} 条可用` : total > 0 ? `${total} 条已绑定 · 线路未启用` : "未绑定";
          return (
            <button
              type="button"
              className="link-btn"
              aria-haspopup="dialog"
              aria-label={`管理 ${row.original.id} 的渠道绑定（当前 ${usable} 条可用）`}
              onClick={() => setBindOpen({ open: true, modelId: row.original.id })}
            >
              {usable > 0 ? (
                <span className="small">{label} ›</span>
              ) : total > 0 ? (
                <span className="small">
                  <Tag tone="warning" title="绑定存在，但线路当前不参与选路（渠道停用/熔断，或认领渠道上的停用绑定）">
                    {label}
                  </Tag>
                  <span className="muted"> ›</span>
                </span>
              ) : (
                <span className="small">
                  <Tag tone="gray">{label}</Tag>
                  <span className="muted"> ›</span>
                </span>
              )}
            </button>
          );
        },
      });
    }
    /**
     * 状态列 = **实体开关**，不再是只读徽标。
     *
     * 为什么换掉：这一列原本只能"看"，开关在行尾的「操作」里 —— 运营要关一个模型
     * 得先找对那一列再点一次，而这是本页最高频的动作（试模型、临时下线）。
     * 徽标与开关表达的是同一件事，留两个入口只会多一次判断。
     *
     * 渠道视图下关闭仍是**全局**动作（影响所有渠道），因此保留二次确认
     * （见 requestToggle）：开关的即时性不能把"只关本渠道"的误解一起放大。
     */
    base.push({
      id: "enabled",
      accessorKey: "enabled",
      enableSorting: true,
      meta: { label: "状态", minWidth: 76 },
      cell: ({ row }) => (
        <SwitchRow
          label=""
          ariaLabel={row.original.enabled ? `停用 ${row.original.id}` : `启用 ${row.original.id}`}
          testId={`model-toggle-${row.original.id}`}
          checked={row.original.enabled}
          disabled={toggleModel.isPending || row.original.price_ready === false}
          onChange={() => void requestToggle(row.original)}
        />
      ),
    });
    base.push(
      actionsCol<AdminModelItem>(
        (m) => {
          // 绑定面板是**模型视角**的整组管理，与是否有渠道上下文无关 —— 两种视图都能打开
          // （旧 BindDialog 需要 channel 上下文才能 save，现在没有这个约束了）。
          return [
            { icon: "edit", label: "编辑模型", onClick: () => setDialog({ open: true, model: m }) },
            {
              icon: "link",
              label: "渠道",
              onClick: () => setBindOpen({ open: true, modelId: m.id }),
            },
            {
              icon: "gear",
              label: "配置能力",
              onClick: () => setContractModel(m),
            },
          ];
        },
        "操作",
        "act",
      ),
    );
    return base;
  }, [channel, requestToggle]);

  const filterFields: FilterField[] = [
    { t: "search", id: "fKw", label: "关键词", placeholder: "搜索模型 ID / 名称" },
    {
      t: "select",
      id: "fEnabled",
      label: "状态",
      allLabel: "全部状态",
      items: [
        ["true", "启用"],
        ["false", "停用"],
      ],
    },
    {
      t: "select",
      id: "fVendor",
      label: "供应商",
      allLabel: "全部供应商",
      items: vendors.map((v) => [v.id, v.name] as [string, string]),
      // 供应商名经常长到被截断，只有图标能一眼分辨同名分组 —— 与模型表单里的
      // 供应商选择器共用同一个组件，避免"这里能选图标、那里不能"的两套观感。
      renderer: (value, onChange) => (
        <EntitySelect
          ariaLabel="供应商"
          value={value}
          allLabel="全部供应商"
          placeholder="全部供应商"
          options={vendors.map((v) => ({
            value: v.id,
            label: v.name,
            iconUrl: v.icon_url,
            color: v.color,
          }))}
          onChange={onChange}
        />
      ),
    },
    {
      t: "select",
      id: "fBinding",
      label: "绑定",
      allLabel: "全部绑定",
      items: [
        ["usable", "可路由"],
        ["bound_disabled", "线路未启用"],
        ["unbound", "未绑定"],
      ],
    },
  ];
  /**
   * 「新建模型」**只在渠道态出现**：模型必须在同一事务里带 `initial_binding` 落库。
   * 全部模型视图没有"绑到哪"这个主语，建出来就是一个谁也用不上的孤儿（还删不掉）。
   *
   * 「绑定已有模型」的动线已并入行内「渠道」按钮与可点的「可路由渠道/本渠道」列
   * （整组绑定面板是模型视角，不再需要"先选渠道再选模型"的两步），故不再单独设按钮。
   */
  if (channel) {
    filterFields.push({ t: "btn", id: "btnNewModel", label: "新建模型", variant: "primary", icon: "plus" });
  }
  filterFields.push({ t: "btn", id: "btnVendors", label: "供应商", icon: "grid" });

  /** 空表有两种含义：筛选没命中 / 一个模型都没有 —— 引导完全不同，不能共用一句文案。 */
  const hasFilter = Boolean(
    filters.fKw.trim() || filters.fEnabled || filters.fVendor || filters.fBinding,
  );

  return (
    <section className="ms-main" aria-label="模型列表">
      <MainBar
        onOpenRail={onOpenRail}
        leading={
          channel ? (
            <EntityIcon size="sm" url={channel.icon_url} name={channel.name} />
          ) : (
            <Icon name="grid" size={16} />
          )
        }
        title={channel ? channel.name : "全部模型"}
        meta={
          channel ? (
            <>
              <span className="mono small muted">{channel.base_url}</span>
              {channel.website_url ? (
                // 渠道条是"快速跳转"的落点：编辑抽屉要三步才打开，而这里地址就在眼前。
                <a
                  className="ms-chanbar__site"
                  href={channel.website_url}
                  target="_blank"
                  rel="noopener noreferrer"
                  aria-label="打开上游官网"
                  title={`上游官网：${channel.website_url}`}
                >
                  <Icon name="external" size={13} />
                </a>
              ) : null}
              {/* 开/关由渠道条右端的实体开关表达，这里**不再重复「已停用」徽标**。
                  唯独 status=3（自动停用）必须单独说：开关只显示"关着"，看不出
                  是被熔断摘掉的 —— 而这两种"关"的原因完全不同，运营要知道
                  是"我关的"还是"它自己挂了"。 */}
              {channel.status === 3 ? (
                <Tag tone="danger" title="失败率超阈值被自动摘除；确认上游恢复后拨动右侧开关即可重新参与选路">
                  {channelStatusLabel(channel.status)}
                </Tag>
              ) : null}
            </>
          ) : (
            // 全量视图的元信息：条数 + 两个可点诊断数（§5.2）。
            // summary 的 facet 语义由后端保证（在除两个诊断维度外的筛选上聚合），
            // 点 chip 只是套上对应筛选，数字不会因此跳变。
            <span className="small muted ms-summary">
              {q.isLoading ? (
                "加载中…"
              ) : (
                <>
                  {`共 ${total} 个模型`}
                  {summary && summary.no_route > 0 ? (
                    <button
                      type="button"
                      className="link-btn ms-summary__chip"
                      onClick={() => {
                        setFilters((f) => ({ ...f, fBinding: "unbound" }));
                        setPage(1);
                      }}
                    >
                      {summary.no_route} 无可用渠道
                    </button>
                  ) : null}
                </>
              )}
            </span>
          )
        }
        actions={
          channel ? (
            <>
              {/* 启停：实体开关。开关本身就是状态，所以不再配"启用/停用"文字按钮，
                  也不再单独挂状态徽标 —— 三件东西说同一件事是本条最啰嗦的地方。 */}
              <SwitchRow
                label=""
                ariaLabel={channel.status === 1 ? "停用渠道" : "启用渠道"}
                testId="chan-toggle"
                checked={channel.status === 1}
                disabled={statusMut.isPending}
                onChange={(on) => toggleChannelStatus(channel, on)}
              />
              <span className="ms-chanbar__sep" aria-hidden="true" />
              {/* 编辑是唯一带文字的动作：它通向"最重的那个表单"，
                  纯图标在这里会与右侧三个"一次性动作"混成一排。 */}
              <button
                type="button"
                className="btn btn-sm"
                onClick={() => onEditChannel(channel)}
              >
                <Icon name="edit" size={14} />
                编辑渠道
              </button>
              {/* 测试 / 删除是**窄动作**：图标 + aria-label + title 足够，
                  文字按钮会把渠道条挤到换行（尤其 900px 下）。 */}
              <button
                type="button"
                className="icon-btn"
                aria-label="拉取上游模型"
                title="拉取上游模型（原生优先，OpenAI 兼容兜底）"
                onClick={() => setPullOpen(true)}
              >
                <Icon name="download" size={16} />
              </button>
              <button
                type="button"
                className="icon-btn"
                aria-label={testingId === channel.id ? "测试中" : "测试连通"}
                title={testingId === channel.id ? "测试中…" : "测试连通（用第一把可用密钥打一次上游）"}
                disabled={testingId === channel.id}
                onClick={() => runTest(channel)}
              >
                <Icon name={testingId === channel.id ? "refresh" : "zap"} size={16} />
              </button>
              <button
                type="button"
                className="icon-btn icon-btn--danger"
                aria-label="删除渠道"
                title="删除渠道（需先解绑全部模型）"
                onClick={() => void removeChannel(channel)}
              >
                <Icon name="trash" size={16} />
              </button>
            </>
          ) : undefined
        }
      />

      <div className="ms-main__tools">
        <FilterBar
          fields={filterFields}
          value={filters}
          onChange={(id, value) => {
            setFilters((f) => ({ ...f, [id]: value }));
            setPage(1);
          }}
          onReset={() => {
            setFilters(EMPTY_FILTERS);
            setPage(1);
          }}
          onAction={(id) => {
            if (id === "btnNewModel") setDialog({ open: true, model: null });
            else if (id === "btnVendors") setVendorOpen(true);
          }}
        />
      </div>

      {warnings.length > 0 ? (
        <div className="alert-banner warn" role="status">
          <span>
            <b>已保存，但有 {warnings.length} 条价格提醒</b>
            <ul>
              {warnings.map((w) => (
                <li key={w}>{w}</li>
              ))}
            </ul>
          </span>
          <button type="button" className="btn btn-sm right" onClick={() => setWarnings([])}>
            知道了
          </button>
        </div>
      ) : null}

      <div className="ms-main__body">
        <DataTable
          label={channel ? "渠道模型" : "全部模型"}
          columns={columns}
          data={rows}
          total={total}
          page={page}
          pageSize={DEFAULT_PAGE_SIZE}
          onPageChange={setPage}
          sort={sorting}
          onSortChange={setSorting}
          loading={q.isLoading || channelPending}
          error={q.isError ? "模型列表加载失败" : undefined}
          empty={
            channel ? (
              /**
               * 渠道视图也要分两种情况：筛选没命中和真的没有模型。
               * 只说「这个渠道还没有模型」会让运营去建一个**已经存在**的模型（409），
               * 而实际原因只是关键词还留着上一条渠道的搜索词。
               */
              hasFilter ? (
                <EmptyState title="没有符合条件的模型" desc="换个关键词，或清空筛选再试。" />
              ) : (
                <EmptyState
                  title="这个渠道还没有模型"
                  desc="点「新建模型」建一个并自动绑到本渠道，或在全部模型视图用行内「渠道」把现有模型挂上来。"
                />
              )
            ) : (
              /**
               * 全部模型视图没有"新建"入口（见 filterFields 的注释），所以空表不能只说
               * "换个关键词" —— 一个模型都没有时，得把**唯一**的正确动线写出来，
               * 否则运营在这一页找不到任何能点的东西。
               */
              <EmptyState
                title={hasFilter ? "没有符合条件的模型" : "还没有任何模型"}
                desc={
                  hasFilter
                    ? "换个关键词，或清空筛选再试。"
                    : "模型必须挂在渠道上提供：请在左侧选择一个适配器 → 渠道，在渠道内「新建模型」（建完即绑定），或用行内「渠道」管理已有模型的绑定。"
                }
              />
            )
          }
        />
      </div>

      {/* 弹窗常驻（不随 open 卸载）：价格告警、草稿与开合动画都依赖节点保留。 */}
      <ModelDialog
        open={dialog.open}
        model={dialog.model}
        channel={channel}
        vendors={vendors}
        tagPalette={tagPalette}
        onClose={() => setDialog((d) => ({ ...d, open: false }))}
        onSaved={(w) => setWarnings(w)}
        onDeleted={() => setDialog((d) => ({ ...d, open: false }))}
      />

      <CapabilityDialog
        open={contractModel !== null}
        model={contractModel}
        onClose={() => setContractModel(null)}
        onSaved={() => void q.refetch()}
      />

      <BindingsDialog
        open={bindOpen.open}
        modelId={bindOpen.modelId}
        channels={channels}
        highlightChannelId={channel?.id ?? null}
        onClose={() => setBindOpen((b) => ({ ...b, open: false }))}
      />

      <UpstreamModelsDialog
        open={pullOpen}
        channel={channel}
        vendors={vendors}
        onClose={() => setPullOpen(false)}
        onImported={() => void q.refetch()}
      />

      <VendorManagerDialog open={vendorOpen} onClose={() => setVendorOpen(false)} />

    </section>
  );
}
