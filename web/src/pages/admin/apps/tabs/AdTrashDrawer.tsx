import { useState } from "react";

import { EmptyState } from "@/components/common/EmptyState";
import { Drawer } from "@/components/common/Drawer";
import { Pagination } from "@/components/common/Pagination";
import { Tag } from "@/components/common/StatusTag";
import { toastOk } from "@/components/common/Toaster";
import { toastApiError } from "@/lib/apiToast";
import { useAdminAppAdTrashQuery, useRestoreAppAdMutation } from "@/lib/api";
import { DEFAULT_PAGE_SIZE } from "@/lib/apiClient";
import type { AdminAppAd } from "@/types";
import { AD_PLATFORM_LABEL, adLinkSummary, adSlotLabel } from "../ad-meta";

function deletedAtLabel(raw?: string): string {
  if (!raw) return "";
  const d = new Date(raw);
  if (Number.isNaN(d.getTime())) return raw;
  return d.toLocaleString("zh-CN", { hour12: false });
}

/** 广告回收站：展示已软删的广告，支持恢复到正常列表。 */
export function AdTrashDrawer({
  appId,
  open,
  onClose,
}: {
  appId: number;
  open: boolean;
  onClose: () => void;
}) {
  const [page, setPage] = useState(1);
  const list = useAdminAppAdTrashQuery(appId, { page, page_size: DEFAULT_PAGE_SIZE }, open);
  const restore = useRestoreAppAdMutation();
  const items = list.data?.items ?? [];
  const total = list.data?.total ?? 0;

  const restoreAd = async (a: AdminAppAd) => {
    try {
      await restore.mutateAsync({ id: appId, aid: a.id });
      if (items.length === 1 && page > 1) setPage(page - 1);
      toastOk("广告已恢复");
    } catch (e) {
      toastApiError(e, "恢复失败");
    }
  };

  return (
    <Drawer open={open} onClose={onClose} portal title="广告回收站">
      <div className="tab-panel">
        <p className="small muted">删除的广告会保留在这里，恢复后按原状态重新生效。</p>
        {list.isPending ? (
          <EmptyState variant="loading" title="加载中…" />
        ) : list.isError ? (
          <EmptyState variant="error" title="回收站加载失败" desc="请稍后重试" />
        ) : items.length === 0 ? (
          <EmptyState title="回收站为空" desc="删除广告后会出现在这里" />
        ) : (
          <div className="app-list">
            {items.map((a) => (
              <div className="app-list-row" key={a.id}>
                {a.image_url ? <img src={a.image_url} alt="" className="ad-thumb" /> : null}
                <div className="main">
                  <div className="title">{a.title}</div>
                  <div className="small muted">
                    {adLinkSummary(a)} · 删除于 {deletedAtLabel(a.deleted_at)}
                  </div>
                </div>
                <Tag tone="info">{adSlotLabel(a.slot)}</Tag>
                <Tag tone="gray">{AD_PLATFORM_LABEL[a.platforms]}</Tag>
                <button
                  type="button"
                  className="btn btn-sm btn-primary"
                  disabled={restore.isPending}
                  onClick={() => void restoreAd(a)}
                >
                  恢复
                </button>
              </div>
            ))}
          </div>
        )}
        {total > DEFAULT_PAGE_SIZE ? (
          <Pagination total={total} page={page} pageSize={DEFAULT_PAGE_SIZE} onPageChange={setPage} />
        ) : null}
      </div>
    </Drawer>
  );
}