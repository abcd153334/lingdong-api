import { useEffect, useMemo, useRef, useState } from "react";
import { toast } from "sonner";

import { ChannelKeysSection } from "@/components/admin/ChannelKeysSection";
import { Drawer } from "@/components/common/Drawer";
import { Field } from "@/components/common/Field";
import { Icon } from "@/components/common/Icon";
import { Tip } from "@/components/common/Tip";
import { IconNameField } from "@/components/common/IconNameField";
import { SegmentedChips } from "@/components/common/SegmentedChips";
import { Select } from "@/components/common/Select";
import { SwitchRow } from "@/components/common/SwitchRow";
import {
  useCreateAdminChannelMutation,
  useUpdateAdminChannelMutation,
} from "@/lib/api";
import { ApiError } from "@/lib/apiClient";
import {
  AUTODL_MODE_LABELS,
  AUTODL_MODE_ORDER,
  AUTODL_MODE_TIPS,
  AUTODL_RESOLUTION_ITEMS,
  AUTODL_TIERS,
  AUTODL_WORKFLOW_DEFAULTS,
  autodlOptionsToForm,
  buildAutoDLOptions,
  emptyAutoDLForm,
  type AutoDLMode,
  type AutoDLOptionsForm,
  type AutoDLTier,
} from "@/lib/autodlOptions";
import { firstBlockingIssue, parseKeyLines, type KeyLineIssue } from "@/lib/channelKeys";
import {
  DUOMI_AUTH_ITEMS,
  DUOMI_DEFAULT_AUTH_PREFIX,
  DUOMI_DEFAULT_PATHS,
  DUOMI_MAX_OPTIONS_BYTES,
  DUOMI_MAX_SUNO_MV_LEN,
  DUOMI_METADATA_ITEMS,
  DUOMI_PATH_ITEMS,
  DUOMI_TRIBOOL_ITEMS,
  buildDuomiOptions,
  duomiKlingPrefixHint,
  duomiOptionsToForm,
  duomiOverridesHint,
  emptyDuomiForm,
  type DuomiAuthMode,
  type DuomiMetadataKey,
  type DuomiOptionsForm,
  type DuomiPathKey,
  type TriBool,
} from "@/lib/duomiOptions";
import { formatDateTime } from "@/lib/format";
import {
  mergeGrsaiAdapterOptions,
  parseGrsaiOverrides,
  stringifyGrsaiOverrides,
} from "@/lib/grsaiOverrides";
import {
  METASO_CONTEXT_IR_ITEMS,
  METASO_DEFAULT_QUERY_PATH,
  METASO_MAX_QUERY_PATH_LEN,
  METASO_RESOLUTION_ITEMS,
  METASO_TIERS,
  buildMetasoOptions,
  emptyMetasoForm,
  metasoOptionsToForm,
  type MetasoContextIR,
  type MetasoTier,
  type MetasoOptionsForm,
} from "@/lib/metasoOptions";
import type { AdapterInfo, ChannelItem, ChannelPayload, MultiKeyMode } from "@/types";

const MODE_ITEMS = [
  { key: "polling", label: "轮询" },
  { key: "random", label: "随机" },
];/** 渠道编辑器表单态（数值以字符串承载，提交时归一） */
interface ChannelForm {
  name: string;
  /** 图标 token（空串 = 首字占位）。与模型/供应商同一个选择器、同一个字段语义。 */
  icon: string;
  /**
   * `icon` 对应的可渲染地址（来自渠道响应）。
   *
   * 表单是受控的：没有这一列，编辑已有渠道时图标砖只能显示首字 ——
   * 令牌本身不可渲染（地址规则只在后端）。用户新选的图标由选择器内部记地址，
   * 所以这里只需装「打开表单那一刻服务端给的那张」。
   */
  iconUrl: string;
  adapterId: string;
  baseUrl: string;
  /**
   * 上游官网（展示/跳转用，不参与请求）。
   *
   * 空串 = 使用适配器默认官网；提交时恒带（空串 = 清空），否则"删掉官网"
   * 会变成"保持不变"。与 icon 的语义完全一致。
   */
  website: string;
  keysText: string;
  multiKeyMode: MultiKeyMode;
  /** 失败时换同渠道另一把密钥重试（默认关 = 与改造前一致） */
  switchKeyRetry: boolean;
  groups: string[];
  autoBan: boolean;
  rpm: string;
  cc: string;
  weight: string;
  priority: string;
  /**
   * 适配器私有配置（仅 supports_options 的适配器使用）。
   *
   * 每个适配器**各持一份**表单态，而不是共用一个联合字段：切换适配器时两边的值
   * 互不影响，提交时只取当前 adapter_id 对应的那一份。共用字段会让「从 AutoDL
   * 切到 Metaso，保存的是 AutoDL 的默认文档」这种脏写发生。
   */
  opts: AutoDLOptionsForm;
  metaso: MetasoOptionsForm;
  /** 多米API：四块（鉴权前缀 / 路径 / 透传白名单 / 模型覆盖），同样与另外两份互不串写 */
  duomi: DuomiOptionsForm;
  /** Grsai：只编辑 model_overrides（其余 adapter_options 原样保留，不在此表单覆盖） */
  grsaiOverridesText: string;
}

const emptyForm = (mode: MultiKeyMode = "random"): ChannelForm => ({
  name: "",
  icon: "",
  iconUrl: "",
  adapterId: "openai",
  baseUrl: "",
  website: "",
  keysText: "",
  multiKeyMode: mode,
  switchKeyRetry: false,
  groups: ["default"],
  autoBan: true,
  rpm: "60",
  cc: "10",
  weight: "5",
  priority: "1",
  opts: emptyAutoDLForm(),
  metaso: emptyMetasoForm(),
  duomi: emptyDuomiForm(),
  grsaiOverridesText: "",
});

