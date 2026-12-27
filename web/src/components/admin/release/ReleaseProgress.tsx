import { STAGE_LABEL } from "./phaseCopy";
import type { ReleaseProgress as Progress } from "@/types";

/**
 * 一条进度线：左边"正在做什么"，右边百分比，下面一根条。
 *
 * 不显示字节数：agent 目前拿不到可靠的下载字节（buildkit 输出格式随版本变），
 * 编一个 "2.8 MB / 84.5 MB" 比不显示更糟。等真有采集再补。
 */
export function ReleaseProgress({
  progress,
  done,
  detail,
}: {
  progress: Progress;
  done?: boolean;
  detail?: string;
}) {
  // 切换/校验阶段没有可信百分比（后端判定，见 StageIndeterminate）：
  // 这两个阶段曾经恒显示 0%，用户盯着一条不动的空条看两分钟，以为卡死了。
  const indet = progress.indeterminate === true;
  const pct = Math.max(0, Math.min(100, Math.round(progress.percent)));
  return (
    <div className="rel-progress" role="status" aria-live="polite">
      <div className="rel-prow">
        <span>{STAGE_LABEL[progress.stage] ?? (indet ? "进行中" : "进度")}</span>
        {indet ? null : <span className="num">{pct}%</span>}
      </div>
      {detail ? <div className="small muted rel-detail">{detail}</div> : null}
      <div
        className={`rel-bar ${done ? "rel-bar--done" : ""} ${indet ? "rel-bar--indet" : ""}`}
        role="progressbar"
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={indet ? 0 : pct}
        aria-valuetext={indet ? "进行中" : undefined}
      >
        <i style={indet ? undefined : { width: `${pct}%` }} />
      </div>
    </div>
  );
}
