import { expect, test } from "@playwright/test";
import { envelope, seedAuth } from "./helpers";

/** 管理台路由守卫要求已登录且 role=0 */
const seedAdmin = (page: Parameters<typeof seedAuth>[0]) => seedAuth(page, { role: 0 });

/** 后端刚重启/缓存为空：清单尚未检查。 */
const UNCHECKED = {
  current: { version: "v2.9.4", node: "e2e", mode: "full" },
  phase: "unchecked",
  agent: { online: true, host: "e2e", version: "2" },
  manifest: {
    configured: true,
    url: "https://example.com/release.json",
    error_kind: "",
    update_available: false,
    comparable: true,
  },
  update: { can_update: false, blocked_reason: "unchecked", active_job: null, last_job: null },
  running_tasks: 0,
};

/** 检查完成且发现新版本。 */
const AVAILABLE = {
  ...UNCHECKED,
  phase: "available",
  manifest: {
    ...UNCHECKED.manifest,
    checked_at: new Date().toISOString(),
    latest: {
      version: "v2.9.5",
      tag: "v2.9.5",
      published_at: "2026-12-07",
      notes: "fix",
      commit: "",
      url: "",
    },
    update_available: true,
  },
  update: { can_update: true, blocked_reason: "", active_job: null, last_job: null },
};

/**
 * 刷新即红点：不打开版本更新弹窗。
 *
 * 回归的是「更新发现只挂在弹窗 on-open」这一架构缺陷：
 * - 页面加载 GET 返回 unchecked（后端刚重启/缓存为空）；
 * - useReleaseWatch 必须自动 POST /check；
 * - 检查成功后侧栏红点在同一轮渲染里出现，且弹窗保持关闭。
 */
test("版本红点：刷新管理台即可显示，无需打开更新弹窗", async ({ page }) => {
  await seedAdmin(page);

  // 与真实后端一致：检查成功后，后续 GET 返回同一份新结论。
  let checked = false;
  await page.route("**/api/admin/system/release**", (route) => {
    const req = route.request();
    const u = new URL(req.url());
    if (req.method() === "POST" && u.pathname.endsWith("/check")) {
      checked = true;
      return route.fulfill({ json: envelope(AVAILABLE) });
    }
    return route.fulfill({ json: envelope(checked ? AVAILABLE : UNCHECKED) });
  });

  await page.goto("/admin/dashboard");

  // 不点击版本按钮：红点必须自行出现。
  await expect(page.locator(".a-side .a-side-dot")).toBeVisible();
  await expect(page.locator(".a-side .a-side-ver")).toHaveAttribute("title", /有新版本/);
  // 自动检查不应顺带打开弹窗。
  await expect(page.getByRole("dialog")).toHaveCount(0);
});
