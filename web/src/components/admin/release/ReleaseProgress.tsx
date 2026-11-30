import { STAGE_LABEL } from "./phaseCopy";
import type { ReleaseProgress as Progress } from "@/types";

/**
 * 一条进度线：左边"正在做什么"，右边百分比，下面一根条。
 *
 * 不显示字节数：agent 目前拿不到可靠的下载字节（buildkit 输出格式随版本变），
 * 编一个 "2.8 MB / 84.5 MB" 比不显示更糟。等真有采集再补。
 */
export function ReleaseProgress({ progress, done }: { progress: Progress; done?: boolean }) {
  const pct = Math.max(0, Math.min(100, Math.round(progress.percent)));
  return (
    <div className="rel-progress" role="status" aria-live="polite">
      <div className="rel-prow">
        <span>{STAGE_LABEL[progress.stage] ?? "进度"}</span>
        <span className="num">{pct}%</span>
      </div>
      <div
        className={`rel-bar ${done ? "rel-bar--done" : ""}`}
        role="progressbar"
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={pct}
      >
        <i style={{ width: `${pct}%` }} />
      </div>
    </div>
  );
}
