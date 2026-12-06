import { Icon } from "@/components/common/Icon";
import type { ReleasePhase } from "@/types";

import { PHASE_COPY } from "./phaseCopy";

const ICON: Record<ReleasePhase, Parameters<typeof Icon>[0]["name"]> = {
  off: "gear",
  blocked: "help",
  unchecked: "refresh",
  publishing: "refresh",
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
  // 后端可能先上线一个新的 phase（或浏览器还缓存着旧 JS chunk）。
  // 直接索引会拿到 undefined，随后 copy.title 抛 TypeError —— 整个更新弹窗白屏，
  // 而用户只会说"更新面板打不开"。兜底到 blocked 至少能表达"暂时不能更新"。
  const copy =
    (PHASE_COPY as Record<string, { title: string; sub: string }>)[phase] ??
    PHASE_COPY.blocked;
  const iconName =
    (ICON as Record<string, Parameters<typeof Icon>[0]["name"]>)[phase] ?? "help";
  return (
    <div className="rel-hero">
      <span className={`rel-icon ${TONE[phase] ?? ""}`} aria-hidden>
        <Icon name={iconName} size={22} />
      </span>
      <div className="rel-copy">
        <h3 className="rel-h1">{title ?? copy.title}</h3>
        <p className="rel-sub">{sub ?? copy.sub}</p>
      </div>
    </div>
  );
}
