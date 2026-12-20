/**
 * 插件页签的共享常量与规则（唯一前端来源）。
 *
 * 版本规则以后端 `resolvePluginVersion` 为权威，这里只做镜像校验；
 * 列表页与新建/编辑弹窗都必须从这里取，禁止各写一份。
 */
import { ApiError } from "@/lib/apiClient";
import type { TagTone } from "@/components/common/StatusTag";
import type {
  ContentPackageGroup,
  ContentPackageKind,
  ContentPackagePlatform,
  ContentPackageVersionStatus,
} from "./plugins-types";

export const KIND_LABEL: Record<ContentPackageKind, string> = {
  skill: "技能",
  agent: "智能体",
  node: "节点",
  tool: "工具",
};

export const PLATFORM_LABEL: Record<ContentPackagePlatform, string> = {
  all: "全部",
  win32: "Windows",
  darwin: "macOS",
  linux: "Linux",
};

export const GROUP_STATUS_META: Record<ContentPackageGroup["status"], [TagTone, string]> = {
  published: ["success", "已发布"],
  draft: ["warning", "草稿"],
  withdrawn: ["gray", "已撤回"],
};

export const VERSION_STATUS_META: Record<ContentPackageVersionStatus, [TagTone, string]> = {
  1: ["warning", "草稿"],
  2: ["success", "已发布"],
  3: ["gray", "已撤回"],
};

/** 与后端 pluginVersionRE 对齐的版本号形状（服务端仍是唯一权威）。 */
export const PLUGIN_VERSION_RE = /^\d+\.\d+\.\d+$/;
export const PLUGIN_VERSION_MAX = 32;

/** 组内是否已有同版本（含草稿与已撤回，唯一键覆盖全部状态）。 */
export function versionConflict(group: ContentPackageGroup, version: string): boolean {
  return group.versions.some((item) => item.version === version);
}

/** 读取后端校验错误里的字段名（管理端插件接口的 data.field）。 */
export function apiFieldOf(error: unknown): string {
  if (!(error instanceof ApiError)) return "";
  const data = error.data;
  if (!data || typeof data !== "object") return "";
  const field = (data as { field?: unknown }).field;
  return typeof field === "string" ? field : "";
}

/** 上传/请求错误的可读文案（后端原话优先）。 */
export function errorText(error: unknown, fallback: string): string {
  return error instanceof Error && error.message ? error.message : fallback;
}
