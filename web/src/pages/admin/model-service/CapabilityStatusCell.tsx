import { Icon } from "@/components/common/Icon";
import { Tag } from "@/components/common/StatusTag";
import type { AdminModelItem } from "@/types";

type State = "ok" | "warn" | "unset";

const COPY: Record<State, { label: string; tone: "success" | "warning" | "gray"; tip: string }> = {
  ok: {
    label: "已加入",
    tone: "success",
    tip: "已保存能力、模型已上架且契约编译通过；下游可通过 /v1/models 获取。具体 API Key 仍受模型白名单限制。",
  },
  warn: {
    label: "已配置·未加入",
    tone: "warning",
    tip: "能力已保存，但模型当前未上架、无可用线路或契约未通过编译，下游目录暂不收录。",
  },
  unset: {
    label: "未配置",
    tone: "gray",
    tip: "尚未保存能力规则；弹窗里的建议值不会自动落库，保存后才会进入下游。",
  },
};

export function CapabilityStatusCell({
  model,
  onConfigure,
}: {
  model: AdminModelItem;
  onConfigure: () => void;
}) {
  const state: State = model.in_catalog
    ? "ok"
    : (model.contract_version ?? 0) > 0
      ? "warn"
      : "unset";
  const copy = COPY[state];

  return (
    <span className="ms-cap">
      <Tag tone={copy.tone} title={copy.tip}>
        {copy.label}
      </Tag>
      <button
        type="button"
        className={state === "unset" ? "ms-cap__gear ms-cap__gear--attention" : "ms-cap__gear"}
        aria-label="配置模型能力"
        title={state === "unset" ? "配置模型能力（按建议值保存即可）" : "配置模型能力"}
        onClick={onConfigure}
      >
        <Icon name="gear" size={14} />
      </button>
    </span>
  );
}
