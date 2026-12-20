/** 云项目（管理台「云项目」页签）的线形状。 */

export interface AdminCanvasProject {
  id: string;
  app_id: number;
  user_id: number;
  username: string;
  name: string;
  status: number;
  revision: number;
  storage_bytes: number;
  updated_at: string;
  created_at: string;
}

export interface AdminCanvasProjectList {
  /** 服务端共享分页契约（pagination.Result）：items 而非 list。 */
  items: AdminCanvasProject[];
  total: number;
  page: number;
  page_size: number;
}

export interface AdminCanvasProjectFilters {
  page: number;
  page_size: number;
  q: string;
  status?: number;
}

export interface AdminCanvasProjectStats {
  projects: number;
  disabled: number;
  storage_bytes: number;
}

export interface AdminCanvasProjectDetail {
  project: AdminCanvasProject;
  file_count: number;
}

/** 状态枚举（与服务端 `model.CanvasProjectStatus*` 一致）。 */
export const CANVAS_PROJECT_STATUS = {
  enabled: 1,
  disabled: 2,
} as const;
