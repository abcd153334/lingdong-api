import type { AppModuleContribution } from "../types";
import { OperationsTab } from "./OperationsTab";
import { SiteTab } from "./SiteTab";

const defaultApp: AppModuleContribution = {
  slug: "default",
  name: "默认应用",
  tabs: [
    { key: "site", label: "官网", order: 20, icon: "globe", Component: SiteTab },
    { key: "operations", label: "运营", order: 30, icon: "sliders", Component: OperationsTab },
  ],
};

export default defaultApp;
