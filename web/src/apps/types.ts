import type { ComponentType } from "react";

import type { IconName } from "@/components/common/Icon";
import type { AdminAppItem } from "@/types";

/** 应用包贡献给应用管理弹窗的页签 props。 */
export interface AppTabProps {
  app: AdminAppItem;
  /** 长表单页签把「有未保存修改」上报给弹窗，用于页签圆点。 */
  onDirtyChange?: (dirty: boolean) => void;
}

export interface AppTabContribution {
  key: string;
  label: string;
  order?: number;
  /** 左分区导航图标；缺省时弹窗回落 `globe`。 */
  icon?: IconName;
  Component: ComponentType<AppTabProps>;
}

export interface AppModuleContribution {
  slug: string;
  name: string;
  tabs: AppTabContribution[];
}
