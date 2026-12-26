import { useMemo, useRef, useState } from "react";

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
import {
  AD_PLATFORM_LABEL,
  DEFAULT_AD_SLOT,
  adLinkSummary,
  adSlotFilterOptions,
  adSlotLabel,
} from "../ad-meta";
import { AdEditorDrawer } from "./AdEditorDrawer";
import { AdTrashDrawer } from "./AdTrashDrawer";

const SLOT_FILTER_OPTIONS = adSlotFilterOptions();

/** 编辑会话：关闭时保留上一会话内容用于滑出动画，再次打开时 session 递增并重建表单。 */
interface AdEditorState {
  open: boolean;
  session: number;
  row: AdminAppAd | null;
  defaultSlot: AdminHomeAdSlot;
}

const CLOSED_EDITOR: AdEditorState = {
  open: false,
  session: 0,
  row: null,
  defaultSlot: DEFAULT_AD_SLOT,
};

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
  const [editor, setEditor] = useState<AdEditorState>(CLOSED_EDITOR);
  const [trashOpen, setTrashOpen] = useState(false);
  const sessionSeq = useRef(0);

  const items = list.data?.items ?? [];
  const total = list.data?.total ?? 0;

  /** 打开一个全新的编辑会话：新建默认继承当前广告位筛选，避免默认值把卡片位带偏。 */
  const openEditor = (row: AdminAppAd | null) => {
    sessionSeq.current += 1;
    setEditor({
      open: true,
      session: sessionSeq.current,
      row,
      defaultSlot: row?.slot ?? (slotFilter || DEFAULT_AD_SLOT),
    });
  };

  const closeEditor = () => {
    setEditor((prev) => (prev.open ? { ...prev, open: false } : prev));
  };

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
      body: `「${a.title}」将不再展示，可在回收站恢复。`,
      okText: "删除",
      okVariant: "danger",
    });
    if (!ok) return;
    try {
      await remove.mutateAsync({ id: app.id, aid: a.id });
      if (items.length === 1 && page > 1) setPage(page - 1);
      toastOk("已移入回收站");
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
            items={SLOT_FILTER_OPTIONS}
          />
          <button type="button" className="btn btn-text btn-sm" onClick={() => setTrashOpen(true)}>
            回收站
          </button>
          <button type="button" className="btn btn-primary btn-sm" onClick={() => openEditor(null)}>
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
                  {adLinkSummary(a)} · 排序 {a.sort_order}
                </div>
              </div>
              <Tag tone="info">{adSlotLabel(a.slot)}</Tag>
              <Tag tone="gray">{AD_PLATFORM_LABEL[a.platforms]}</Tag>
              <SwitchRow
                label=""
                ariaLabel={`启用广告：${a.title}`}
                checked={a.enabled}
                disabled={setStatus.isPending}
                onChange={(v) => void toggle(a, v)}
              />
              <button type="button" className="btn btn-sm btn-text" onClick={() => openEditor(a)}>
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
        open={editor.open}
        session={editor.session}
        row={editor.row}
        defaultSlot={editor.defaultSlot}
        onClose={closeEditor}
        onCreated={() => setPage(1)}
      />
      <AdTrashDrawer appId={app.id} open={trashOpen} onClose={() => setTrashOpen(false)} />
    </div>
  );
}
