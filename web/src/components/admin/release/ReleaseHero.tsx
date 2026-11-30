import { Icon } from "@/components/common/Icon";
import type { ReleasePhase } from "@/types";

import { PHASE_COPY } from "./phaseCopy";

const ICON: Record<ReleasePhase, Parameters<typeof Icon>[0]["name"]> = {
  off: "gear",
  blocked: "help",
  idle: "check",
  available: "download",
  preparing: "download",
  ready: "check",
  applying: "refresh",
  failed: "bell",
  rolled_back: "refresh",
  manual_required: "bell",
};

const TONE: Partial<Record<ReleasePhase, string>> = {
  ready: "rel-icon--success",
  failed: "rel-icon--danger",
  manual_required: "rel-icon--danger",
  rolled_back: "rel-icon--warning",
  available: "rel-icon--warning",
};

/**
 * 顶部：图标 + 标题 + 一句话。
 *
 * 三种主状态共用这一块，切状态时版面不跳 —— 参考图里"发现新版本 / 正在准备 /
 * 已准备完成"三屏的差异只有文案与图标底色。
 */
export function ReleaseHero({
  phase,
  title,
  sub,
}: {
  phase: ReleasePhase;
  title?: string;
  sub?: string;
}) {
  const copy = PHASE_COPY[phase];
  return (
    <div className="rel-hero">
      <span className={`rel-icon ${TONE[phase] ?? ""}`} aria-hidden>
        <Icon name={ICON[phase]} size={22} />
      </span>
      <div className="rel-copy">
        <h3 className="rel-h1">{title ?? copy.title}</h3>
        <p className="rel-sub">{sub ?? copy.sub}</p>
      </div>
    </div>
  );
}
