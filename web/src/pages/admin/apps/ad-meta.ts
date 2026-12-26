/**
 * 应用首页广告的展示元数据唯一来源。
 *
 * 列表标签、筛选下拉、编辑表单下拉都从这里取值：三处各写一份时，
 * 新增/调整广告位最容易出现“列表有、筛选有、新建表单没有”的多真相源问题。
 */
import type {
  AdminAppAd,
  AdminHomeAdLinkType,
  AdminHomeAdPlatform,
  AdminHomeAdSlot,
} from "@/types";

export interface AdSlotMeta {
  value: AdminHomeAdSlot;
  /** 列表标签与筛选下拉文案 */
  label: string;
  /** 编辑表单下拉文案 */
  optionLabel: string;
}

export const AD_SLOT_META: readonly AdSlotMeta[] = [
  { value: "home_top_banner", label: "顶部通栏", optionLabel: "首页顶部通栏" },
  { value: "home_create_cards", label: "新建项目卡片", optionLabel: "新建项目组件底部卡片" },
];

export const DEFAULT_AD_SLOT: AdminHomeAdSlot = "home_top_banner";

export const AD_PLATFORM_LABEL: Record<AdminHomeAdPlatform, string> = {
  all: "全部平台",
  web: "网页端",
  desktop: "桌面端",
};

export const AD_LINK_TYPE_LABEL: Record<AdminHomeAdLinkType, string> = {
  none: "不跳转",
  external: "外链",
  internal: "站内",
};

/** 新建/编辑表单的广告位下拉选项。 */
export function adSlotOptions(): Array<[AdminHomeAdSlot, string]> {
  return AD_SLOT_META.map((s) => [s.value, s.optionLabel]);
}

/** 列表筛选的广告位选项（首项为“全部广告位”）。 */
export function adSlotFilterOptions(): Array<["" | AdminHomeAdSlot, string]> {
  return [
    ["", "全部广告位"],
    ...AD_SLOT_META.map((s) => [s.value, s.label] as [AdminHomeAdSlot, string]),
  ];
}

export function adSlotLabel(slot: AdminHomeAdSlot): string {
  return AD_SLOT_META.find((s) => s.value === slot)?.label ?? slot;
}

/** 广告跳转摘要（列表与回收站共用）。 */
export function adLinkSummary(a: Pick<AdminAppAd, "link_type" | "link_url" | "open_mode">): string {
  if (a.link_type === "none") return "不跳转";
  const mode = a.open_mode === "same" ? "当前窗口" : "新窗口";
  return `${AD_LINK_TYPE_LABEL[a.link_type]} · ${a.link_url} · ${mode}`;
}
