import { useCallback, useMemo, useState } from "react";

import { Dialog } from "@/components/common/Dialog";
import { EntityIcon } from "@/components/common/EntityIcon";
import { Icon, type IconName } from "@/components/common/Icon";
import { PageTabPanels } from "@/components/common/PageTabs";
import { Tag } from "@/components/common/StatusTag";
import { toastOk } from "@/components/common/Toaster";
import { toastApiError } from "@/lib/apiToast";
import { useSetAppStatusMutation, useUpdateAppMutation } from "@/lib/api";
import { cn, assertNever } from "@/lib/utils";
import type { AdminAppItem } from "@/types";
import type { PageTab } from "@/lib/pageTabs";
import { appModuleOf } from "@/apps/registry.gen";
import { AppEditDialog } from "./AppEditDialog";
import { AdsTab } from "./tabs/AdsTab";
import { BrandTab } from "./tabs/BrandTab";
import { NoticesTab } from "./tabs/NoticesTab";
import { OverviewTab } from "./tabs/OverviewTab";
import { ReleasesTab } from "./tabs/ReleasesTab";

/** 应用包页签的 key 前缀（模块页签由 registry.gen.ts 生成）。 */
const MODULE_TAB_PREFIX = "module:";

/** 左侧分区导航的静态项。 */
type StaticAppTabKey = "overview" | "brand" | "notices" | "ads" | "releases";

/** 静态分区必须是模块级常量：每次 render 新建数组会让下游 memo 失效。 */
const APP_SECTIONS: readonly { key: StaticAppTabKey; label: string; icon: IconName }[] = [
  { key: "overview", label: "概览", icon: "home" },
  { key: "brand", label: "品牌", icon: "tag" },
  { key: "notices", label: "公告", icon: "bell" },
  { key: "ads", label: "广告", icon: "megaphone" },
  { key: "releases", label: "版本", icon: "refresh" },
];

/** 应用包页签：由 registry.gen.ts 生成，key 以 module: 前缀收敛。 */
type ModuleTabKey = `module:${string}`;
type AppTabKey = StaticAppTabKey | ModuleTabKey;
type ModuleTab = PageTab<AppTabKey>;

/** 页签与面板共用的 id 前缀（同一次渲染里必须唯一）。 */
const TAB_ID = "app-manage";

/** 没有任何分区脏态时的共享空对象：避免每帧新建 `{}` 让下游 memo 全失效。 */
const EMPTY_DIRTY: Partial<Record<AppTabKey, boolean>> = {};

type UiState = {
  /** 这份状态属于哪个应用。换应用 / 关闭后重开都靠它判定"新会话"。 */
  appId: number;
  tab: AppTabKey;
  dirty: Partial<Record<AppTabKey, boolean>>;
};

/** 判别应用包页签：模板字面量在运行期是 string，这里做唯一一次类型收敛。 */
function isModuleTab(k: AppTabKey): k is ModuleTabKey {
  return k.startsWith(MODULE_TAB_PREFIX);
}

function moduleTabKey(key: string): ModuleTabKey {
  return `${MODULE_TAB_PREFIX}${key}`;
}

/**
 * 应用管理弹窗（左侧分区导航 + 右侧内容）。
 *
 * 布局约定：
 *  1. **左栏固定分区导航**（概览 / 品牌 / 公告 / 版本 / 应用包页签），身份区在导航上方，
 *     页签不再堆在顶栏 —— 页签数量不随模块与运行期数据增长而挤压标题。
 *  2. **右栏是唯一滚动容器**：`.app-manage-pane > .page-tabs > .tab-panel` 承担滚动，
 *     弹窗外壳定高，切分区时尺寸恒定（理由见 components.css 的 `.app-manage-dialog`）。
 *  3. **没有底栏**：关闭路径是右上角 X / Esc / 点遮罩三条；「查看密钥」在概览分区里。
 *  4. **状态挂在最外层**：换应用与关闭都不重挂 `Dialog`（那会丢掉关闭过渡），
 *     改用「带 appId 的会话状态」。
 */
