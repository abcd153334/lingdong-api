import { useMemo, useState } from "react";

import { confirmDialog } from "@/components/common/ConfirmDialog";
import { Dialog } from "@/components/common/Dialog";
import { EmptyState } from "@/components/common/EmptyState";
import { FilterBar, type FilterField } from "@/components/common/FilterBar";
import { Pagination } from "@/components/common/Pagination";
import { Tag } from "@/components/common/StatusTag";
import { Textarea } from "@/components/common/Textarea";
import { toastErr, toastOk } from "@/components/common/Toaster";
import { toastApiError } from "@/lib/apiToast";
import { formatDateTime } from "@/lib/format";
import type { AppTabProps } from "../types";
import {
  useCanvasProjectStatsQuery,
  useCanvasProjectStatusMutation,
  useCanvasProjectsQuery,
  useDeleteCanvasProjectMutation,
} from "./canvas-projects-api";
import { CANVAS_PROJECT_STATUS, type AdminCanvasProject } from "./canvas-projects-types";
import { formatSize } from "./format";
import "./canvas-projects.css";

const PAGE_SIZE = 20;

/**
 * 应用管理「云项目」页签：查看/停用/删除用户创建的云端画布项目。
 *
 * 与「分享作品」的分工：作品是**公开分享**（审核后进灵感广场），
 * 云项目是**用户私有工作区**（只在用户自己的首页出现）。两者共用 app 作用域，
 * 但生命周期与风险完全不同 —— 删除云项目会连带清理长期存储对象，必须二次确认。
 */