const formFromChannel = (ch: ChannelItem): ChannelForm => ({
  name: ch.name,
  // 缺字段兜底成 ""（桩件/旧响应）：undefined 会让 IconNameField 的受控值跳变，
  // 而 `undefined` 提交上去是「不修改」，等于每次保存都悄悄保留旧图标。
  icon: ch.icon ?? "",
  iconUrl: ch.icon_url ?? "",
  adapterId: ch.adapter_id,
  baseUrl: ch.base_url,
  // 必须回填「自己配置的值」而不是有效值：把适配器默认写回输入框等于把继承固化成自定义。
  website: ch.website ?? "",
  keysText: "",
  multiKeyMode: ch.multi_key_mode,
  switchKeyRetry: ch.switch_key_retry ?? false,
  groups: [...ch.groups],
  autoBan: ch.auto_ban,
  rpm: String(ch.rpm_limit),
  cc: String(ch.max_concurrency),
  weight: String(ch.weight),
  priority: String(ch.priority),
  // 同上：未配置（null）时回填内置默认，运营能看到真实生效的工作流 ID
  opts: autodlOptionsToForm(ch.adapter_options),
  // 两份回填都跑：读不出自己那份键时落各自默认，只有当前适配器那份会被提交
  metaso: metasoOptionsToForm(ch.adapter_options),
  // 第三份同理（多米四块配置与 Metaso/AutoDL 的键完全不重叠，互不影响）
  duomi: duomiOptionsToForm(ch.adapter_options),
  // Grsai 只编辑 model_overrides；其余配置由保存时的合并逻辑原样保留
  grsaiOverridesText: stringifyGrsaiOverrides(ch.adapter_options?.model_overrides),
});
/**
 * 渠道新建 / 编辑抽屉（模型服务的「新建渠道」与渠道条上的「编辑」共用）。
 *
 * 与旧渠道页的区别只有两点，都是"合并成一个页面"带来的必然结果：
 *  1. 适配器由**左栏选中项**预填（`defaultAdapterId`），不再是页面顶部下拉选一遍；
 *  2. 只读的"模型绑定"块删除 —— 右栏就在抽屉后面显示同一份数据，
 *     同一事实两处渲染迟早会不一致。
 *
 * 表单态在 `open` 由 false → true 时按 `channel` 重建，之后列表重取
 * （改密钥后失效）不会覆盖正在编辑的草稿。
 */
