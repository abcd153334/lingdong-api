import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { API_BASE_URL } from "@/lib/apiBase";
import { apiClient } from "@/lib/apiClient";
import type { AdminWorkFilters, AdminWorkItem, AdminWorkList } from "./works-types";

const ROOT = ["adminWorks"] as const;

/**
 * 作品媒体的可加载地址。
 *
 * 服务端下发的是 `/api/...` 相对路径，而 `API_BASE_URL` 可能是绝对地址
 * （前后端分域部署）。`<img>/<video>` 不经过 apiClient，必须在这里补基址，
 * 否则会请求到 SPA 静态站，表现为「封面全空、视频全黑」。
 */
export function mediaUrl(path: string): string {
  if (!path) return "";
  if (/^https?:\/\//i.test(path)) return path;
  const base = API_BASE_URL.replace(/\/api$/, "");
  return `${base}${path.startsWith("/") ? path : `/${path}`}`;
}

/** 列表路径（导出供单测覆盖筛选参数拼接）。 */
export function adminWorkListPath(appId: number, filters: AdminWorkFilters): string {
  const search = new URLSearchParams();
  search.set("page", String(filters.page || 1));
  search.set("page_size", String(filters.page_size || 24));
  if (filters.status) search.set("status", filters.status);
  if (filters.q.trim()) search.set("q", filters.q.trim());
  return `/admin/apps/${appId}/works?${search.toString()}`;
}

export function useAdminWorksQuery(appId: number, filters: AdminWorkFilters) {
  return useQuery({
    queryKey: [...ROOT, appId, filters],
    queryFn: () => apiClient.get<AdminWorkList>(adminWorkListPath(appId, filters)),
    enabled: appId > 0,
  });
}

function useInvalidate(appId: number) {
  const qc = useQueryClient();
  return () => qc.invalidateQueries({ queryKey: [...ROOT, appId] });
}

/** 状态流转：approved / rejected / offline（驳回与下架必须带原因）。 */
export function useReviewWorkMutation(appId: number) {
  const invalidate = useInvalidate(appId);
  return useMutation({
    mutationFn: ({ id, status, reason }: { id: string; status: "approved" | "rejected" | "offline"; reason?: string }) =>
      apiClient.patch<{ updated: boolean }>(`/admin/apps/${appId}/works/${id}/status`, { status, reason }),
    onSuccess: () => void invalidate(),
  });
}

export function useDeleteWorkMutation(appId: number) {
  const invalidate = useInvalidate(appId);
  return useMutation({
    mutationFn: (id: string) =>
      apiClient.delete<{ deleted: boolean }>(`/admin/apps/${appId}/works/${id}`),
    onSuccess: () => void invalidate(),
  });
}

export type { AdminWorkItem };
