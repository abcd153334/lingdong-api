import { useEffect, useRef } from "react";
import { useQuery } from "@tanstack/react-query";
import { apiClient } from "@/lib/apiClient";
import { queryKeys, useReleaseCheckMutation } from "@/lib/api";
import { APP_VERSION, claimReload, reloadPage } from "@/lib/version";
import type { ReleaseInfo, ReleasePhase } from "@/types";

/**
 * 版本更新的**单点轮询 + 单点检查**（方案 §4.5）。
 *
 * 侧栏与版本弹窗共用这一个 hook：两者挂的是同一 queryKey，react-query 会把
 * 观察者去重成一次请求 —— 无论页面里出现多少个消费点，对外只有一条轮询链。
 *
 * **更新发现也由本 hook 统一发起**：页面加载拿到 `unchecked` 或清单结论已过期时，
 * 自动触发一次 `POST /admin/system/release/check`（服务端 15s 冷却 + fetchMu 去重）。
 * 这样「刷新页面」本身就是一次发现动作，侧栏红点不再依赖用户点开更新弹窗；
 * 之前的实现只在弹窗打开时检查，导致不点弹窗就永远看不到红点。
 *
 * 轮询间隔由 phase 驱动：
 *   - preparing / applying：2s —— 变化最快，也是用户最焦虑；
 *   - unchecked：2s —— 刚重启/缓存为空，等第一次检查结论落地的窗口；
 *   - available：30s —— 清单可能被别的管理员处理；
 *   - ready：15s —— 等人点，版本可能已过时（stale）；
 *   - 其余（idle/failed/…）：60s —— 保持现状。
 *
 * 注意：本 hook 不新开请求源，它复用 `queryKeys.adminRelease` 与
 * 同一份缓存。凡是用本 hook 的地方，就该停用旧的
 * 旧实现，否则会出现两条不同间隔的轮询在抢同一个 key。
 */
export function useReleaseWatch() {
  const check = useReleaseCheckMutation();
  // 同一实例内的重入闸：服务端还有 15s 冷却，这里只避免一次渲染风暴里连发。
  const staleKicked = useRef(0);
  // 首次挂载时刻：首帧 dataUpdatedAt 恒为 0，若直接拿它算"多久没成功"，
  // 会从第一秒就判定"挂了 3 分钟"并降到 5s，永远走不到 1s 的快速探测。
  const mountedAt = useRef(Date.now());
  const query = useQuery({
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
        // 从"最后一次成功"或"本次挂载"起算，避免首帧 dataUpdatedAt=0 的误判。
        const since = Math.max(dataUpdatedAt || 0, mountedAt.current);
        return Date.now() - since > releaseGiveUpMs ? 5_000 : 1_000;
      }
      return releasePollInterval(query.state.data?.phase);
    },
    refetchOnWindowFocus: true,
    meta: { silent: true },
  });

  // 页面加载/数据到达后的自动检查：只要清单结论缺失或过期，就主动推动一次。
  // 结果会由 useReleaseCheckMutation 写回同一 queryKey，侧栏红点随即更新。
  useEffect(() => {
    const info = query.data;
    if (!info || !info.manifest?.configured) return;
    // 正在下载/重启：已有任务在跑，不再叠加清单检查；显式关闭也不查。
    if (
      info.phase === "off" ||
      info.phase === "preparing" ||
      info.phase === "applying"
    ) {
      return;
    }
    const at = info.manifest.checked_at ? Date.parse(info.manifest.checked_at) : 0;
    if (at && Date.now() - at < releaseStaleMs) return;
    if (Date.now() - staleKicked.current < releaseStaleMs) return;
    staleKicked.current = Date.now();
    check.mutate();
  }, [query.data, check.mutate]);

  // 发版后换 chunk：页面版本 ≠ 服务端版本时整页刷新一次（每版只认领一次）。
  // 放在常驻的 useReleaseWatch 里，而不是只在版本弹窗打开时才检查；
  // dev 执行器（本地 vite dev）不自动刷新，避免打断开发。
  const serverVer = query.data?.current?.version ?? "";
  const devExecutor = isDevExecutor(query.data);
  useEffect(() => {
    if (!serverVer || devExecutor) return;
    if (claimReload(APP_VERSION, serverVer)) reloadPage();
  }, [serverVer, devExecutor]);

  return query;
}

/** 清单结论超过这么久没刷新，就认为需要重新检查（与弹窗原规则一致）。 */
export const releaseStaleMs = 60_000;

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
    // 刚重启/缓存为空：快速等到"第一次检查结论"落地，避免红点等 60s。
    case "unchecked":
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
 * **唯一真相是 manifest.update_available**：available 与 blocked（执行器离线/过旧）
 * 都只回答"清单里有没有比当前更新的版本"，不再依赖 phase 白名单 —— 后者在新增
 * phase 时会静默漏判，正是本 bug 的温床。
 *
 * 只表达"有新版 / 正在更新"。上次的成功或失败属于"结果"，
 * 在弹窗里看，不占用这个入口 —— 否则红点会长期亮着，反而被忽视。
 */
export function releaseAttention(info: ReleaseInfo | undefined): boolean {
  const phase = info?.phase;
  if (!phase) return false;
  // 正在更新：下载中 / 已就绪 / 重启中，用户必须知道。
  if (phase === "preparing" || phase === "ready" || phase === "applying") return true;
  // 有新版：available 与 blocked 都用同一份清单事实表达。
  if (phase === "available" || phase === "blocked") {
    return info?.manifest?.update_available === true;
  }
  // idle / unchecked：缓存没有"有新版"的结论；failed / rolled_back / manual_required：
  // 结果在弹窗里看，不长期占用红点。
  return false;
}
