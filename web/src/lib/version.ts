/**
 * 构建期版本与"整页刷新"的唯一判据。
 *
 * 旧实现用**客户端时间戳**和任务的 `finished_at` 比大小（`PAGE_LOADED_AT`），
 * 于是两端时钟一偏、或首次刷新因为容器正在重启而失败，就会反复判定"刚更新完"，
 * 表现为"更新完自动刷新、再次打开弹窗又刷新"。这里改成**版本比对**：
 * 页面知道自己是由哪一版构建的，只有"服务端跑的版本 ≠ 页面版本"才需要换 JS，
 * 并且每个版本只换一次（sessionStorage 落盘）。
 */

/** 构建期注入（vite define）。本地 `pnpm dev` 没有它，落回 "dev"。 */
export const APP_VERSION: string =
  typeof __APP_VERSION__ === "string" && __APP_VERSION__ ? __APP_VERSION__ : "dev";

const PREFIX = "ld:reloaded:";

/**
 * 是否需要为这次版本变化刷新页面，并在返回 true 时**记下已经刷过**。
 *
 * 为什么把"判断"和"记一笔"放在一起：调用方是 effect，React 18 的严格模式会跑两次；
 * 拆成两个函数很容易只调前者。这里用"认领"语义保证一个版本最多刷一次。
 *
 * - `pageVer === "dev"`（本地开发）永不自动刷新：前后端本来就各自启动；
 * - 版本相同 → 不刷（这就是"重开弹窗不再刷新"的根因修复）；
 * - 已经为该版本刷过一次 → 不刷（防止刷新失败后无限循环）。
 */
/** 整页刷新的唯一调用点（集中在此，便于测试替换，避免组件各自直接调 location.reload）。 */
export function reloadPage(): void {
  window.location.reload();
}

export function claimReload(
  pageVer: string,
  serverVer: string,
  storage: Pick<Storage, "getItem" | "setItem"> = sessionStorage,
): boolean {
  if (!pageVer || pageVer === "dev" || !serverVer) return false;
  if (pageVer === serverVer) return false;
  const key = `${PREFIX}${serverVer}`;
  try {
    if (storage.getItem(key)) return false;
    storage.setItem(key, "1");
  } catch {
    // 隐私模式/存储被禁用：宁可这一次不自动刷，也不要把页面卡在刷新循环里。
    return false;
  }
  return true;
}