export function AppManageDialog({
  app,
  outOfFilter = false,
  onClose,
  onOpenKeys,
}: {
  app: AdminAppItem | null;
  /** 该行已不符合当前筛选（列表里查不到了），弹窗仍在展示最后一次快照。 */
  outOfFilter?: boolean;
  onClose: () => void;
  onOpenKeys: (app: AdminAppItem) => void;
}) {
  const appId = app?.id ?? 0;
  const [ui, setUi] = useState<UiState | null>(null);
  const [editing, setEditing] = useState(false);

  // 关闭即清空会话状态（渲染期同步 state，React 官方的 "adjusting state when props
  // change"）。为什么必须清：BrandTab 上报脏态时没有 cleanup，卸载不会回调
  // `onDirtyChange(false)`，不清就会把「未保存」圆点带到下一次打开。
  if (app === null && ui !== null) setUi(null);

  // 换应用 = 新会话：渲染期归一，不写 effect（effect 会先渲染一帧旧分区，
  // 那一帧的 aria-controls 指向不存在的面板）。
  const cur = app && ui?.appId === app.id ? ui : null;
  const tab: AppTabKey = cur?.tab ?? "overview";
  const dirty = cur?.dirty ?? EMPTY_DIRTY;

  /** 所有写点都走它：自动带上"当前应用"的会话基线，避免手写 prev 判断。 */
  const patch = useCallback(
    (next: Partial<Pick<UiState, "tab" | "dirty">>) => {
      setUi((prev) => {
        const base =
          prev && prev.appId === appId ? prev : { appId, tab: "overview" as AppTabKey, dirty: EMPTY_DIRTY };
        return { ...base, ...next };
      });
    },
    [appId],
  );

  // 应用包页签：只有 apps.slug 命中已注册模块时出现；删除模块目录并重新生成后自然消失。
  const moduleSlug = app?.has_module ? app.slug : "";
  const moduleTabs = useMemo<ModuleTab[]>(() => {
    const mod = moduleSlug ? appModuleOf(moduleSlug) : null;
    return (mod?.tabs ?? [])
      .slice()
      .sort((a, b) => (a.order ?? 0) - (b.order ?? 0))
      .map((t) => ({
        key: moduleTabKey(t.key),
        label: t.label,
        icon: t.icon ?? "globe",
      }));
  }, [moduleSlug]);

  /** 顺序不变量：核心四项 → 应用包页签。 */
  const tabs = useMemo<readonly PageTab<AppTabKey>[]>(
    () => [...APP_SECTIONS, ...moduleTabs],
    [moduleTabs],
  );
  const tabKeys = useMemo(() => tabs.map((t) => t.key), [tabs]);

  // 当前分区可能已被移除（模块下线）：渲染期推导兜底，不写 effect 纠偏 ——
  // effect 会先渲染一帧 aria-controls 指向不存在的面板。
  const activeTab: AppTabKey = tabs.some((t) => t.key === tab) ? tab : "overview";

  const markedKeys = useMemo(
    () => (Object.keys(dirty) as AppTabKey[]).filter((k) => dirty[k]),
    [dirty],
  );
  const marked = useMemo(() => new Set<string>(markedKeys), [markedKeys]);

  const setTabDirty = useCallback(
    (k: AppTabKey, d: boolean) => {
      setUi((prev) => {
        const base =
          prev && prev.appId === appId ? prev : { appId, tab: "overview" as AppTabKey, dirty: EMPTY_DIRTY };
        if (base.dirty[k] === d) return base; // 同值不产生新对象
        return { ...base, dirty: { ...base.dirty, [k]: d } };
      });
    },
    [appId],
  );

  const setStatus = useSetAppStatusMutation();
  const update = useUpdateAppMutation();

  const toggleStatus = () => {
    if (!app) return;
    const next = app.status === 1 ? 2 : 1;
    setStatus.mutate(
      { id: app.id, status: next },
      {
        onSuccess: () => toastOk(next === 1 ? "应用已启用" : "应用已停用"),
        onError: (err) => toastApiError(err, "操作失败"),
      },
    );
  };

  const renderPanel = (k: AppTabKey) => {
    if (!app) return null;
    // 应用包页签：key 里带模块页签标识，组件由 registry.gen.ts 提供。
    if (isModuleTab(k)) {
      const key = k.slice(MODULE_TAB_PREFIX.length);
      const tabDef = appModuleOf(app.slug)?.tabs.find((t) => t.key === key);
      if (!tabDef) return null;
      const Component = tabDef.Component;
      return <Component app={app} onDirtyChange={(d) => setTabDirty(k, d)} />;
    }
    switch (k) {
      case "overview":
        return (
          <OverviewTab
            app={app}
            onToggleStatus={toggleStatus}
            onEdit={() => setEditing(true)}
            onOpenKeys={() => onOpenKeys(app)}
            statusBusy={setStatus.isPending}
            onDirtyChange={(d) => setTabDirty("overview", d)}
          />
        );
      case "brand":
        return <BrandTab app={app} onDirtyChange={(d) => setTabDirty("brand", d)} />;
      case "notices":
        return <NoticesTab app={app} />;
      case "ads":
        return <AdsTab app={app} />;
      case "releases":
        return <ReleasesTab app={app} />;
      default:
        // 漏写 case 直接编译失败（未知 key 不会被静默渲染成概览）。
        return assertNever(k);
    }
  };

  const title = app ? app.display_name || app.name : "";

  return (
    <Dialog
      open={app !== null}
      onClose={onClose}
      title={app ? `${title} · 应用管理` : "应用管理"}
      className="app-manage-dialog"
      closeButton
    >
      {app ? (
        <div className="app-manage">
          <aside className="app-manage-rail">
            <div className="app-manage-id">
              <EntityIcon url={app.logo_url} name={title} size="md" />
              <div className="app-manage-id__txt">
                <div className="app-manage-id__name" title={title}>
                  {title}
                </div>
                <div className="app-manage-id__slug mono">{app.slug}</div>
              </div>
            </div>
            <div className="app-manage-meta">
              {app.status === 1 ? <Tag tone="success">启用</Tag> : <Tag tone="gray">停用</Tag>}
              {app.has_module ? <Tag tone="info">{app.module_name || "应用包"}</Tag> : null}
              {app.maintenance_mode ? <Tag tone="warning">维护中</Tag> : null}
            </div>
            <nav className="app-manage-nav" aria-label="应用管理分区">
              {tabs.map((it) => {
                const on = activeTab === it.key;
                return (
                  <button
                    key={it.key}
                    id={`${TAB_ID}-tab-${it.key}`}
                    type="button"
                    className={cn(on && "is-on")}
                    aria-current={on ? "page" : undefined}
                    onClick={() => patch({ tab: it.key })}
                  >
                    <Icon name={it.icon ?? "rows"} size={15} />
                    <span className="app-manage-nav__txt">{it.label}</span>
                    {marked.has(it.key) ? <span className="tab-dot" aria-hidden="true" /> : null}
                  </button>
                );
              })}
            </nav>
          </aside>

          <section className="app-manage-pane">
            {outOfFilter ? (
              <div className="alert-banner info">
                <span>该应用已不符合当前筛选条件，列表不再显示它；此处的数据是最后一次读取的结果。</span>
              </div>
            ) : null}
            {/* key 绑 app.id：换应用时面板栈的「已访问集合」必须一起归零，
                否则会预挂载上一个应用看过、这个应用还没打开过的分区。 */}
            <PageTabPanels
              key={app.id}
              value={activeTab}
              idPrefix={TAB_ID}
              keys={tabKeys}
              // 保活已访问过的分区：品牌九个字段、维护文案都是长表单，
              // 切去看一眼公告再回来内容就没了，用户只会当成 bug 重填一遍。
              keepMounted
            >
              {renderPanel}
            </PageTabPanels>
          </section>
          {/* 编辑弹窗挂在分区之外：切分区不会把正在编辑的表单一起卸载。 */}
          <AppEditDialog
            app={app}
            open={editing}
            onClose={() => setEditing(false)}
            submitting={update.isPending}
            onSubmit={(payload) =>
              update.mutate(
                { id: app.id, payload },
                {
                  onSuccess: () => {
                    setEditing(false);
                    toastOk("应用信息已保存");
                  },
                  onError: (err) => toastApiError(err, "保存失败"),
                },
              )
            }
          />
        </div>
      ) : null}
    </Dialog>
  );
}
