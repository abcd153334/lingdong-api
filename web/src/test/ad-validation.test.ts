import { describe, expect, it } from "vitest";
import { hasError, validAdInternalPath, validateAd, type AdForm } from "@/pages/admin/apps/validation";

function form(overrides: Partial<AdForm> = {}): AdForm {
  return {
    slot: "home_top_banner",
    title: "顶部活动",
    imageIcon: "upload:1",
    imageUrl: "/api/icons/u/1",
    imageWidth: 1920,
    imageHeight: 240,
    linkType: "external",
    linkUrl: "https://example.com/a",
    openMode: "new",
    platforms: "all",
    sortOrder: "0",
    enabled: true,
    ...overrides,
  };
}

describe("validateAd", () => {
  it("合法配置通过", () => {
    expect(hasError(validateAd(form()))).toBe(false);
    expect(hasError(validateAd(form({ linkType: "internal", linkUrl: "/home?focus=create" })))).toBe(false);
    expect(hasError(validateAd(form({ linkType: "none", linkUrl: "" })))).toBe(false);
  });

  it("拒绝空标题/空图片/空平台/非法外链/非法内链/非法排序/极端比例", () => {
    expect(validateAd(form({ title: " " })).title).toBeTruthy();
    expect(validateAd(form({ imageIcon: "" })).imageIcon).toBeTruthy();
    expect(validateAd(form({ platforms: "" })).platforms).toBeTruthy();
    expect(validateAd(form({ linkUrl: "javascript:alert(1)" })).linkUrl).toBeTruthy();
    expect(validateAd(form({ linkUrl: "https://u:p@example.com/a" })).linkUrl).toBeTruthy();
    expect(validateAd(form({ linkUrl: "example.com/a" })).linkUrl).toBeTruthy();
    expect(validateAd(form({ linkType: "internal", linkUrl: "/canvas" })).linkUrl).toBeTruthy();
    expect(validateAd(form({ sortOrder: "-1" })).sortOrder).toBeTruthy();
    expect(validateAd(form({ sortOrder: "1.5" })).sortOrder).toBeTruthy();
    expect(validateAd(form({ imageWidth: 300, imageHeight: 1200 })).imageIcon).toBeTruthy();
  });

  it("内链白名单校验", () => {
    expect(validAdInternalPath("/home")).toBe(true);
    expect(validAdInternalPath("/inspiration?q=1")).toBe(true);
    expect(validAdInternalPath("/media-library")).toBe(true);
    expect(validAdInternalPath("/canvas")).toBe(false);
    expect(validAdInternalPath("//evil.com/home")).toBe(false);
    expect(validAdInternalPath("/home#x")).toBe(false);
  });
});
