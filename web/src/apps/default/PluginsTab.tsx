import { useEffect, useMemo, useState } from "react";

import { EmptyState } from "@/components/common/EmptyState";
import { EntityIcon } from "@/components/common/EntityIcon";
import { FilterBar, type FilterField } from "@/components/common/FilterBar";
import { Pagination } from "@/components/common/Pagination";
import { RowActions, type RowAction } from "@/components/common/RowActions";
import { Tag } from "@/components/common/StatusTag";
import { confirmDialog } from "@/components/common/ConfirmDialog";
import { toastErr, toastOk } from "@/components/common/Toaster";
import { copyText } from "@/lib/clipboard";
import { toastApiError } from "@/lib/apiToast";
import { formatDateTime } from "@/lib/format";
import type { AppTabProps } from "../types";
import {
  useAdminContentPluginsQuery,
  useContentPackageStatusMutation,
  useDeleteContentPackageMutation,
} from "./plugins-api";
import type {
  ContentPackageGroup,
  ContentPackageKind,
  ContentPackageVersion,
} from "./plugins-types";
import { GROUP_STATUS_META, KIND_LABEL } from "./plugins-meta";
import { PluginEditDialog, PluginUploadDialog } from "./PluginDialogs";
import { formatSize } from "./format";

const PAGE_SIZE = 24;

function latestVersionOf(
  group: ContentPackageGroup,
  predicate: (version: ContentPackageVersion) => boolean,
): ContentPackageVersion | undefined {
  return group.versions.find(predicate);
}

