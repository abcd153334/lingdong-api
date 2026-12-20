import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { apiClient, upload } from "@/lib/apiClient";

const ROOT = ["adminLocalModels"] as const;

/** 已安装记录（平台级，不含权重字节）。 */
export interface AdminLocalModelRecord {
  model_id: string;
  version: string;
  enabled: boolean;
  volume_path?: string;
  installed_at: string;
}

/** 当前平台可安装的目录投影（服务端内嵌目录，与安装接口同一判据）。 */
export interface AdminLocalModelCatalogItem {
  id: string;
  name: string;
  displayName: string;
  version: string;
  fileName: string;
  size: number;
  sources: { id: string; label: string }[];
  requires: string[];
  internal: boolean;
}

/** 安装进度（服务端进程内状态，随列表响应下发；后端重启后条目消失即回到未安装）。 */
export interface AdminLocalModelInstall {
  modelId: string;
  /** 本次任务的依赖闭包（含主模型）。 */
  modelIds: string[];
  /** 当前正在下载的资产 id（可能是依赖）。 */
  current?: string;
  phase: "downloading" | "verifying" | "failed";
  received: number;
  total: number;
  sourceId?: string;
  error?: string;
}

export interface AdminLocalModelList {
  models: AdminLocalModelRecord[];
  catalog: AdminLocalModelCatalogItem[];
  installs: AdminLocalModelInstall[];
  quota: { concurrency: number; job_seconds: number; daily_minutes: number };
}

export function useLocalModelsQuery(appId: number) {
  return useQuery({
    queryKey: [...ROOT, appId],
    queryFn: () => apiClient.get<AdminLocalModelList>(`/admin/apps/${appId}/local-models`),
    enabled: appId > 0,
    // 只在有进行中的安装时轮询进度（失败条目不触发轮询；后台标签页不刷）。
    refetchInterval: (query) =>
      query.state.data?.installs?.some((item) => item.phase !== "failed") ? 1000 : false,
  });
}

function useInvalidate(appId: number) {
  const qc = useQueryClient();
  return () => qc.invalidateQueries({ queryKey: [...ROOT, appId] });
}

/** 安装端点路径（`sourceId` 由 apiClient 的 query 承载：空串自动忽略，等于自动换源）。 */
export function installLocalModelPath(appId: number, modelId: string): string {
  return `/admin/apps/${appId}/local-models/${encodeURIComponent(modelId)}/install`;
}

/** 从目录白名单源下载安装（异步：立即返回，进度看列表响应的 `installs`）。 */
export function useInstallLocalModelMutation(appId: number) {
  const invalidate = useInvalidate(appId);
  return useMutation({
    mutationFn: ({ modelId, sourceId }: { modelId: string; sourceId?: string }) =>
      apiClient.post<{ ok: boolean; started: boolean }>(
        installLocalModelPath(appId, modelId),
        undefined,
        { query: { sourceId } },
      ),
    onSuccess: () => void invalidate(),
  });
}

/** 本地上传权重文件（内网或下载源不可达时用）：服务端按目录校验 size + sha256。 */
export function useUploadLocalModelMutation(appId: number) {
  const invalidate = useInvalidate(appId);
  return useMutation({
    mutationFn: ({ modelId, file }: { modelId: string; file: File }) => {
      const form = new FormData();
      form.append("file", file, file.name);
      return upload<{ ok: boolean }>(
        `/admin/apps/${appId}/local-models/${encodeURIComponent(modelId)}/upload`,
        form,
      );
    },
    onSuccess: () => void invalidate(),
  });
}

export function useUninstallLocalModelMutation(appId: number) {
  const invalidate = useInvalidate(appId);
  return useMutation({
    mutationFn: (modelId: string) =>
      apiClient.delete<{ ok: boolean }>(
        `/admin/apps/${appId}/local-models/${encodeURIComponent(modelId)}`,
      ),
    onSuccess: () => void invalidate(),
  });
}

export function useSetLocalModelEnabledMutation(appId: number) {
  const invalidate = useInvalidate(appId);
  return useMutation({
    mutationFn: ({ modelId, enabled }: { modelId: string; enabled: boolean }) =>
      apiClient.patch<{ ok: boolean; enabled: boolean }>(
        `/admin/apps/${appId}/local-models/${encodeURIComponent(modelId)}`,
        { enabled },
      ),
    onSuccess: () => void invalidate(),
  });
}
