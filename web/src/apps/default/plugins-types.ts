/** 应用管理「插件」页签的应用内类型，避免外溢到系统 types。 */

export type ContentPackageKind = "skill" | "agent" | "node" | "tool";
export type ContentPackagePlatform = "all" | "win32" | "darwin" | "linux";
export type ContentPackageVersionStatus = 1 | 2 | 3;
export type ContentPackageGroupStatus = "published" | "draft" | "withdrawn";

export type ContentPackageDependencyKind = "builtin" | "user" | "bundled";

export interface ContentPackageDetectedDependency {
  slug: string;
  kind: ContentPackageDependencyKind;
}

/** 上传后由服务端根清单回填的检测结果。 */
export interface ContentPackageDetected {
  kind: ContentPackageKind;
  slug: string;
  version: string;
  display_name: string;
  description: string;
  author: string;
  /** 智能体包的技能依赖（内置 / 外部 / 随包携带）；其他类型为空。 */
  dependencies?: ContentPackageDetectedDependency[];
}

export interface ContentPackageVersion {
  id: string;
  version: string;
  platform: ContentPackagePlatform;
  size: number;
  sha256: string;
  file_name: string;
  status: ContentPackageVersionStatus;
  published_at?: string;
  created_at: string;
  download_url: string;
}

/** 组（插件）视图：状态、最新版本、版本数均由服务端派生。 */
export interface ContentPackageGroup {
  key: string;
  kind: ContentPackageKind;
  slug: string;
  display_name: string;
  description: string;
  author: string;
  icon_url: string;
  status: ContentPackageGroupStatus;
  latest_version: string;
  version_count: number;
  size: number;
  created_at: string;
  updated_at: string;
  versions: ContentPackageVersion[];
}

export interface ContentPackageList {
  page: number;
  page_size: number;
  total: number;
  groups: ContentPackageGroup[];
}

export interface ContentPackageFilters {
  kind: string;
  status: string;
  q: string;
  page: number;
  page_size: number;
}

/** `?usage=package` 上传响应。 */
export interface ContentPackageAsset {
  asset: string;
  media_id: string;
  url: string;
  mime: string;
  size: number;
  sha256: string;
  file_name: string;
  detected: ContentPackageDetected;
}

/** `?usage=icon` 上传响应。 */
export interface ContentIconAsset {
  asset: string;
  media_id: string;
  url: string;
  mime: string;
  size: number;
}

export interface ContentPackageVersionPayload {
  asset_id: string;
  platform: ContentPackagePlatform;
  /** 入库版本：默认取包内清单，skill/agent 可由管理端覆写。 */
  version: string;
  icon_media_id?: string;
  publish: boolean;
}

export interface ContentPackageUpdatePayload {
  display_name?: string;
  description?: string;
  author?: string;
  icon_media_id?: string;
}
