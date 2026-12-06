import { Icon, type IconName } from "@/components/common/Icon";
import { groupDiscountText, money2 } from "@/lib/money";
import type { GroupProgress } from "@/types";

interface Props {
  data?: GroupProgress;
  loading: boolean;
}

/** 档位徽标：按里程碑顺序（= 等级从低到高）取图标与颜色，分组名可自定义也不影响。 */
const TIER_BADGES: { icon: IconName; cls: string }[] = [
  { icon: "star", cls: "bp-ico--lv0" },
  { icon: "gem", cls: "bp-ico--lv1" },
  { icon: "medal", cls: "bp-ico--lv2" },
  { icon: "crown", cls: "bp-ico--lv3" },
];

const tierBadge = (index: number) => TIER_BADGES[Math.min(index, TIER_BADGES.length - 1)];

/**
 * 余额卡内嵌的累充进度与里程碑。
 *
 * 只渲染服务端下发的“参与自动升级”的档位；不显示说明、更新时间、状态文案。
 * 父级在功能关闭/加载失败时不会挂载本组件。
 */
export function BalanceProgress({ data, loading }: Props) {
  if (loading) {
    return (
      <div className="balance-progress" data-testid="balance-progress" aria-hidden>
        <div className="bp-top">
          <span className="bp-skeleton w40" />
          <span className="bp-skeleton w28" />
        </div>
        <div className="bp-track bp-skeleton-track" />
      </div>
    );
  }
  if (!data?.enabled) return null;

  const percent = Math.max(0, Math.min(100, data.percent));
  const top = data.top_threshold;
  // default 是兜底档（门槛 0），不是需要"到达"的里程碑，不进入进度条与标签。
  const levels = data.levels.filter((l) => l.threshold > 0);
  const hasTrack = top > 0 && levels.length > 0;
  // 顶部主标题对齐「下一个要到达的档位」：分母是该档门槛，而不是最高档。
  const nextLevel = data.next_group ? levels.find((l) => l.group === data.next_group) : undefined;
  const nextThreshold = nextLevel?.threshold ?? 0;

  // 相邻阈值过近时交错两行，避免标签重叠；标签在各自圆点正下方居中。
  const positions = levels.map((l) => (top > 0 ? Math.min(100, (l.threshold / top) * 100) : 0));
  let lane = 0;
  const lanes = positions.map((pos, i) => {
    if (i > 0 && pos - positions[i - 1] < 10) {
      lane = lane === 0 ? 1 : 0;
    } else {
      lane = 0;
    }
    return lane;
  });
  const stagger = lanes.some((v) => v === 1);

  return (
    <div className={`balance-progress${stagger ? " bp--stagger" : ""}`} data-testid="balance-progress">
      <div className="bp-top">
        <span className="bp-title">
          累计充值{" "}
          <b className="mono">
            {money2(data.total_paid)}
            {nextThreshold > 0 ? ` / ${money2(nextThreshold)}` : ""}
          </b>
        </span>
        <span className="bp-goal">
          {data.next_group ? (
            <>
              距离 <b>{data.next_group}</b> 还差 <b className="mono">{money2(data.remaining)}</b>
            </>
          ) : top > 0 ? (
            "已达最高档"
          ) : null}
        </span>
      </div>

      {hasTrack ? (
        <>
          <div className="bp-track" role="img" aria-label={`累计充值进度 ${percent}%`}>
            <div className="bp-fill" style={{ width: `${percent}%` }} />
            {levels.map((l) => {
              const left = Math.min(100, (l.threshold / top) * 100);
              return (
                <span
                  key={l.group}
                  className={`bp-dot ${l.reached ? "on" : ""} ${l.current ? "cur" : ""}`}
                  style={{ left: `${left}%` }}
                  title={`${l.group} · ${money2(l.threshold)} · ${groupDiscountText(l.discount)}`}
                />
              );
            })}
          </div>
          <div className={`bp-labels ${stagger ? "stagger" : ""}`}>
            {levels.map((l, i) => {
              const left = positions[i];
              const badge = tierBadge(i);
              const cls = [
                "bp-label",
                l.current ? "cur" : "",
                l.group === data.next_group ? "next" : "",
                lanes[i] === 1 ? "lane1" : "",
              ]
                .filter(Boolean)
                .join(" ");
              return (
                <span key={l.group} className={cls} style={{ left: `${left}%` }}>
                  <b className="bp-name">
                    <Icon name={badge.icon} size={13} className={badge.cls} />
                    {l.group}
                  </b>
                  <span className="bp-value">
                    {money2(l.threshold)} · {groupDiscountText(l.discount)}
                  </span>
                </span>
              );
            })}
          </div>
        </>
      ) : null}
    </div>
  );
}
