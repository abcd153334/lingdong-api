import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { apiClient, upload } from "@/lib/apiClient";
import type {
  ContentIconAsset,
  ContentPackageAsset,
  ContentPackageFilters,
  ContentPackageGroup,
  ContentPackageList,
  ContentPackageUpdatePayload,
  ContentPackageVersionPayload,
} from "./plugins-types";

const ROOT = ["adminContentPlugins"] as const;

/** 组列表路径（导出供单测覆盖筛选参数拼接）。 */
export function contentPackageListPath(appId: number, filters: ContentPackageFilters): string {
  const search = new URLSearchParams();
  search.set("page", String(filters.page || 1));
  search.set("page_size", String(filters.page_size || 24));
  if (filters.kind) search.set("kind", filters.kind);
  if (filters.status) search.set("status", filters.status);
  if (filters.q.trim()) search.set("q", filters.q.trim());
  return `/admin/apps/${appId}/content-packages?${search.toString()}`;
}

/** 管理端插件组列表（应用内查询，不进系统 lib/api）。 */
export function useAdminContentPluginsQuery(
  appId: number,
  filters: ContentPackageFilters,
  enabled = true,
) {
  return useQuery({
    queryKey: [...ROOT, appId, filters],
    queryFn: () => apiClient.get<ContentPackageList>(contentPackageListPath(appId, filters)),
    enabled: enabled && appId > 0,
  });
}

function useInvalidate(appId: number) {
  const qc = useQueryClient();
  return () => qc.invalidateQueries({ queryKey: [...ROOT, appId] });
}

/** 上传 zip 包体（usage=package），返回 media 与检测结果。 */
export function useUploadContentPackageMutation() {
  return useMutation({
    mutationFn: ({ appId, file }: { appId: number; file: File }) => {
      const form = new FormData();
      form.append("file", file);
      return upload<ContentPackageAsset>(`/admin/apps/${appId}/content-assets?usage=package`, form);
    },
  });
}

/** 上传插件图标（usage=icon，仅图片，≤2MB）。 */
export function useUploadContentIconMutation() {
  return useMutation({
    mutationFn: ({ appId, file }: { appId: number; file: File }) => {
      const form = new FormData();
      form.append("file", file);
      return upload<ContentIconAsset>(`/admin/apps/${appId}/content-assets?usage=icon`, form);
    },
  });
}

export function useCreateContentPackageMutation(appId: number) {
  const invalidate = useInvalidate(appId);
  return useMutation({
    mutationFn: (payload: ContentPackageVersionPayload) =>
      apiClient.post<ContentPackageGroup>(`/admin/apps/${appId}/content-packages`, payload),
    onSuccess: () => void invalidate(),
  });
}

export function useCreateContentPackageVersionMutation(appId: number) {
  const invalidate = useInvalidate(appId);
  return useMutation({
    mutationFn: ({ kind, slug, payload }: { kind: string; slug: string; payload: ContentPackageVersionPayload }) =>
      apiClient.post<ContentPackageGroup>(
        `/admin/apps/${appId}/content-packages/groups/${kind}/${slug}/versions`,
        payload,
      ),
    onSuccess: () => void invalidate(),
  });
}

export function useUpdateContentPackageMutation(appId: number) {
  const invalidate = useInvalidate(appId);
  return useMutation({
    mutationFn: ({
      kind,
      slug,
      payload,
    }: {
      kind: string;
      slug: string;
      payload: ContentPackageUpdatePayload;
    }) =>
      apiClient.put<ContentPackageGroup>(
        `/admin/apps/${appId}/content-packages/groups/${kind}/${slug}`,
        payload,
      ),
    onSuccess: () => void invalidate(),
  });
}

export function useContentPackageStatusMutation(appId: number) {
  const invalidate = useInvalidate(appId);
  return useMutation({
    mutationFn: ({ id, status }: { id: string; status: 2 | 3 }) =>
      apiClient.patch<ContentPackageGroup>(
        `/admin/apps/${appId}/content-packages/versions/${id}/status`,
        { status },
      ),
    onSuccess: () => void invalidate(),
  });
}

export function useDeleteContentPackageMutation(appId: number) {
  const invalidate = useInvalidate(appId);
  return useMutation({
    mutationFn: ({ kind, slug }: { kind: string; slug: string }) =>
      apiClient.delete<{ deleted: boolean; version_count: number }>(
        `/admin/apps/${appId}/content-packages/groups/${kind}/${slug}`,
      ),
    onSuccess: () => void invalidate(),
  });
}

export function useDeleteContentPackageVersionMutation(appId: number) {
  const invalidate = useInvalidate(appId);
  return useMutation({
    mutationFn: (id: string) =>
      apiClient.delete<{ deleted: boolean }>(`/admin/apps/${appId}/content-packages/versions/${id}`),
    onSuccess: () => void invalidate(),
  });
}
