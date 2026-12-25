import { useMemo, useState } from "react";

import { confirmDialog } from "@/components/common/ConfirmDialog";
import { EmptyState } from "@/components/common/EmptyState";
import { Pagination } from "@/components/common/Pagination";
import { Select } from "@/components/common/Select";
import { SwitchRow } from "@/components/common/SwitchRow";
import { Tag } from "@/components/common/StatusTag";
import { toastOk } from "@/components/common/Toaster";
import { toastApiError } from "@/lib/apiToast";
import {
  useAdminAppAdsQuery,
  useDeleteAppAdMutation,
  useSetAppAdStatusMutation,
} from "@/lib/api";
import { DEFAULT_PAGE_SIZE } from "@/lib/apiClient";
import type { AdminAppAd, AdminAppItem, AdminHomeAdSlot } from "@/types";
import { AdEditorDrawer } from "./AdEditorDrawer";

const SLOT_TEXT: Record<AdminHomeAdSlot, string> = {
  home_top_banner: "顶部通栏",
  home_create_cards: "新建项目卡片",
};

const PLATFORM_TEXT: Record<AdminAppAd["platforms"], string> = {
  all: "全部平台",
  web: "网页端",
  desktop: "桌面端",
};

const LINK_TEXT: Record<AdminAppAd["link_type"], string> = {
  none: "不跳转",
  external: "外链",
  internal: "站内",
};

function linkSummary(a: AdminAppAd): string {
  if (a.link_type === "none") return "不跳转";
  const mode = a.open_mode === "same" ? "当前窗口" : "新窗口";
  return `${LINK_TEXT[a.link_type]} · ${a.link_url} · ${mode}`;
}

/** 应用首页广告管理。 */
export function AdsTab({ app }: { app: AdminAppItem }) {
  const [page, setPage] = useState(1);
  const [slotFilter, setSlotFilter] = useState<AdminHomeAdSlot | "">("");
  const params = useMemo(
    () => ({ page, page_size: DEFAULT_PAGE_SIZE, ...(slotFilter ? { slot: slotFilter } : {}) }),
    [page, slotFilter],
  );
  const list = useAdminAppAdsQuery(app.id, params);
  const setStatus = useSetAppAdStatusMutation();
  const remove = useDeleteAppAdMutation();
  const [editor, setEditor] = useState<{ row: AdminAppAd | null } | null>(null);

  const items = list.data?.items ?? [];
  const total = list.data?.total ?? 0;

  const toggle = async (a: AdminAppAd, enabled: boolean) => {
    try {
      await setStatus.mutateAsync({ id: app.id, aid: a.id, enabled });
      toastOk(enabled ? "广告已启用" : "广告已停用");
    } catch (e) {
      toastApiError(e, "操作失败");
    }
  };

  const askDelete = async (a: AdminAppAd) => {
    const ok = await confirmDialog({
      title: "删除该广告？",
      body: `「${a.title}」将被删除，终端将立即不再展示它。`,
      okText: "删除",
      okVariant: "danger",
    });
    if (!ok) return;
    try {
      await remove.mutateAsync({ id: app.id, aid: a.id });
      if (items.length === 1 && page > 1) setPage(page - 1);
      toastOk("广告已删除");
    } catch (e) {
      toastApiError(e, "删除失败");
    }
  };

  return (
    <div className="tab-panel">
      <div className="app-tab-head">
        <span className="small muted">未配置或停用时不渲染首页广告位；按平台筛选展示。</span>
        <div className="ad-filter-row">
          <Select
            aria-label="按广告位筛选"
            value={slotFilter}
            onChange={(e) => {
              setSlotFilter(e.target.value as AdminHomeAdSlot | "");
              setPage(1);
            }}
            items={[
              ["", "全部广告位"],
              ["home_top_banner", "顶部通栏"],
              ["home_create_cards", "新建项目卡片"],
            ]}
          />
          <button type="button" className="btn btn-primary btn-sm" onClick={() => setEditor({ row: null })}>
            新建广告
          </button>
        </div>
      </div>

      {list.isPending ? (
        <EmptyState variant="loading" title="加载中…" />
      ) : list.isError ? (
        <EmptyState variant="error" title="广告加载失败" desc="请稍后重试" />
      ) : items.length === 0 ? (
        <EmptyState title="还没有广告" desc="新建广告后，双端首页可按配置展示，未配置时保持原样" />
      ) : (
        <div className="app-list">
          {items.map((a) => (
            <div className="app-list-row" key={a.id}>
              {a.image_url ? (
                <img src={a.image_url} alt="" className="ad-thumb" />
              ) : null}
              <div className="main">
                <div className="title">{a.title}</div>
                <div className="small muted">
                  {linkSummary(a)} · 排序 {a.sort_order}
                </div>
              </div>
              <Tag tone="info">{SLOT_TEXT[a.slot]}</Tag>
              <Tag tone="gray">{PLATFORM_TEXT[a.platforms]}</Tag>
              <SwitchRow
                label=""
                ariaLabel={`启用广告：${a.title}`}
                checked={a.enabled}
                disabled={setStatus.isPending}
                onChange={(v) => void toggle(a, v)}
              />
              <button type="button" className="btn btn-sm btn-text" onClick={() => setEditor({ row: a })}>
                编辑
              </button>
              <button
                type="button"
                className="btn btn-sm btn-ghost-danger"
                disabled={remove.isPending}
                onClick={() => void askDelete(a)}
              >
                删除
              </button>
            </div>
          ))}
        </div>
      )}

      {total > 0 ? (
        <Pagination total={total} page={page} pageSize={DEFAULT_PAGE_SIZE} onPageChange={setPage} />
      ) : null}

      <AdEditorDrawer
        appId={app.id}
        open={editor !== null}
        row={editor?.row ?? null}
        onClose={() => setEditor(null)}
        onCreated={() => setPage(1)}
      />
    </div>
  );
}
