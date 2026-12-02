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
    // 失败时不能沿用"上一轮成功时的 phase"来决定间隔：后端正在重启，正是最需要
    // 快速探测"回没回来"的时刻。这里改用错误态的分支，1s 撞一次；超过 3 分钟
    // 仍失败才降速（避免一个死掉的环境把浏览器打满）。
    refetchInterval: (query) => {
      const { error, dataUpdatedAt } = query.state;
      if (error) {
        return Date.now() - dataUpdatedAt > releaseGiveUpMs ? 5_000 : 1_000;
      }
      return releasePollInterval(query.state.data?.phase);
    },
    refetchOnWindowFocus: true,
    meta: { silent: true },
  });
}

/** 超过这么久还没收到过一次成功响应，就认为"后端没起来"，而不是"还没连上"。 */
export const releaseGiveUpMs = 3 * 60_000;

/**
 * releaseConnOf 把 query 的两个错误/成功时间戳翻成一个可显示、可决策的连接态。
 *
 * 为什么需要它：界面上原来写着"恢复后页面会自动继续"，但那句话后面没有任何
 * 机制 —— 一旦后端没起来（本地更新曾经因为判活误判留下 0 个进程），页面会
 * 永远停在"重启中"，用户既不知道发生了什么，也没有动作可做。
 * 有状态，才配谈"自动继续"。
 */
export type ReleaseConn = "connected" | "reconnecting" | "givingUp";

export function releaseConnOf(error: unknown, dataUpdatedAt: number): ReleaseConn {
  if (!error) return "connected";
  return Date.now() - dataUpdatedAt > releaseGiveUpMs ? "givingUp" : "reconnecting";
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

/**
 * 是否需要在这个入口提示"有更新 / 正在更新"。
 *
 * 侧栏红点与弹窗必须共用这一个判据：两处各写一份白名单，迟早出现
 * "弹窗明确说有更新、侧栏却不亮"（blocked 就是这种：有新版但执行器离线）。
 *
 * 只表达"有新版 / 正在更新"。上次的成功或失败属于"结果"，
 * 在弹窗里看，不占用这个入口 —— 否则红点会长期亮着，反而被忽视。
 */
export function releaseAttention(info: ReleaseInfo | undefined): boolean {
  const phase = info?.phase;
  if (!phase) return false;
  if (phase === "available" || phase === "preparing" || phase === "ready" || phase === "applying") {
    return true;
  }
  // 有新版却被挡住（更新程序离线/过旧）：仍然要让人知道该处理了。
  return phase === "blocked" && info?.manifest?.update_available === true;
}
