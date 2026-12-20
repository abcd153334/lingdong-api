import { useEffect, useMemo, useState } from "react";

import { confirmDialog } from "@/components/common/ConfirmDialog";
import { Dialog, type DialogAction } from "@/components/common/Dialog";
import { EmptyState } from "@/components/common/EmptyState";
import { FilterBar, type FilterField } from "@/components/common/FilterBar";
import { Icon } from "@/components/common/Icon";
import { Pagination } from "@/components/common/Pagination";
import { Tag } from "@/components/common/StatusTag";
import type { TagTone } from "@/components/common/StatusTag";
import { Textarea } from "@/components/common/Textarea";
import { toastErr, toastOk } from "@/components/common/Toaster";
import { toastApiError } from "@/lib/apiToast";
import { formatDateTime } from "@/lib/format";
import type { AppTabProps } from "../types";
import { mediaUrl, useAdminWorksQuery, useDeleteWorkMutation, useReviewWorkMutation } from "./works-api";
import type { AdminWorkItem, WorkStatus } from "./works-types";
import { formatSize } from "./format";

const PAGE_SIZE = 24;

const STATUS_META: Record<WorkStatus, [TagTone, string]> = {
  draft: ["gray", "草稿"],
  pending: ["warning", "待审核"],
  approved: ["success", "已通过"],
  rejected: ["danger", "已驳回"],
  offline: ["gray", "已下架"],
};

/** 封面兜底：加载失败或没有封面资产时给统一的占位块，避免破图。 */
function WorkCover({ src, alt }: { src: string; alt: string }) {
  const [failed, setFailed] = useState(false);
  useEffect(() => setFailed(false), [src]);
  if (!src || failed) {
    return (
      <div className="work-cover-fallback">
        <Icon name="image" size={22} />
        <span>无封面</span>
      </div>
    );
  }
  return (
    <img src={src} alt={alt} loading="lazy" decoding="async" onError={() => setFailed(true)} />
  );
}

