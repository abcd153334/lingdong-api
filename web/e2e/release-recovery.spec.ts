import { expect, test, type Page } from "@playwright/test";

import { envelope, seedAuth } from "./helpers";

/**
 * 更新弹窗的恢复路径与文案契约。
 *
 * 守四件事（都是历史事故的界面出口）：
 * 1. manual_required 不再给"重试"主按钮——机器可能停在新旧之间，重试会再切一遍；
 * 2. ready 必须能"丢弃暂存"，否则一个下载包占住唯一更新位直到 7 天 TTL；
 * 3. build_timeout 与 build_failed 文案分开（超时可重试，编译错误要看日志）；
 * 4. unchecked 表达"正在自动检查"，不暗示需要用户手动点。
 */

const base = {
  current: { version: "v2.9.6", node: "e2e", mode: "full" },
  agent: { online: true, host: "e2e", version: "2", build_version: "v2.9.6" },
  manifest: {
    configured: true,
    url: "https://example.com/release.json",
    error_kind: "",
    checked_at: new Date().toISOString(),
    update_available: false,
    comparable: true,
  },
  update: { can_update: false, blocked_reason: "", active_job: null, last_job: null },
  running_tasks: 0,
};

const job = (over: Record<string, unknown> = {}) => ({
  id: 7,
  target_tag: "v2.9.6",
  status: "failed",
  step: "failed",
  progress: 100,
  message: "",
  attempt: 1,
  requested_at: "",
  finished_at: new Date().toISOString(),
  ...over,
});

/** 打开页面并把更新弹窗点开；payload 同时用于 GET 与自动检查的 POST。 */
async function openRelease(page: Page, payload: unknown) {
  await seedAuth(page, { role: 0 });
  await page.route("**/api/admin/system/release**", (route) =>
    route.fulfill({ json: envelope(payload) }),
  );
  await page.goto("/admin/dashboard");
  await page.locator(".a-side .a-side-ver").click();
  await expect(page.getByRole("dialog")).toBeVisible();
}

test("manual_required：没有重试主按钮，只给重新读取状态", async ({ page }) => {
  await openRelease(page, {
    ...base,
    phase: "manual_required",
    update: {
      ...base.update,
      last_job: job({ status: "manual_required", failure_code: "interrupted_during_switch" }),
    },
  });

  await expect(page.getByRole("dialog")).toContainText("需要人工处理");
  await expect(page.getByRole("dialog").getByRole("button", { name: "重新读取状态" })).toBeVisible();
  await expect(page.getByRole("dialog").getByRole("button", { name: "重试" })).toHaveCount(0);
});

test("ready：提供丢弃暂存，解除唯一更新位", async ({ page }) => {
  await openRelease(page, {
    ...base,
    phase: "ready",
    staged: { tag: "v2.9.6", stale: false, job_id: 7 },
    update: {
      ...base.update,
      active_job: job({ status: "staged", step: "staged" }),
    },
  });

  await expect(page.getByRole("button", { name: "重启并更新" })).toBeVisible();
  await expect(page.getByRole("button", { name: "丢弃暂存" })).toBeVisible();
});

test("build_timeout：文案区分超时与编译失败", async ({ page }) => {
  await openRelease(page, {
    ...base,
    phase: "failed",
    update: {
      ...base.update,
      last_job: job({ failure_code: "build_timeout" }),
    },
  });

  await expect(page.getByRole("dialog")).toContainText(/构建超时/);
});

test("unchecked：文案表达正在自动检查，不要求手动点", async ({ page }) => {
  await openRelease(page, {
    ...base,
    phase: "unchecked",
    manifest: { ...base.manifest, checked_at: undefined },
  });

  await expect(page.getByRole("dialog")).toContainText(/正在自动检查更新/);
});
