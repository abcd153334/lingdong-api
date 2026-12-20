import { describe, expect, it } from "vitest";

import { contentPackageListPath } from "./plugins-api";

const base = { kind: "", status: "", q: "", page: 1, page_size: 24 };

describe("contentPackageListPath", () => {
  it("无筛选时仍带分页参数", () => {
    expect(contentPackageListPath(7, base)).toBe(
      "/admin/apps/7/content-packages?page=1&page_size=24",
    );
  });

  it("按类型/状态/关键词拼接查询参数", () => {
    expect(
      contentPackageListPath(7, { ...base, kind: "skill", status: "2", q: "canvas", page: 2 }),
    ).toBe("/admin/apps/7/content-packages?page=2&page_size=24&kind=skill&status=2&q=canvas");
  });

  it("空白关键词不落参数", () => {
    expect(contentPackageListPath(7, { ...base, status: "1", q: "   " })).toBe(
      "/admin/apps/7/content-packages?page=1&page_size=24&status=1",
    );
  });
});