/** 应用管理「插件」页签：插件广场发布管理（组卡片 + 版本）。 */
export function PluginsTab({ app }: AppTabProps) {
  const [filters, setFilters] = useState({ kind: "", status: "", q: "" });
  const [page, setPage] = useState(1);
  const queryFilters = useMemo(
    () => ({ ...filters, page, page_size: PAGE_SIZE }),
    [filters, page],
  );
  const list = useAdminContentPluginsQuery(app.id, queryFilters);
  const statusMutation = useContentPackageStatusMutation(app.id);
  const remove = useDeleteContentPackageMutation(app.id);

  const [uploadOpen, setUploadOpen] = useState(false);
  const [editKey, setEditKey] = useState<string | null>(null);
  const [frozenEdit, setFrozenEdit] = useState<ContentPackageGroup | null>(null);

  const groups = list.data?.groups ?? [];
  const total = list.data?.total ?? 0;

  // 弹窗持有 key，当前行由列表数据派生：发布/撤回/删除版本后列表刷新，
  // 弹窗里的版本历史与状态必须跟着更新，而不是停留在打开时的快照。
  const liveEdit = editKey ? groups.find((group) => group.key === editKey) ?? null : null;
  useEffect(() => {
    if (liveEdit) setFrozenEdit(liveEdit);
  }, [liveEdit]);
  const editGroup = liveEdit ?? frozenEdit;

  function openEdit(group: ContentPackageGroup) {
    setFrozenEdit(group);
    setEditKey(group.key);
  }

  function closeEdit() {
    setEditKey(null);
    setFrozenEdit(null);
  }

  async function publishVersion(group: ContentPackageGroup, version: ContentPackageVersion) {
    try {
      await statusMutation.mutateAsync({ id: version.id, status: 2 });
      toastOk(`已发布「${group.display_name} v${version.version}」`);
    } catch (error) {
      toastApiError(error, "发布失败");
    }
  }

  async function withdrawVersion(group: ContentPackageGroup, version: ContentPackageVersion) {
    const ok = await confirmDialog({
      title: "撤回版本",
      body: `撤回后目录不再提供「${group.display_name} v${version.version}」，已安装的客户端不受影响。`,
      okText: "撤回",
      okVariant: "danger",
    });
    if (!ok) return;
    try {
      await statusMutation.mutateAsync({ id: version.id, status: 3 });
      toastOk("已撤回");
    } catch (error) {
      toastApiError(error, "撤回失败");
    }
  }

  async function removeGroup(group: ContentPackageGroup) {
    const ok = await confirmDialog({
      title: "删除插件",
      body: `删除「${group.display_name}」及其全部 ${group.version_count} 个版本？目录将不再提供，已安装的客户端不受影响。`,
      okText: "删除",
      okVariant: "danger",
    });
    if (!ok) return;
    try {
      await remove.mutateAsync({ kind: group.kind, slug: group.slug });
      if (groups.length === 1 && page > 1) setPage(page - 1);
      toastOk("插件已删除");
    } catch (error) {
      toastApiError(error, "删除失败");
    }
  }

  /** 只允许复制已发布版本的下载地址：草稿/撤回版本的地址不应散出去。 */
  async function copyLink(group: ContentPackageGroup) {
    const version = latestVersionOf(group, (item) => item.status === 2);
    if (!version) {
      toastErr("该插件还没有已发布版本");
      return;
    }
    const ok = await copyText(version.download_url);
    if (ok) toastOk("下载地址已复制");
    else toastErr("复制失败，请手动复制");
  }

  /** 卡片动作：图标按钮，最多 4 个（RowActions 上限）。 */
  function actionsOf(group: ContentPackageGroup): RowAction[] {
    const draft = latestVersionOf(group, (version) => version.status === 1);
    const published = latestVersionOf(group, (version) => version.status === 2);
    const actions: (RowAction | null)[] = [
      { icon: "edit", label: "编辑", onClick: () => openEdit(group) },
      draft
        ? {
            icon: "upload",
            label: "发布草稿",
            busy: statusMutation.isPending,
            onClick: () => void publishVersion(group, draft),
          }
        : published
          ? {
              icon: "undo",
              label: "撤回版本",
              busy: statusMutation.isPending,
              onClick: () => void withdrawVersion(group, published),
            }
          : null,
      {
        icon: "copy",
        label: "复制地址",
        hidden: !published,
        onClick: () => void copyLink(group),
      },
      {
        icon: "trash",
        label: "删除插件",
        tone: "danger",
        busy: remove.isPending,
        onClick: () => void removeGroup(group),
      },
    ];
    return actions.filter((action): action is RowAction => Boolean(action));
  }

  const fields: FilterField[] = [
    { id: "q", t: "search", label: "搜索", placeholder: "标识或名称" },
    {
      id: "kind",
      t: "select",
      label: "类型",
      allLabel: "全部类型",
      items: (Object.keys(KIND_LABEL) as ContentPackageKind[]).map(
        (kind) => [kind, KIND_LABEL[kind]] as [string, string],
      ),
    },
    {
      id: "status",
      t: "select",
      label: "状态",
      allLabel: "全部状态",
      items: [
        ["1", "草稿"],
        ["2", "已发布"],
        ["3", "已撤回"],
      ] as [string, string][],
    },
    { id: "refresh", t: "btn", label: "刷新", icon: "refresh" },
    { id: "upload", t: "btn", label: "上传插件", icon: "plus", variant: "primary" },
  ];

  return (
    <div className="tab-panel app-plugins">
      <FilterBar
        fields={fields}
        value={filters}
        onChange={(id, value) => {
          setPage(1);
          setFilters((prev) => ({ ...prev, [id]: value }));
        }}
        onReset={() => {
          setFilters({ kind: "", status: "", q: "" });
          setPage(1);
        }}
        onAction={(id) => {
          if (id === "upload") setUploadOpen(true);
          if (id === "refresh") void list.refetch();
        }}
      />

      {list.isPending ? (
        <EmptyState variant="loading" title="加载中…" />
      ) : list.isError ? (
        <EmptyState variant="error" title="插件列表加载失败" desc="请稍后重试" />
      ) : groups.length === 0 ? (
        <EmptyState
          title={filters.kind || filters.status || filters.q ? "没有符合条件的插件" : "还没有插件"}
          desc="上传 zip 后自动识别类型、标识与版本；点击弹窗顶部图标设置图标后发布。"
        />
      ) : (
        <>
          <div className="app-grid">
            {groups.map((group) => {
              const [statusTone, statusLabel] = GROUP_STATUS_META[group.status];
              return (
                <div className="app-card" key={group.key} data-testid="plugin-card">
                  <div className="app-card-head">
                    <EntityIcon url={group.icon_url} name={group.display_name} size="md" />
                    <div className="app-card-title">
                      <div className="name">{group.display_name}</div>
                      <div className="mono slug">
                        {group.kind}:{group.slug}
                      </div>
                    </div>
                  </div>

                  <div className="ph-acts">
                    <Tag tone={statusTone}>{statusLabel}</Tag>
                    <Tag tone="info">{KIND_LABEL[group.kind]}</Tag>
                    <Tag tone="gray">{group.version_count} 个版本</Tag>
                  </div>

                  <div className="app-card-desc">{group.description || "暂无描述"}</div>

                  <div className="app-card-metrics">
                    <div>
                      <b className="mono">{group.latest_version ? `v${group.latest_version}` : "—"}</b>
                      <span>最新版本</span>
                    </div>
                    <div>
                      <b>{group.version_count}</b>
                      <span>版本数</span>
                    </div>
                    <div>
                      <b className="mono">{formatSize(group.size)}</b>
                      <span>包体大小</span>
                    </div>
                  </div>

                  <div className="app-card-foot">
                    <span className="meta" title={group.updated_at}>
                      更新于 {formatDateTime(group.updated_at)}
                    </span>
                    <RowActions actions={actionsOf(group)} />
                  </div>
                </div>
              );
            })}
          </div>
          <Pagination total={total} page={page} pageSize={PAGE_SIZE} onPageChange={setPage} />
        </>
      )}

      <PluginUploadDialog appId={app.id} open={uploadOpen} onClose={() => setUploadOpen(false)} />
      {editGroup ? (
        <PluginEditDialog key={editGroup.key} appId={app.id} group={editGroup} onClose={closeEdit} />
      ) : null}
    </div>
  );
}
