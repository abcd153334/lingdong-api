import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { apiClient } from "@/lib/apiClient";
import type {
  AdminCanvasProjectDetail,
  AdminCanvasProjectFilters,
  AdminCanvasProjectList,
  AdminCanvasProjectStats,
} from "./canvas-projects-types";

const ROOT = ["adminCanvasProjects"] as const;

/** 列表路径（导出供单测覆盖筛选参数拼接）。 */
export function canvasProjectListPath(appId: number, filters: AdminCanvasProjectFilters): string {
  const search = new URLSearchParams();
  search.set("page", String(filters.page || 1));
  search.set("page_size", String(filters.page_size || 20));
  if (filters.q.trim()) search.set("q", filters.q.trim());
  if (filters.status) search.set("status", String(filters.status));
  return `/admin/apps/${appId}/projects?${search.toString()}`;
}

export function useCanvasProjectsQuery(appId: number, filters: AdminCanvasProjectFilters) {
  return useQuery({
    queryKey: [...ROOT, appId, filters],
    queryFn: () => apiClient.get<AdminCanvasProjectList>(canvasProjectListPath(appId, filters)),
    enabled: appId > 0,
  });
}

export function useCanvasProjectStatsQuery(appId: number) {
  return useQuery({
    queryKey: [...ROOT, appId, "stats"],
    queryFn: () => apiClient.get<AdminCanvasProjectStats>(`/admin/apps/${appId}/projects/stats`),
    enabled: appId > 0,
  });
}

export function useCanvasProjectDetailQuery(appId: number, projectId: string | null) {
  return useQuery({
    queryKey: [...ROOT, appId, "detail", projectId],
    queryFn: () =>
      apiClient.get<AdminCanvasProjectDetail>(`/admin/apps/${appId}/projects/${projectId}`),
    enabled: appId > 0 && Boolean(projectId),
  });
}

function useInvalidate(appId: number) {
  const qc = useQueryClient();
  return () => qc.invalidateQueries({ queryKey: [...ROOT, appId] });
}

/** 停用/恢复：停用必须带原因（服务端强制），恢复不需要。 */
export function useCanvasProjectStatusMutation(appId: number) {
  const invalidate = useInvalidate(appId);
  return useMutation({
    mutationFn: ({ id, status, reason }: { id: string; status: number; reason?: string }) =>
      apiClient.patch<{ ok: boolean; status: number }>(
        `/admin/apps/${appId}/projects/${id}/status`,
        { status, reason },
      ),
    onSuccess: () => void invalidate(),
  });
}

export function useDeleteCanvasProjectMutation(appId: number) {
  const invalidate = useInvalidate(appId);
  return useMutation({
    mutationFn: (id: string) =>
      apiClient.delete<{ ok: boolean }>(`/admin/apps/${appId}/projects/${id}`),
    onSuccess: () => void invalidate(),
  });
}
