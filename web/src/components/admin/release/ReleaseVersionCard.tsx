import { noteLinesOf } from "./phaseCopy";

/**
 * 版本卡：当前版本 → 最新版本，下面接「更新说明」。
 *
 * 参考图里那一行 `stable` + 短哈希的位置，本产品放**更新说明** ——
 * 对管理员来说"这版改了什么"比通道名有用得多。
 *
 * 说明常驻：只要拿到清单就显示。旧实现只在"有可更新版本且没在更新"时渲染，
 * 用户点完更新就再也看不到自己在装什么。
 */
export function ReleaseVersionCard({
  current,
  latest,
  notes,
  latestLabel = "最新版本",
}: {
  current: string;
  latest?: string;
  notes?: string;
  /** 清单本次没抓到时，右侧那份来自上次成功，必须标注 */
  latestLabel?: string;
}) {
  const lines = noteLinesOf(notes ?? "");
  return (
    <div className="rel-card">
      <div className="rel-vrow">
        <div className="rel-vcol">
          <span className="rel-vk">当前版本</span>
          <span className="rel-vv mono">{current || "—"}</span>
        </div>
        {latest ? (
          <>
            <span className="rel-arrow" aria-hidden>
              →
            </span>
            <div className="rel-vcol">
              <span className="rel-vk">{latestLabel}</span>
              <span className="rel-vv mono">{latest}</span>
            </div>
          </>
        ) : null}
      </div>
      <div className="rel-sep" />
      <div className="rel-notes-t">更新说明</div>
      <div className="rel-notes-body">
        {lines.length ? (
          <ul>
            {lines.map((line, i) => (
              <li key={i}>{line}</li>
            ))}
          </ul>
        ) : (
          // 把"没有说明"画出来：否则"发布方没写"和"界面没渲染"长得一样。
          <span className="muted">发布方没有提供这一版的更新说明。</span>
        )}
      </div>
    </div>
  );
}
