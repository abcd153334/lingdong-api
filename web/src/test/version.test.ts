import { describe, expect, it } from "vitest";

import { claimReload } from "@/lib/version";

/**
 * 刷新守卫。
 *
 * 旧实现用 `Date.now()` 与任务 `finished_at` 比大小，两端时钟一偏就会
 * "更新完刷一次、重开弹窗又刷一次"。这里的判据只有版本，且每版只认领一次。
 */

function fakeStorage() {
  const m = new Map<string, string>();
  return {
    getItem: (k: string) => m.get(k) ?? null,
    setItem: (k: string, v: string) => void m.set(k, v),
    size: () => m.size,
  };
}

describe("claimReload", () => {
  it("版本相同不刷新（这就是「重开弹窗不再刷新」）", () => {
    const s = fakeStorage();
    expect(claimReload("v2.3.11", "v2.3.11", s)).toBe(false);
  });

  it("本地开发版本（dev）永不自动刷新", () => {
    const s = fakeStorage();
    expect(claimReload("dev", "v2.3.12", s)).toBe(false);
    expect(s.size()).toBe(0);
  });

  it("版本变化时刷新一次，第二次不再刷", () => {
    const s = fakeStorage();
    expect(claimReload("v2.3.11", "v2.3.12", s)).toBe(true);
    expect(claimReload("v2.3.11", "v2.3.12", s)).toBe(false);
  });

  it("同一页面连续跳到两个新版本，各刷一次", () => {
    const s = fakeStorage();
    expect(claimReload("v2.3.11", "v2.3.12", s)).toBe(true);
    expect(claimReload("v2.3.11", "v2.3.13", s)).toBe(true);
  });

  it("存储不可用时宁可这次不刷，也不进入刷新循环", () => {
    const broken = {
      getItem: () => {
        throw new Error("blocked");
      },
      setItem: () => {
        throw new Error("blocked");
      },
    };
    expect(claimReload("v2.3.11", "v2.3.12", broken)).toBe(false);
  });
});
