import type { ChannelUpstreamModel } from "@/types";

/** 导入行状态（纯展示状态机；协议解析仍在后端）。 */
export type ImportRowStatus = "bound" | "duplicate" | "existing" | "supported" | "warning";

export function importRowStatus(
  item: ChannelUpstreamModel,
  modelID: string,
  duplicate: boolean,
): ImportRowStatus {
  if (item.binding_exists) return "bound";
  if (!modelID || duplicate) return "duplicate";
  if (item.model_exists) return "existing";
  return item.supported ? "supported" : "warning";
}

export function isImportable(item: ChannelUpstreamModel, modelID: string, duplicate: boolean): boolean {
  return importRowStatus(item, modelID, duplicate) !== "bound" &&
    importRowStatus(item, modelID, duplicate) !== "duplicate";
}

/** 上游模型搜索（ID / 展示名 / owned_by）。 */
export function filterUpstreamModels(items: ChannelUpstreamModel[], keyword: string): ChannelUpstreamModel[] {
  const kw = keyword.trim().toLowerCase();
  if (!kw) return items;
  return items.filter(
    (it) =>
      it.id.toLowerCase().includes(kw) ||
      it.name.toLowerCase().includes(kw) ||
      (it.owned_by ?? "").toLowerCase().includes(kw),
  );
}
