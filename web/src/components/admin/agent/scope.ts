import { createContext, useContext } from "react";

/**
 * 当前助手实例的「入口作用域」（新建适配器入口 = `["adapter_spec"]`）。
 *
 * 为什么用 context 而不是三层 props：它是**环境**（这个工作台是从哪个按钮打开的），
 * 不是某个组件的数据。用 props 要穿透 AgentThread → AgentTurn → AgentProposalCard，
 * 只为了给一个按钮加一个字段，改一处要动三层签名。
 *
 * 为什么不存进提案：scope 是"这一次点击的语境"。存进库会让历史提案在换入口后行为漂移
 * （在助手页生成的提案，从适配器入口点应用就被拒 —— 用户完全无法理解）。
 */
const AgentScopeContext = createContext<readonly string[] | undefined>(undefined);

/**
 * 「新建适配器」入口允许的变更范围。
 *
 * 这个入口的目标不是“只写一份 spec”，而是把一条上游真正接到可调用：
 * 供应商 → 声明式规格 → 渠道 → 模型 → 绑定。只放 adapter_spec 会让助手
 * 生成完整接入提案后在 apply 时被判越界（用户看到“请到 AI 接入助手页处理”）。
 */
export const ADAPTER_ENTRY_SCOPE = [
  "vendor",
  "adapter_spec",
  "channel",
  "model",
  "model_bindings",
] as const;

export const AgentScopeProvider = AgentScopeContext.Provider;

/** 读取入口作用域；undefined = 不限制（独立助手页）。 */
export function useAgentScope(): readonly string[] | undefined {
  return useContext(AgentScopeContext);
}
