import type { AgentProposal } from "@/lib/api/agent";
import { AgentAskCard } from "./AgentAskCard";
import { AgentProposalCard } from "./AgentProposalCard";
import type { Segment } from "./turns";

type AskSegment = Extract<Segment, { kind: "ask" }>;

/**
 * 输入框上方的待处理卡。
 *
 * 为什么必须从时间线里“升”出来：提问卡与确认卡原来只存在于消息流里，
 * 后续对话一多就被滚走，运营在等待回答/确认应用时看不到入口。
 * 这里固定在输入框上方，时间线里的原始卡只保留一份默认收起的摘要。
 *
 * 只展示当前还“可操作”的卡：pending 的提问 + draft 的提案。
 * 提案状态一旦变成 applied/rejected/applying，或提问结算，dock 自动消失。
 */
export function AgentPendingDock({
  ask,
  proposal,
  sessionId,
  onAnswerAsk,
}: {
  ask?: AskSegment;
  proposal?: AgentProposal;
  sessionId: number;
  onAnswerAsk: (askId: number, status: string, answer?: string) => void;
}) {
  if (!ask && !proposal) return null;

  return (
    <div className="agent-dock" data-testid="agent-dock" aria-label="待处理">
      <div className="agent-dock__head">
        <span>待处理</span>
        <span className="agent-dock__hint">固定在输入框上方，不会被对话滚走</span>
      </div>
      <div className="agent-dock__list">
        {ask ? (
          <div className="agent-dock__card" key={`ask-${ask.askId}`}>
            <AgentAskCard
              ask={ask}
              sessionId={sessionId}
              onSettled={(status, answer) => onAnswerAsk(ask.askId, status, answer)}
            />
          </div>
        ) : null}
        {proposal ? (
          <div className="agent-dock__card" key={`proposal-${proposal.id}`}>
            <AgentProposalCard proposal={proposal} />
          </div>
        ) : null}
      </div>
    </div>
  );
}