export function CanvasProjectsTab({ app }: AppTabProps) {
  const [filters, setFilters] = useState<{ q: string; status: string }>({ q: "", status: "" });
  const [page, setPage] = useState(1);
  const [disableFor, setDisableFor] = useState<AdminCanvasProject | null>(null);
  const [reason, setReason] = useState("");

  const query = useMemo(
    () => ({
      page,
      page_size: PAGE_SIZE,
      q: filters.q,
      status: filters.status ? Number(filters.status) : undefined,
    }),
    [filters, page],
  );

  const list = useCanvasProjectsQuery(app.id, query);
  const stats = useCanvasProjectStatsQuery(app.id);
  const setStatus = useCanvasProjectStatusMutation(app.id);
  const remove = useDeleteCanvasProjectMutation(app.id);

  const items = list.data?.items ?? [];
  const total = list.data?.total ?? 0;

  async function enable(item: AdminCanvasProject) {
    try {
      await setStatus.mutateAsync({ id: item.id, status: CANVAS_PROJECT_STATUS.enabled });
      toastOk("已恢复");
    } catch (error) {
      toastApiError(error, "操作失败");
    }
  }

  async function submitDisable() {
    if (!disableFor) return;
    if (!reason.trim()) {
      toastErr("请填写停用原因");
      return;
    }
    try {
      await setStatus.mutateAsync({
        id: disableFor.id,
        status: CANVAS_PROJECT_STATUS.disabled,
        reason: reason.trim(),
      });
      toastOk("已停用（数据保留，可恢复）");
      setDisableFor(null);
      setReason("");
    } catch (error) {
      toastApiError(error, "停用失败");
    }
  }

  async function removeProject(item: AdminCanvasProject) {
    const ok = await confirmDialog({
      title: "删除云项目",
      body: `删除后「${item.name}」的工作区文件、媒体素材与项目记录都会被移除，不可恢复。`,
      okText: "删除",
      okVariant: "danger",
    });
    if (!ok) return;
    try {
      await remove.mutateAsync(item.id);
      // 删掉本页最后一条时回到上一页，避免停在不存在的空页。
      if (items.length === 1 && page > 1) setPage(page - 1);
      toastOk("已删除");
    } catch (error) {
      toastApiError(error, "删除失败");
    }
  }

  const fields: FilterField[] = [
    { id: "q", t: "search", label: "搜索", placeholder: "项目名称" },
    {
      id: "status",
      t: "select",
      label: "状态",
      allLabel: "全部状态",
      items: [
        [String(CANVAS_PROJECT_STATUS.enabled), "启用"],
        [String(CANVAS_PROJECT_STATUS.disabled), "已停用"],
      ] as [string, string][],
    },
    { id: "refresh", t: "btn", label: "刷新", icon: "refresh" },
  ];

  return (
    <div className="tab-panel">
      <FilterBar
        fields={fields}
        value={filters}
        onChange={(id, value) => {
          setPage(1);
          setFilters((prev) => ({ ...prev, [id]: value }));
        }}
        onReset={() => {
          setFilters({ q: "", status: "" });
          setPage(1);
        }}
        onAction={(id) => {
          if (id === "refresh") {
            void list.refetch();
            void stats.refetch();
          }
        }}
      />

      <div className="cp-toolbar">
        <div className="cp-stat">
          <span>
            项目 <b className="mono">{stats.data?.projects ?? total}</b>
          </span>
          <span>
            停用 <b className="mono">{stats.data?.disabled ?? 0}</b>
          </span>
          <span>
            媒体占用 <b className="mono">{formatSize(stats.data?.storage_bytes ?? 0)}</b>
          </span>
        </div>
      </div>

      {list.isPending ? (
        <EmptyState variant="loading" title="加载中…" />
      ) : list.isError ? (
        <EmptyState variant="error" title="云项目列表加载失败" desc="请稍后重试" />
      ) : items.length === 0 ? (
        <EmptyState
          title={filters.q || filters.status ? "没有符合条件的项目" : "还没有云项目"}
          desc="用户在网页版或桌面端创建画布后，会出现在这里。"
        />
      ) : (
        <>
          <div className="table-wrap">
            <div className="cp-row cp-row--head">
              <span>项目</span>
              <span>所有者</span>
              <span>状态</span>
              <span>媒体占用</span>
              <span>更新时间</span>
              <span />
            </div>
            {items.map((item) => (
              <div className="cp-row" key={item.id} data-testid="canvas-project-row">
                <span className="cp-row__name" title={item.name}>
                  {item.name}
                </span>
                <span>{item.username || `#${item.user_id}`}</span>
                <span>
                  <Tag tone={item.status === CANVAS_PROJECT_STATUS.disabled ? "gray" : "success"}>
                    {item.status === CANVAS_PROJECT_STATUS.disabled ? "已停用" : "启用"}
                  </Tag>
                </span>
                <span className="mono">{formatSize(item.storage_bytes)}</span>
                <span className="mono">{formatDateTime(item.updated_at)}</span>
                <span className="cp-row__actions">
                  {item.status === CANVAS_PROJECT_STATUS.disabled ? (
                    <button type="button" onClick={() => void enable(item)}>
                      恢复
                    </button>
                  ) : (
                    <button
                      type="button"
                      onClick={() => {
                        setReason("");
                        setDisableFor(item);
                      }}
                    >
                      停用
                    </button>
                  )}
                  <button type="button" className="danger" onClick={() => void removeProject(item)}>
                    删除
                  </button>
                </span>
              </div>
            ))}
          </div>
          <Pagination total={total} page={page} pageSize={PAGE_SIZE} onPageChange={setPage} />
        </>
      )}

      <Dialog
        open={Boolean(disableFor)}
        onClose={() => setDisableFor(null)}
        title="停用云项目"
        size="md"
        actions={[
          { label: "取消", onClick: () => setDisableFor(null) },
          { label: "停用", variant: "danger", onClick: () => void submitDisable() },
        ]}
      >
        <p style={{ marginBottom: 8 }}>
          停用后「{disableFor?.name ?? ""}」将无法打开、同步或生成，数据保留，可随时恢复。
        </p>
        <Textarea
          value={reason}
          onChange={(event) => setReason(event.target.value)}
          placeholder="停用原因（必填，写入审计）"
          rows={3}
        />
      </Dialog>
    </div>
  );
}