/** 应用管理「分享作品」页签：审核、下架与硬删除。 */
export function WorksTab({ app }: AppTabProps) {
  const [filters, setFilters] = useState({ status: "", q: "" });
  const [page, setPage] = useState(1);
  const [detail, setDetail] = useState<AdminWorkItem | null>(null);
  const [videoFailed, setVideoFailed] = useState(false);
  const [reasonFor, setReasonFor] = useState<{ item: AdminWorkItem; status: "rejected" | "offline" } | null>(null);
  const [reason, setReason] = useState("");

  const query = useMemo(
    () => ({ ...filters, page, page_size: PAGE_SIZE }),
    [filters, page],
  );
  const list = useAdminWorksQuery(app.id, query);
  const review = useReviewWorkMutation(app.id);
  const remove = useDeleteWorkMutation(app.id);

  const items = list.data?.list ?? [];
  const total = list.data?.total ?? 0;

  // 换作品必须重置播放失败态，否则上一件作品的错误会「粘」到下一件。
  useEffect(() => setVideoFailed(false), [detail?.id]);

  async function reviewTo(item: AdminWorkItem, status: "approved" | "rejected" | "offline", why?: string) {
    try {
      await review.mutateAsync({ id: item.id, status, reason: why });
      toastOk(status === "approved" ? "已通过审核" : status === "rejected" ? "已驳回" : "已下架");
      setDetail(null);
    } catch (error) {
      toastApiError(error, "操作失败");
    }
  }

  /** 通过可直接执行；驳回/下架先收集原因（原因必填）。 */
  function startReview(item: AdminWorkItem, status: "approved" | "rejected" | "offline") {
    if (status === "approved") {
      void reviewTo(item, status);
      return;
    }
    setReason("");
    setReasonFor({ item, status });
  }

  async function submitReason() {
    if (!reasonFor) return;
    if (!reason.trim()) {
      toastErr("请填写原因");
      return;
    }
    await reviewTo(reasonFor.item, reasonFor.status, reason.trim());
    setReasonFor(null);
  }

  async function removeWork(item: AdminWorkItem) {
    const ok = await confirmDialog({
      title: "删除作品",
      body: `删除后「${item.title}」的封面、视频与项目包都会从存储中移除，不可恢复。`,
      okText: "删除",
      okVariant: "danger",
    });
    if (!ok) return;
    try {
      await remove.mutateAsync(item.id);
      toastOk("已删除");
      setDetail(null);
    } catch (error) {
      toastApiError(error, "删除失败");
    }
  }

  const fields: FilterField[] = [
    { id: "q", t: "search", label: "搜索", placeholder: "作品标题" },
    {
      id: "status",
      t: "select",
      label: "状态",
      allLabel: "全部状态",
      items: [
        ["pending", "待审核"],
        ["approved", "已通过"],
        ["rejected", "已驳回"],
        ["offline", "已下架"],
      ] as [string, string][],
    },
    { id: "refresh", t: "btn", label: "刷新", icon: "refresh" },
  ];

  /** 卡片与详情共用的状态流转动作（图标 + 文案）。 */
  function reviewActions(item: AdminWorkItem): DialogAction[] {
    return [
      ...(item.status === "pending"
        ? [
            { label: "驳回", icon: "close" as const, onClick: () => startReview(item, "rejected") },
            { label: "通过", icon: "check" as const, variant: "primary" as const, onClick: () => void reviewTo(item, "approved") },
          ]
        : []),
      ...(item.status === "approved"
        ? [{ label: "下架", icon: "power" as const, onClick: () => startReview(item, "offline") }]
        : []),
      ...(item.status !== "approved"
        ? [{ label: "删除", icon: "trash" as const, variant: "danger" as const, onClick: () => void removeWork(item) }]
        : []),
    ];
  }

  return (
    <div className="tab-panel app-works">
      <FilterBar
        fields={fields}
        value={filters}
        onChange={(id, value) => {
          setPage(1);
          setFilters((prev) => ({ ...prev, [id]: value }));
        }}
        onReset={() => {
          setFilters({ status: "", q: "" });
          setPage(1);
        }}
        onAction={(id) => {
          if (id === "refresh") void list.refetch();
        }}
      />

      {list.isPending ? (
        <EmptyState variant="loading" title="加载中…" />
      ) : list.isError ? (
        <EmptyState variant="error" title="作品列表加载失败" desc="请稍后重试" />
      ) : items.length === 0 ? (
        <EmptyState
          title={filters.status || filters.q ? "没有符合条件的作品" : "还没有用户分享作品"}
          desc="桌面端在画布左上角点击分享并提交审核后，会出现在这里。"
        />
      ) : (
        <>
          <div className="works-grid">
            {items.map((item) => {
              const [tone, label] = STATUS_META[item.status];
              return (
                <article className="work-card" key={item.id} data-testid="work-card">
                  <button
                    type="button"
                    className="work-card__cover"
                    aria-label={`查看「${item.title}」详情`}
                    onClick={() => setDetail(item)}
                  >
                    <WorkCover src={mediaUrl(item.cover_path)} alt={item.title} />
                    <span className="work-card__status">
                      <Tag tone={tone}>{label}</Tag>
                    </span>
                    <span className="work-card__cat">
                      <Tag tone="info">{item.category_name}</Tag>
                    </span>
                    <span className="work-card__hover" aria-hidden="true">
                      <Icon name="eye" size={18} />
                      查看详情
                    </span>
                  </button>

                  <div className="work-card__body">
                    <div className="work-card__title" title={item.title}>
                      {item.title}
                    </div>
                    <div className="work-card__sub">
                      <span className="work-card__byline" title={item.author_name}>
                        <Icon name="user" size={12} />
                        {item.author_name}
                      </span>
                      <span
                        className="work-card__byline"
                        title={formatDateTime(item.submitted_at || item.created_at)}
                      >
                        <Icon name="clock" size={12} />
                        {formatDateTime(item.submitted_at || item.created_at)}
                      </span>
                    </div>
                    <p className="work-card__desc">{item.description || "暂无描述"}</p>
                  </div>

                  <div className="work-card__acts">
                    {/* 底栏左侧：项目包 / 被拉取 / 版本，纯图标 + 数值 */}
                    <span className="work-card__facts">
                      <span className="work-card__fact" title={`项目包 ${formatSize(item.project_size_bytes)}`}>
                        <Icon name="package" size={13} />
                        {formatSize(item.project_size_bytes)}
                      </span>
                      <span className="work-card__fact" title={`被拉取 ${item.clone_count} 次`}>
                        <Icon name="download" size={13} />
                        {item.clone_count}
                      </span>
                      <span className="work-card__fact" title={`项目版本 v${item.schema_version}`}>
                        <Icon name="layers" size={13} />v{item.schema_version}
                      </span>
                    </span>
                    <button
                      type="button"
                      className="icon-btn"
                      title="详情"
                      aria-label={`打开「${item.title}」详情`}
                      onClick={() => setDetail(item)}
                    >
                      <Icon name="eye" size={16} />
                    </button>
                    {item.status === "pending" ? (
                      <>
                        <button
                          type="button"
                          className="icon-btn"
                          title="通过"
                          aria-label={`通过「${item.title}」`}
                          onClick={() => void reviewTo(item, "approved")}
                        >
                          <Icon name="check" size={16} />
                        </button>
                        <button
                          type="button"
                          className="icon-btn"
                          title="驳回"
                          aria-label={`驳回「${item.title}」`}
                          onClick={() => startReview(item, "rejected")}
                        >
                          <Icon name="close" size={16} />
                        </button>
                      </>
                    ) : null}
                    {item.status === "approved" ? (
                      <button
                        type="button"
                        className="icon-btn"
                        title="下架"
                        aria-label={`下架「${item.title}」`}
                        onClick={() => startReview(item, "offline")}
                      >
                        <Icon name="power" size={16} />
                      </button>
                    ) : null}
                    {item.status === "rejected" || item.status === "offline" || item.status === "draft" ? (
                      <button
                        type="button"
                        className="icon-btn icon-btn--danger"
                        title="删除"
                        aria-label={`删除「${item.title}」`}
                        onClick={() => void removeWork(item)}
                      >
                        <Icon name="trash" size={16} />
                      </button>
                    ) : null}
                  </div>
                </article>
              );
            })}
          </div>
          <Pagination total={total} page={page} pageSize={PAGE_SIZE} onPageChange={setPage} />
        </>
      )}

      <Dialog
        open={Boolean(detail)}
        onClose={() => setDetail(null)}
        title={detail ? `作品详情 · ${detail.title}` : "作品详情"}
        size="xl"
        closeButton
        actions={[
          ...(detail ? reviewActions(detail) : []),
          { label: "关闭", onClick: () => setDetail(null) },
        ]}
      >
        {detail ? (
          <div className="work-detail" data-testid="work-detail">
            <div className="work-detail__preview">
              {videoFailed ? (
                <div className="work-detail__fallback">
                  <WorkCover src={mediaUrl(detail.cover_path)} alt={detail.title} />
                  <span>视频加载失败，已显示封面</span>
                </div>
              ) : (
                <video
                  key={detail.id}
                  src={mediaUrl(detail.video_path)}
                  poster={mediaUrl(detail.cover_path)}
                  controls
                  playsInline
                  preload="metadata"
                  data-testid="work-video"
                  onError={() => setVideoFailed(true)}
                />
              )}
            </div>

            <aside className="work-detail__info">
              <div className="work-detail__tags">
                <Tag tone={STATUS_META[detail.status][0]}>{STATUS_META[detail.status][1]}</Tag>
                <Tag tone="info">{detail.category_name}</Tag>
                <Tag tone="gray">画布项目</Tag>
              </div>

              <div className="work-detail__title" title={detail.title}>
                {detail.title}
              </div>
              <div className="work-detail__byline">
                <span title={detail.author_name}>
                  <Icon name="user" size={13} />
                  {detail.author_name}
                </span>
                <span title={formatDateTime(detail.submitted_at || detail.created_at)}>
                  <Icon name="clock" size={13} />
                  {formatDateTime(detail.submitted_at || detail.created_at)}
                </span>
              </div>

              {detail.description ? <p className="work-detail__desc">{detail.description}</p> : null}

              {/* 图标代替文字标签：数值形状自解释（大小/次数/版本/时间），也不再挤占右栏宽度 */}
              <div className="work-detail__stats">
                <div title="项目包大小">
                  <span>
                    <Icon name="package" size={13} />
                  </span>
                  <b>{formatSize(detail.project_size_bytes)}</b>
                </div>
                <div title="被拉取次数">
                  <span>
                    <Icon name="download" size={13} />
                  </span>
                  <b>{detail.clone_count}</b>
                </div>
                <div title="项目版本">
                  <span>
                    <Icon name="layers" size={13} />
                  </span>
                  <b>v{detail.schema_version}</b>
                </div>
                <div title="发布时间">
                  <span>
                    <Icon name="clock" size={13} />
                  </span>
                  <b>{detail.published_at ? formatDateTime(detail.published_at) : "未发布"}</b>
                </div>
              </div>

              <div className="work-detail__meta">
                <div>
                  <span>
                    <Icon name="folder" size={13} />
                    项目名
                  </span>
                  <b title={detail.project_name}>{detail.project_name}</b>
                </div>
                <div>
                  <span>
                    <Icon name="hash" size={13} />
                    作品 ID
                  </span>
                  <b className="mono">{detail.id}</b>
                </div>
              </div>

              {detail.reject_reason ? (
                <p className="work-detail__reason">原因：{detail.reject_reason}</p>
              ) : null}
            </aside>
          </div>
        ) : null}
      </Dialog>

      <Dialog
        open={Boolean(reasonFor)}
        onClose={() => setReasonFor(null)}
        title={reasonFor?.status === "rejected" ? "驳回作品" : "下架作品"}
        size="lg"
        actions={[
          { label: "取消", onClick: () => setReasonFor(null) },
          { label: "确认", variant: "primary", onClick: () => void submitReason() },
        ]}
      >
        <div className="work-reason">
          <div className="work-reason__hint">原因会回显给作者（「我的分享」列表）。</div>
          <Textarea
            value={reason}
            onChange={(event) => setReason(event.target.value)}
            placeholder="请填写原因（必填）"
            rows={4}
            maxLength={500}
          />
        </div>
      </Dialog>
    </div>
  );
}
