/** 应用管理「分享作品」页签的线格式（与后端 works 视图一致，snake_case）。 */

export type WorkStatus = "draft" | "pending" | "approved" | "rejected" | "offline";

export interface AdminWorkItem {
  id: string;
  title: string;
  category_id: string;
  category_name: string;
  author_name: string;
  status: WorkStatus;
  reject_reason?: string;
  /** 管理端预览地址（`/api/admin/...`，需管理员会话 Cookie）；无封面时为空串 */
  cover_path: string;
  /** 管理端预览地址（`/api/admin/...`，需管理员会话 Cookie） */
  video_path: string;
  description: string;
  project_name: string;
  project_size_bytes: number;
  schema_version: number;
  clone_count: number;
  created_at: string;
  submitted_at?: string | null;
  published_at?: string | null;
}

export interface AdminWorkList {
  page: number;
  page_size: number;
  total: number;
  list: AdminWorkItem[];
}

export interface AdminWorkFilters {
  status: string;
  q: string;
  page: number;
  page_size: number;
}
