import { useQuery } from "@tanstack/react-query";
import { apiClient } from "@/lib/apiClient";
import { queryKeys } from "@/lib/api";
import type { ReleaseInfo, ReleasePhase } from "@/types";

/**
 * 版本更新的**单点轮询**（方案 §4.5）。
 *
 * 侧栏与版本弹窗共用这一个 hook：两者挂的都是同一 queryKey，react-query 会把
 * 观察者去重成一次请求 —— 无论页面里出现多少个消费点，对外只有一条轮询链。
 *
 * 轮询间隔由 phase 驱动（旧的 `useAdminReleaseQuery` 固定 60s，导致弹窗关着时
 * 侧栏最长 60 秒才跟上"下载完成/正在重启"，观感像更新没生效）：
 *   - preparing / applying：2s —— 变化最快，也是用户最焦虑；
 *   - available：30s —— 清单可能被别的管理员处理；
 *   - ready：15s —— 等人点，版本可能已过时（stale）；
 *   - 其余（idle/failed/…）：60s —— 保持现状。
 *
 * 注意：本 hook 不新开请求源，它复用 `queryKeys.adminRelease` 与
 * `useAdminReleaseQuery` 同一份缓存。凡是用本 hook 的地方，就该停用旧的
 * `useAdminReleaseQuery`，否则会出现两条不同间隔的轮询在抢同一个 key。
 */
export function useReleaseWatch() {
  return useQuery({
    queryKey: queryKeys.adminRelease,
    queryFn: () => apiClient.get<ReleaseInfo>("/admin/system/release"),
    staleTime: 0,
    retry: 0,
    refetchInterval: (query) => releasePollInterval(query.state.data?.phase),
    refetchOnWindowFocus: true,
    meta: { silent: true },
  });
}

/** 按 phase 决定下一轮轮询间隔（毫秒）。 */
export function releasePollInterval(phase?: ReleasePhase): number {
  switch (phase) {
    case "preparing":
    case "applying":
      return 2_000;
    case "available":
      return 30_000;
    case "ready":
      return 15_000;
    default:
      return 60_000;
  }
}

/**
 * 当前运行环境是不是"本地开发"执行器（决定文案与刷新方式）。
 *
 * 判据取后端下发的 `agent.executor`（唯一真相），而不是猜 `current.env`：
 * 执行器种类是"谁在宿主机上执行更新"的事实，环境变量只是表象。
 * executor 缺失时退回 `current.env`，兼容尚未写心跳的老版本。
 */
export function isDevExecutor(info: ReleaseInfo | undefined): boolean {
  const executor = info?.agent?.executor;
  if (executor) return executor === "dev";
  return info?.current?.env === "dev" || info?.current?.env === "test";
}
