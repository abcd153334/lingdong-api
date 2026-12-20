import type { AppModuleContribution } from "../types";
import { OperationsTab } from "./OperationsTab";
import { PluginsTab } from "./PluginsTab";
import { CanvasProjectsTab } from "./CanvasProjectsTab";
import { LocalModelsTab } from "./LocalModelsTab";
import { WorksTab } from "./WorksTab";

const defaultApp: AppModuleContribution = {
  slug: "default",
  name: "默认应用",
  tabs: [
    { key: "operations", label: "运营", order: 30, icon: "sliders", Component: OperationsTab },
    { key: "plugins", label: "插件", order: 40, icon: "library", Component: PluginsTab },
    { key: "works", label: "分享作品", order: 50, icon: "spark", Component: WorksTab },
    // 云项目：用户私有工作区（与「分享作品」的公开分享区分）。删除会清理长期存储对象，
    // 因此独立页签 + 二次确认，不并入作品管理。
    { key: "projects", label: "云项目", order: 60, icon: "folder", Component: CanvasProjectsTab },
    // 本地模型：平台级权重（安装/上传/卸载/启停），Web 与桌面用户的画布工具共用。
    { key: "local-models", label: "本地模型", order: 70, icon: "layers", Component: LocalModelsTab },
  ],
};

export default defaultApp;