export function ChannelForm({
  open,
  channel,
  channels,
  adapters,
  groups,
  defaultAdapterId,
  onClose,
  onCreated,
}: {
  open: boolean;
  /** null = 新建 */
  channel: ChannelItem | null;
  /** 当前渠道列表（编辑态取实时密钥数与余额） */
  channels: ChannelItem[];
  adapters: AdapterInfo[];
  groups: string[];
  /** 新建时的预选适配器（从左栏某个适配器下点「+」进来） */
  defaultAdapterId?: string;
  onClose: () => void;
  /**
   * 新建成功后的回调，参数是**服务端返回的整行**。
   *
   * 必须把 item 交出去：页面要立刻 `?c=<新 id>` 落到它上面，否则用户看到的是
   * "保存成功，右边还是空的"。id 只能从响应里拿 —— 客户端不猜主键。
   */
  onCreated?: (ch: ChannelItem) => void;
}) {
  const [form, setForm] = useState<ChannelForm>(() => emptyForm());
  // 历史特殊配置只读保留；该开关只影响保存时是否提交 null。
  const [clearHistoricalConfig, setClearHistoricalConfig] = useState(false);

  // 打开时按目标重建表单。用 ref 记住"这次打开是为谁"，而不是把 channel 放进依赖：
  // 列表失效重取会换掉对象引用，依赖它会**在编辑中途把草稿重置**。
  const openedFor = useRef("");
  useEffect(() => {
    if (!open) {
      openedFor.current = "";
      setClearHistoricalConfig(false);
      return;
    }
    const key = channel ? `e:${channel.id}` : `n:${defaultAdapterId ?? ""}`;
    if (openedFor.current === key) return;
    openedFor.current = key;
    setClearHistoricalConfig(false);
    setForm(
      channel
        ? formFromChannel(channel)
        : { ...emptyForm(), adapterId: defaultAdapterId || "openai" },
    );
  }, [open, channel, defaultAdapterId]);

  const createMut = useCreateAdminChannelMutation();
  const updateMut = useUpdateAdminChannelMutation();
  const isPending = createMut.isPending || updateMut.isPending;

  const setField = <K extends keyof ChannelForm>(key: K, value: ChannelForm[K]) =>
    setForm((f) => ({ ...f, [key]: value }));

  /**
   * 切换适配器时预填 Base URL。
   *
   * 只在「当前为空」或「当前仍是上一个适配器的默认值」时替换：运营手填过的地址
   * 永远不覆盖 —— 覆盖等于一次保存就把线上渠道打到别的域名。
   *
   * 为什么必须预填：有些适配器的路径前缀挂在 base_url 上（方舟的数据面在 `/api/v3`，
   * 而平台 canonical path 是 `/v1/...`）。少写一段的表现是**全部请求 404**，
   * 而管理台不会报任何错，只能靠一个个模型试出来。
   */
  const onAdapterChange = (nextId: string) => {
    const prevDefault = adapters.find((a) => a.id === form.adapterId)?.default_base_url ?? "";
    const nextDefault = adapters.find((a) => a.id === nextId)?.default_base_url ?? "";
    setForm((f) => {
      const cur = f.baseUrl.trim();
      const replace = cur === "" || cur === prevDefault;
      return { ...f, adapterId: nextId, baseUrl: replace ? nextDefault : f.baseUrl };
    });
  };

  // 嵌套对象必须逐层展开：直接把 f.opts.workflows 改掉会让 setForm 认为状态未变
  const setWorkflow = (mode: AutoDLMode, value: string) =>
    setForm((f) => ({
      ...f,
      opts: { ...f.opts, workflows: { ...f.opts.workflows, [mode]: value } },
    }));

  const setResolution = (tier: AutoDLTier, value: string) =>
    setForm((f) => ({
      ...f,
      opts: { ...f.opts, resolution: { ...f.opts.resolution, [tier]: value } },
    }));

  // Metaso 三个 setter 同理逐层展开（嵌套对象直接改不会触发重渲染）
  const setMetasoTier = (tier: MetasoTier, value: string) =>
    setForm((f) => ({
      ...f,
      metaso: { ...f.metaso, resolution: { ...f.metaso.resolution, [tier]: value } },
    }));

  const setMetasoContextIR = (v: MetasoContextIR) =>
    setForm((f) => ({ ...f, metaso: { ...f.metaso, contextIR: v } }));

  const setMetasoQueryPath = (v: string) =>
    setForm((f) => ({ ...f, metaso: { ...f.metaso, queryPath: v } }));

  // 多米四个 setter 同样逐层展开（paths 是嵌套对象，直接改不会触发重渲染）
  const setDuomi = <K extends keyof DuomiOptionsForm>(key: K, value: DuomiOptionsForm[K]) =>
    setForm((f) => ({ ...f, duomi: { ...f.duomi, [key]: value } }));

  const setDuomiPath = (key: DuomiPathKey, value: string) =>
    setForm((f) => ({
      ...f,
      duomi: { ...f.duomi, paths: { ...f.duomi.paths, [key]: value } },
    }));

  /** 白名单勾选：勾上追加到末尾，取消则移除；顺序由 buildDuomiOptions 归一 */
  const toggleDuomiMetadata = (key: DuomiMetadataKey, on: boolean) =>
    setForm((f) => ({
      ...f,
      duomi: {
        ...f.duomi,
        metadataAllow: on
          ? [...f.duomi.metadataAllow.filter((k) => k !== key), key]
          : f.duomi.metadataAllow.filter((k) => k !== key),
      },
    }));

  // 实时校验（纯函数）：错误就地显示在对应字段下，保存时再兜一道。
  const optsBuild = useMemo(() => buildAutoDLOptions(form.opts), [form.opts]);
  const metasoBuild = useMemo(() => buildMetasoOptions(form.metaso), [form.metaso]);
  const duomiBuild = useMemo(() => buildDuomiOptions(form.duomi), [form.duomi]);
  const grsaiOverridesBuild = useMemo(
    () => parseGrsaiOverrides(form.grsaiOverridesText),
    [form.grsaiOverridesText],
  );
  /**
   * 覆盖表的逐条错误合并成一行交给 `Field.hint`。
   *
   * 只给一句「配置不合法」运营无从下手（覆盖表是手写 JSON，错在哪一行必须说清）；
   * 但也不能每条渲染一个常驻小字 —— UI 契约门禁对 `div.hint` 是按文件冻结基线的，
   * 而 `Field.hint` 那条路径不计入。位置信息用 `模型ID.字段` 前缀表达。
   */
  const overridesErrorText = useMemo(() => {
    const parts: string[] = [];
    for (const [k, v] of Object.entries(duomiBuild.errors)) {
      if (!k.startsWith("model_overrides")) continue;
      parts.push(k === "model_overrides" ? v : `${k.slice("model_overrides.".length)}：${v}`);
    }
    return parts.join("；");
  }, [duomiBuild]);

  const adapterMeta = adapters.find((a) => a.id === form.adapterId);
  // 内置渠道的官网是出厂预设事实（如多米的推广链接）：不提供编辑入口，只保留跳转。
  const builtinChannel = Boolean(channel?.preset_group);
  /**
   * 可跳转的官网：当前输入合法就用它，否则回落到「已保存的有效值 / 适配器默认」。
   *
   * 半截输入（"http"、"example.com"）不渲染按钮：渲染出来就是一个死链，
   * 而运营会以为"填了但保存不了"是浏览器问题。
   */
  const websiteHref = (() => {
    if (builtinChannel) return channel?.website_url || "";
    const typed = form.website.trim();
    if (/^https?:\/\/[^\s]+$/i.test(typed)) return typed;
    return channel?.website_url || adapterMeta?.website || "";
  })();
  // 私有配置**不做兜底推断**：形状由适配器定义，猜错就是"配了没人读"。
  const optionsEnabled = adapterMeta?.supports_options === true;
  /**
   * 管理台是否**认识**这个适配器的私有配置形状。
   *
   * `supports_options` 只说「后端接受配置」，不说「前端知道怎么填」。两者必须分开判：
   * 未知形状时既不能渲染 AutoDL 表单（会写入完全无关的文档），也不能下发默认文档
   * （等于用 AutoDL 的默认值覆盖别人的配置）。此时保持「不传 = 不修改」。
   */
  const optionsKnown =
    form.adapterId === "autodl" ||
    form.adapterId === "metaso" ||
    form.adapterId === "duomiapi" ||
    form.adapterId === "grsai";
  // 当前适配器该用哪一份：未知形状时两者皆空（不渲染、不校验、不下发）
  const optionsForm = optionsEnabled && optionsKnown ? form.adapterId : "";
  const optionsErrors: Record<string, string> =
    optionsForm === "metaso"
      ? (metasoBuild.errors as Record<string, string>)
      : optionsForm === "duomiapi"
        ? (duomiBuild.errors as Record<string, string>)
        : optionsForm === "autodl"
          ? (optsBuild.errors as Record<string, string>)
          : optionsForm === "grsai" && grsaiOverridesBuild.error
            ? { model_overrides: grsaiOverridesBuild.error }
            : {};
  const optionsValue: Record<string, unknown> | null =
    optionsForm === "metaso"
      ? metasoBuild.value
      : optionsForm === "duomiapi"
        ? duomiBuild.value
        : optionsForm === "autodl"
          ? optsBuild.value
          : optionsForm === "grsai" && grsaiOverridesBuild.value
            ? mergeGrsaiAdapterOptions(channel?.adapter_options, grsaiOverridesBuild.value)
            : null;

  // 下拉文案用中文名（规格是 `spec:<slug>`，直接显示等于让运营读标识符）；
  // 值永远是 id，回填与保存都只认 id。
  const adapterOptions: [string, string][] = adapters.map((a) => [a.id, a.label || a.id]);
  if (channel && !adapters.some((a) => a.id === channel.adapter_id)) {
    adapterOptions.unshift([channel.adapter_id, channel.adapter_id]);
  }

  /** 编辑态密钥池的渠道状态：取列表的实时行，停用/启用会改变"最后一把"的守卫条件。 */
  const liveChannel = channel ? (channels.find((c) => c.id === channel.id) ?? channel) : null;

  /** 新建态的实时解析（供「保存（新增 N 把）」与行级报错共用）。 */
  const parsedKeys = channel ? null : parseKeyLines(form.keysText);
  const keysIssue = parsedKeys ? firstBlockingIssue(parsedKeys.issues) : null;

  const toggleGroup = (g: string) =>
    setForm((f) => ({
      ...f,
      groups: f.groups.includes(g) ? f.groups.filter((x) => x !== g) : [...f.groups, g],
    }));

  const submitForm = () => {
    const name = form.name.trim();
    if (!name) return toast.error("请填写渠道名称");
    if (!form.adapterId.trim()) return toast.error("请选择适配器");
    if (!/^https?:\/\//.test(form.baseUrl.trim()))
      return toast.error("Base URL 需以 http:// 或 https:// 开头");
    if (form.website.trim() && !/^https?:\/\/[^\s]+$/i.test(form.website.trim()))
      return toast.error("官网需以 http:// 或 https:// 开头");
    if (!form.groups.length) return toast.error("至少选择一个可用分组");

    // 新建：按行解析、逐行报错（密钥内部有空格、脱敏指纹、重复都由 parseKeyLines 判）。
    // 编辑：密钥池不在这个表单里 —— 它只有一条写路径（面板的 PATCH /keys）。
    const parsed = channel ? { keys: [] as string[], issues: [] as KeyLineIssue[] } : parseKeyLines(form.keysText);
    const blocking = firstBlockingIssue(parsed.issues);
    if (blocking) {
      return toast.error(blocking.line > 0 ? `第 ${blocking.line} 行：${blocking.message}` : blocking.message);
    }
    const keys = parsed.keys;
    if (!channel && !keys.length) return toast.error("新建渠道至少填 1 个密钥");

    const weight = Number(form.weight) || 0;
    const priority = Number(form.priority) || 0;
    if (weight < 0 || priority < 1) return toast.error("权重需 ≥0，优先级需 ≥1");

    // 私有配置同理：后端会拒，但它的 400 只有一句话，运营不知道该改哪一项。
    if (optionsEnabled && optionsKnown) {
      const firstOptError = Object.values(optionsErrors)[0];
      if (firstOptError) {
        toast.error(firstOptError);
        return;
      }
    }

    const adapterChanged = channel ? form.adapterId.trim() !== channel.adapter_id : false;
    const payload: ChannelPayload = {
      name,
      // 恒提交（含空串 = 清空）：省略等于「保持不变」，清除图标就永远不生效。
      icon: form.icon,
      adapter_id: form.adapterId.trim(),
      base_url: form.baseUrl.trim(),
      // 内置渠道的官网由出厂预设固定：不提交，避免被后端判成自定义修改。
      ...(builtinChannel ? {} : { website: form.website.trim() }),
      multi_key_mode: form.multiKeyMode,
      switch_key_retry: form.switchKeyRetry,
      groups: [...form.groups],
      auto_ban: form.autoBan,
      weight,
      priority,
      rpm_limit: Number(form.rpm) || 0,
      max_concurrency: Number(form.cc) || 0,
      // keys 只在新建时提交：PUT 不受理（后端 400），已有渠道的密钥池走面板。
      ...(channel ? {} : { keys }),
      // 历史特殊配置：适配器未变化且支持声明式时原样保留；清空则显式传 null。
      // 适配器变化或非声明式时省略，由后端在适配器变化时清空、未变化时保留。
      ...(channel && !adapterChanged && (adapterMeta?.supports_declarative ?? false)
        ? { adapter_config: clearHistoricalConfig ? null : channel.adapter_config }
        : {}),
      // 私有配置只在「适配器支持 + 管理台认识其形状」时下发：
      //   支持但形状未知时**不传**（后端语义：不传 = 不修改），避免用别的适配器的默认文档覆盖它。
      ...(optionsValue ? { adapter_options: optionsValue } : {}),
    };

    const done = (msg: string) => {
      onClose();
      toast.success(msg);
    };
    const fail = (error: unknown) =>
      toast.error(error instanceof ApiError ? error.message : "保存失败，请稍后重试");

    if (channel) {
      updateMut.mutate({ id: channel.id, body: payload }, { onSuccess: () => done("渠道已更新"), onError: fail });
      return;
    }
    createMut.mutate(payload, {
      onSuccess: (data) => {
        done("渠道已创建");
        onCreated?.(data.item);
      },
      onError: fail,
    });
  };
  return (
    <>
      <Drawer
        open={open}
        onClose={onClose}
        title={channel ? `编辑渠道 · ${channel.name}` : "新建渠道"}
        titleIcon={channel ? { url: channel.icon_url, name: channel.name } : undefined}
        actions={[
          { label: "取消", onClick: onClose },
          { label: "保存", variant: "primary", disabled: isPending, onClick: submitForm },
        ]}
      >
        {/* 身份区：图标 + 名称同一行（左图右文）。识别渠道靠的就是「名字 + 图」，
            分两行等于让运营改完名字再往下找一块只有图的字段。
            渠道没有上游实体可继承，所以不传 fallback —— 留空即首字。 */}
        <Field label="渠道名称" req htmlFor="chz-name">
          <IconNameField
            id="chz-name"
            icon={form.icon}
            iconUrl={form.iconUrl}
            onIconChange={(v) => setField("icon", v)}
            initialFrom="渠道"
            text={form.name}
            onTextChange={(v) => setField("name", v)}
            placeholder="例如：OpenAI 官方"
            maxLength={64}
          />
        </Field>

        <div className="form-grid">
          <Field label="适配器" req htmlFor="chz-adapter">
            <Select
              id="chz-adapter"
              items={adapterOptions}
              value={form.adapterId}
              onChange={(e) => onAdapterChange(e.target.value)}
            />
          </Field>
          <Field
            label="Base URL"
            req
            htmlFor="chz-url"
            tip="直接填厂商文档里的 Base URL，可带 /v1、/api/v3；平台会自动处理版本前缀"
          >
            {/* 官网跳转与 Base URL 并排：运营看到上游地址的那一刻，最可能想核对
                上游是谁。有效官网为空时整块不渲染（不留一个点了没反应的灰按钮）。 */}
            <div className="field-row">
              <input
                id="chz-url"
                type="text"
                placeholder={adapterMeta?.default_base_url || "https://api.openai.com"}
                value={form.baseUrl}
                onChange={(e) => setField("baseUrl", e.target.value)}
              />
              {websiteHref && !builtinChannel ? (
                <a
                  className="field-row__go"
                  href={websiteHref}
                  target="_blank"
                  rel="noopener noreferrer"
                  aria-label="打开上游官网"
                  title={websiteHref}
                >
                  <Icon name="external" size={15} />
                </a>
              ) : null}
            </div>
          </Field>
        </div>

        <Field label="官网" htmlFor={builtinChannel ? undefined : "chz-site"}>
          {builtinChannel ? (
            websiteHref ? (
              <a
                className="btn btn-sm"
                href={websiteHref}
                target="_blank"
                rel="noopener noreferrer"
                aria-label="打开上游官网"
                title={websiteHref}
              >
                <Icon name="external" size={15} />
                打开官网
              </a>
            ) : (
              <span className="small muted">未配置官网</span>
            )
          ) : (
            <input
              id="chz-site"
              type="text"
              placeholder={adapterMeta?.website || "https://example.com"}
              value={form.website}
              onChange={(e) => setField("website", e.target.value)}
            />
          )}
        </Field>

        {channel ? (
          // 编辑态：密钥池平铺在抽屉里，**不再开第二层抽屉**。
          // 关闭抽屉即卸载：重开时必定重新拉一次（冷却/最近错误是实时态），
          // 也顺带清掉"改到一半的别名/新密钥"这类草稿。
          // 这里不用 Field 包：Field 的 htmlFor 会指向编辑态并不存在的 #chz-keys。
          open ? (
            <ChannelKeysSection
              key={channel.id}
              channelId={channel.id}
              channelStatus={liveChannel?.status ?? channel.status}
            />
          ) : null
        ) : (
          <Field
            label="密钥池"
            req
            htmlFor="chz-keys"
            tip="每行一个，至少一行。多个密钥按调度模式轮换；单把失败会自动换下一把"
            hint={
              keysIssue
                ? keysIssue.line > 0
                  ? `第 ${keysIssue.line} 行：${keysIssue.message}`
                  : keysIssue.message
                : undefined
            }
            hintWarn={!!keysIssue}
          >
            <textarea
              id="chz-keys"
              rows={3}
              placeholder={"sk-xxxx\nsk-yyyy"}
              value={form.keysText}
              onChange={(e) => setField("keysText", e.target.value)}
            />
          </Field>
        )}

        <Field label="多密钥调度">
          <SegmentedChips
            items={MODE_ITEMS}
            value={form.multiKeyMode}
            onChange={(v) => setField("multiKeyMode", v as MultiKeyMode)}
          />
        </Field>

        <SwitchRow
          label="失败时换同渠道其它密钥重试"
          id="chz-keyretry"
          checked={form.switchKeyRetry}
          onChange={(v) => setField("switchKeyRetry", v)}
        />

        <SwitchRow
          label="失败自动停用"
          tip="失败率超阈值时自动摘除，需手动拨回来"
          id="chz-autoban"
          checked={form.autoBan}
          onChange={(v) => setField("autoBan", v)}
        />

        <Field label="可用分组" req tip="决定这条渠道按哪套价目收费">
          <SegmentedChips
            items={groups.map((g) => ({ key: g, label: g }))}
            multiple
            values={form.groups}
            onChange={toggleGroup}
          />
        </Field>

        <div className="grid grid-2">
          <Field label="每分钟请求上限" htmlFor="chz-rpm">
            <input
              id="chz-rpm"
              type="number"
              min={0}
              value={form.rpm}
              onChange={(e) => setField("rpm", e.target.value)}
            />
          </Field>
          <Field label="并发上限" htmlFor="chz-cc">
            <input
              id="chz-cc"
              type="number"
              min={0}
              value={form.cc}
              onChange={(e) => setField("cc", e.target.value)}
            />
          </Field>
          <Field label="权重" htmlFor="chz-weight" tip="同优先级按比例分流；填 0 按 10 算">
            <input
              id="chz-weight"
              type="number"
              min={0}
              value={form.weight}
              onChange={(e) => setField("weight", e.target.value)}
            />
          </Field>
          <Field
            label="优先级"
            req
            htmlFor="chz-priority"
            tip="越小越先用；同级再按权重分摊"
          >
            <input
              id="chz-priority"
              type="number"
              min={1}
              value={form.priority}
              onChange={(e) => setField("priority", e.target.value)}
            />
          </Field>
        </div>

        {optionsForm === "autodl" ? (
          <>
            <div className="blk-title">
              上游工作流映射
              <span className="hint-inline">
                <Tip text="按请求内容自动选四种模式之一。上游上新只改这里、不用改代码；四个 ID 不能重复（一个工作流服务两种模式，必有一种跑错）" />
              </span>
            </div>
            <div className="row-acts">
              <button
                type="button"
                className="btn btn-sm"
                onClick={() => setForm((f) => ({ ...f, opts: emptyAutoDLForm() }))}
              >
                恢复内置默认
              </button>
            </div>

            <div className="grid grid-2">
              {AUTODL_MODE_ORDER.map((mode) => (
                <Field
                  key={mode}
                  label={AUTODL_MODE_LABELS[mode]}
                  htmlFor={`chz-wf-${mode}`}
                  tip={AUTODL_MODE_TIPS[mode]}
                  hint={optsBuild.errors[`workflows.${mode}`]}
                  hintWarn={!!optsBuild.errors[`workflows.${mode}`]}
                >
                  <input
                    id={`chz-wf-${mode}`}
                    type="text"
                    maxLength={64}
                    className="mono"
                    placeholder={AUTODL_WORKFLOW_DEFAULTS[mode]}
                    value={form.opts.workflows[mode]}
                    onChange={(e) => setWorkflow(mode, e.target.value)}
                  />
                </Field>
              ))}
            </div>

            <div className="blk-title">
              分辨率档位映射
              <span className="hint-inline">
                <Tip text="平台计费档 → 上游画质名。上游最高 768p，所以 720p 档映射到 768p；1080p 默认「不支持」，要了就拒绝，不会静默降档还按 1080p 收钱" />
              </span>
            </div>
            <div className="grid grid-2">
              {AUTODL_TIERS.map((tier) => (
                <Field
                  key={tier}
                  label={`${tier} 档`}
                  htmlFor={`chz-res-${tier}`}
                  hint={optsBuild.errors[`resolution_map.${tier}`]}
                  hintWarn={!!optsBuild.errors[`resolution_map.${tier}`]}
                >
                  <Select
                    id={`chz-res-${tier}`}
                    items={AUTODL_RESOLUTION_ITEMS}
                    value={form.opts.resolution[tier]}
                    onChange={(e) => setResolution(tier, e.target.value)}
                  />
                </Field>
              ))}
            </div>
          </>
        ) : null}

        {optionsForm === "metaso" ? (
          <>
            <div className="blk-title">
              通道选项
              <span className="hint-inline">
                <Tip text="标准 / 优先是两个模型 ID（优先贵 2 倍）。平台先按模型价冻结再选渠道，所以走哪条只能由渠道定 —— 请求体里的 fast_mode 一律忽略，否则用户能按标准价买优先通道" />
              </span>
            </div>

            <SwitchRow
              id="chz-metaso-fast"
              label="使用优先通道（fast_mode）"
              tip="只有绑了 metaso-h3-fast 的渠道才开"
              checked={form.metaso.fastMode}
              onChange={(v) => setForm((f) => ({ ...f, metaso: { ...f.metaso, fastMode: v } }))}
            />
            {form.metaso.fastMode ? (
              <div className="hint warn">
                按优先通道下单：本渠道绑的模型必须是 metaso-h3-fast（2 倍价），否则收的和付的倒挂。
              </div>
            ) : null}

            <Field
              label="上下文理解（context_ir_enabled）"
              htmlFor="chz-metaso-cir"
              tip="默认不下发该字段"
            >
              <Select
                id="chz-metaso-cir"
                items={METASO_CONTEXT_IR_ITEMS}
                value={form.metaso.contextIR}
                onChange={(e) => setMetasoContextIR(e.target.value as MetasoContextIR)}
              />
            </Field>

            <div className="blk-title">
              分辨率档位映射
              <span className="hint-inline">
                <Tip text="四档默认全开。清成「未开通」后该档请求在本地直接拒（不会降档顶上）；上游 2K 档最长 15 秒，超了提交前就拦" />
              </span>
            </div>
            <div className="grid grid-2">
              {METASO_TIERS.map((tier) => (
                <Field
                  key={tier}
                  label={`${tier} 档`}
                  htmlFor={`chz-metaso-res-${tier}`}
                  hint={metasoBuild.errors[`resolution_map.${tier}`]}
                  hintWarn={!!metasoBuild.errors[`resolution_map.${tier}`]}
                >
                  <Select
                    id={`chz-metaso-res-${tier}`}
                    items={METASO_RESOLUTION_ITEMS}
                    value={form.metaso.resolution[tier]}
                    onChange={(e) => setMetasoTier(tier, e.target.value)}
                  />
                </Field>
              ))}
            </div>

            <Field
              label="任务查询路径"
              htmlFor="chz-metaso-qp"
              tip="留空用内置默认，通常以 / 结尾"
              hint={metasoBuild.errors.query_path}
              hintWarn={!!metasoBuild.errors.query_path}
            >
              <input
                id="chz-metaso-qp"
                type="text"
                className="mono"
                maxLength={METASO_MAX_QUERY_PATH_LEN}
                placeholder={METASO_DEFAULT_QUERY_PATH}
                value={form.metaso.queryPath}
                onChange={(e) => setMetasoQueryPath(e.target.value)}
              />
            </Field>
          </>
        ) : null}

        {optionsForm === "duomiapi" ? (
          <>
            <div className="blk-title">
              请求选项
              <span className="hint-inline">
                <Tip text="多米把火山 / 可灵 / Gemini / SUNO 合在一个域名下，各自的信封不同。这里配本渠道的出网方式；用哪套信封由「模型 ID → 协议档案」决定，不看请求体" />
              </span>
            </div>

            <Field
              label="鉴权前缀"
              htmlFor="chz-duomi-auth"
              hint={
                duomiBuild.errors.auth_prefix ||
                (form.duomi.authMode === "default"
                  ? `实际发：Authorization: ${DUOMI_DEFAULT_AUTH_PREFIX}<token>`
                  : form.duomi.authMode === "none"
                    ? "实际发：Authorization: <token>（不带前缀）"
                    : "实际发：按填写内容原样拼")
              }
              hintWarn={!!duomiBuild.errors.auth_prefix}
            >
              <Select
                id="chz-duomi-auth"
                items={DUOMI_AUTH_ITEMS}
                value={form.duomi.authMode}
                onChange={(e) => setDuomi("authMode", e.target.value as DuomiAuthMode)}
              />
            </Field>
            {form.duomi.authMode === "custom" ? (
              <Field
                label="自定义前缀内容"
                htmlFor="chz-duomi-auth-custom"
                tip="尾随空格是有效的（Bearer 与 Bearer␠ 是两个头），不会被裁剪"
                hint={duomiBuild.errors.auth_prefix}
                hintWarn={!!duomiBuild.errors.auth_prefix}
              >
                <input
                  id="chz-duomi-auth-custom"
                  type="text"
                  className="mono"
                  maxLength={40}
                  placeholder={DUOMI_DEFAULT_AUTH_PREFIX}
                  value={form.duomi.authCustom}
                  onChange={(e) => setDuomi("authCustom", e.target.value)}
                />
              </Field>
            ) : null}

            <div className="blk-title">
              上游路径
              <span className="hint-inline">
                <Tip text="留空用内置默认，只有上游改版本号时才需要动。可灵的前缀要以 / 结尾（任务号直接拼在后面）；填错的症状是「提交成功但永远查不到」" />
              </span>
            </div>
            <div className="grid grid-2">
              {DUOMI_PATH_ITEMS.map(([key, label]) => (
                <Field
                  key={key}
                  label={label}
                  // 路径键本身带点（seedance.submit），不能直接拼进 id：
                  // `#chz-duomi-path-kling.prefix` 会被浏览器当成「id + class」而找不到元素。
                  htmlFor={`chz-duomi-path-${key.replace(/\./g, "-")}`}
                  hint={
                    duomiBuild.errors[`paths.${key}`] ||
                    (key === "kling.prefix" ? duomiKlingPrefixHint(form.duomi.paths[key]) : undefined)
                  }
                  hintWarn={!!duomiBuild.errors[`paths.${key}`]}
                >
                  <input
                    id={`chz-duomi-path-${key.replace(/\./g, "-")}`}
                    type="text"
                    className="mono"
                    placeholder={DUOMI_DEFAULT_PATHS[key]}
                    value={form.duomi.paths[key]}
                    onChange={(e) => setDuomiPath(key, e.target.value)}
                  />
                </Field>
              ))}
            </div>

            <div className="blk-title">
              metadata 透传白名单
              <span className="hint-inline">
                <Tip text="只有勾选的键能透传给上游，其余直接 400。generate_audio / watermark 会改变上游产出与成本 —— 放行前确认价目已把这部分成本算进去。全不勾 = 一个都不透传" />
              </span>
            </div>
            <Field
              label="允许透传的键"
              htmlFor={`chz-duomi-md-${DUOMI_METADATA_ITEMS[0][0]}`}
              hint={duomiBuild.errors.metadata_allow}
              hintWarn={!!duomiBuild.errors.metadata_allow}
            >
              <div>
                {DUOMI_METADATA_ITEMS.map(([key, label]) => (
                  <SwitchRow
                    key={key}
                    id={`chz-duomi-md-${key}`}
                    label={label}
                    checked={form.duomi.metadataAllow.includes(key)}
                    onChange={(v) => toggleDuomiMetadata(key, v)}
                  />
                ))}
              </div>
            </Field>

            <div className="blk-title">
              音乐默认参数（SUNO）
              <span className="hint-inline">
                <Tip text="决定这个渠道出的是「歌」还是「纯音乐」—— 属于产品形态，所以放渠道侧；调用方仍可用同名键覆盖。两项都选「沿用内置默认」就不写配置" />
              </span>
            </div>
            <div className="grid grid-2">
              <Field
                label="默认自定义歌词模式"
                htmlFor="chz-duomi-suno-custom"
                hint={duomiBuild.errors.suno_defaults}
                hintWarn={!!duomiBuild.errors.suno_defaults}
              >
                <Select
                  id="chz-duomi-suno-custom"
                  value={form.duomi.sunoCustomMode}
                  onChange={(e) => setDuomi("sunoCustomMode", e.target.value as TriBool)}
                  items={DUOMI_TRIBOOL_ITEMS as [string, string][]}
                />
              </Field>
              <Field label="默认纯音乐（不唱）" htmlFor="chz-duomi-suno-inst">
                <Select
                  id="chz-duomi-suno-inst"
                  value={form.duomi.sunoInstrumental}
                  onChange={(e) => setDuomi("sunoInstrumental", e.target.value as TriBool)}
                  items={DUOMI_TRIBOOL_ITEMS as [string, string][]}
                />
              </Field>
            </div>
            <Field
              label="上游模型版本（可选）"
              htmlFor="chz-duomi-suno-mv"
              tip="留空 = 用绑定表里的上游模型名（如 chirp-v4）"
              hint={duomiBuild.errors["suno_defaults.mv"]}
              hintWarn={!!duomiBuild.errors["suno_defaults.mv"]}
            >
              <input
                id="chz-duomi-suno-mv"
                type="text"
                maxLength={DUOMI_MAX_SUNO_MV_LEN}
                placeholder="chirp-v4"
                value={form.duomi.sunoMv}
                onChange={(e) => setDuomi("sunoMv", e.target.value)}
              />
            </Field>

            <div className="blk-title">
              模型协议覆盖（可选，JSON）
              <span className="hint-inline">
                <Tip text={duomiOverridesHint()} />
              </span>
            </div>
            <Field
              label="model_overrides"
              htmlFor="chz-duomi-ov"
              tip={`形状：{"模型ID": {"protocol": "...", "mode": "std|pro", "upstream_model": "..."}}；留空 = 用内置档案；上限 ${DUOMI_MAX_OPTIONS_BYTES} 字节`}
              hint={overridesErrorText}
              hintWarn={!!overridesErrorText}
            >
              <textarea
                id="chz-duomi-ov"
                className="mono"
                rows={8}
                spellCheck={false}
                placeholder={'{\n  "my-seedance-lite": { "protocol": "seedance", "upstream_model": "doubao-seedance-lite-260101" }\n}'}
                value={form.duomi.overridesText}
                onChange={(e) => setDuomi("overridesText", e.target.value)}
              />
            </Field>
          </>
        ) : null}

        {optionsForm === "grsai" ? (
          <>
            <div className="blk-title">
              模型协议覆盖（可选，JSON）
              <span className="hint-inline">
                <Tip text="内置档案只是默认推断，不是白名单。新模型若命名无法推断协议，在这里按平台模型 ID 指定 protocol；其余 Grsai 配置（鉴权/路径/档位映射）保持原值不变。" />
              </span>
            </div>
            <Field
              label="model_overrides"
              htmlFor="chz-grsai-ov"
              tip={'形状：{"平台模型ID": {"protocol": "..."}}；留空 = 不配置；上限 4096 字节'}
              hint={grsaiOverridesBuild.error}
              hintWarn={!!grsaiOverridesBuild.error}
            >
              <textarea
                id="chz-grsai-ov"
                className="mono"
                rows={8}
                spellCheck={false}
                placeholder={'{\n  "my-video-model": { "protocol": "video.wan" }\n}'}
                value={form.grsaiOverridesText}
                onChange={(e) => setField("grsaiOverridesText", e.target.value)}
              />
            </Field>
          </>
        ) : null}

        {optionsEnabled && !optionsKnown ? (
          <div className="small muted">
            适配器「{form.adapterId}」声明了渠道级私有配置，但管理台还没有对应表单。
            编辑已有渠道时不会改动它的配置（不传 = 不修改）；如需调整请走 API。
          </div>
        ) : null}

        {channel && Object.keys(channel.adapter_config ?? {}).length > 0 ? (
          <Field label="历史特殊配置（已保留）" htmlFor="chz-historical-config">
            <div className="small muted">
              该渠道包含历史特殊适配配置，已原样保留；新建渠道不再提供该配置。
            </div>
            <details>
              <summary className="small muted">查看配置</summary>
              <pre id="chz-historical-config" className="mono small">
                {JSON.stringify(channel.adapter_config, null, 2)}
              </pre>
            </details>
            {adapterMeta?.supports_declarative && form.adapterId === channel.adapter_id ? (
              <div className="row-acts">
                <button
                  type="button"
                  className="btn btn-sm"
                  onClick={() => setClearHistoricalConfig((v) => !v)}
                >
                  {clearHistoricalConfig ? "恢复保留" : "清空历史配置"}
                </button>
                {clearHistoricalConfig ? <span className="small muted">保存后将清空</span> : null}
              </div>
            ) : (
              <div className="small muted">
                当前适配器不支持声明式配置，历史配置仅保留，无法在管理台清空。
              </div>
            )}
          </Field>
        ) : null}


        {channel ? (
          <div className="kv-grid mt16">
            <div className="kv">
              <div className="k">渠道余额</div>
              <div className="v">{channel.balance_cny === null ? "—" : `¥${channel.balance_cny.toFixed(2)}`}</div>
            </div>
            <div className="kv">
              <div className="k">最近测试</div>
              <div className="v small">
                {channel.health?.last_test_at ? formatDateTime(channel.health.last_test_at) : "未测试"}
                {channel.health?.last_error ? ` · ${channel.health.last_error}` : ""}
              </div>
            </div>
          </div>
        ) : null}
      </Drawer>
    </>
  );
}
