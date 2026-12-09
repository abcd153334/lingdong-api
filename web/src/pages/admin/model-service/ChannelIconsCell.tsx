import { EntityIcon } from "@/components/common/EntityIcon";
import { Icon } from "@/components/common/Icon";
import type { ChannelItem } from "@/types";

/**
 * 「可路由渠道」单元格：已绑定渠道图标 + 虚线配置按钮。
 *
 * 三态语义保持不变：
 *   - 有可路由绑定：图标正常；
 *   - 绑了但线路未启用：图标弱化（ms-chan-ico--off），title 说明原因；
 *   - 未绑定：只有虚线按钮。
 * 渠道名/图标一律从 channelById（channels[]）取，不复制第二份渠道实体。
 */
export function ChannelIconsCell({
  bound,
  channelById,
  usable,
  total,
  onConfigure,
}: {
  bound: { id: number; usable: boolean }[];
  channelById: Map<number, ChannelItem>;
  usable: number;
  total: number;
  onConfigure: () => void;
}) {
  return (
    <span
      className="ms-chan-icons"
      title={bound.length > 0 ? `已绑定 ${bound.length} 个渠道` : undefined}
    >
      <span className="ms-chan-icons__list">
        {bound.map((b) => {
          const ch = channelById.get(b.id);
          const name = ch?.name || `渠道 #${b.id}`;
          return (
            <span
              key={b.id}
              className={b.usable ? "ms-chan-ico" : "ms-chan-ico ms-chan-ico--off"}
              title={`${name} · ${b.usable ? "可路由" : "已绑定但线路未启用"}`}
            >
              <EntityIcon size="sm" url={ch?.icon_url} name={name} />
            </span>
          );
        })}
      </span>
      <button
        type="button"
        className="ms-chan-add"
        aria-label="配置绑定渠道"
        title={
          total > 0
            ? `配置绑定渠道（可路由 ${usable} 条 / 已绑定 ${total} 条）`
            : "未绑定，点击配置渠道"
        }
        onClick={onConfigure}
      >
        <Icon name="plus" size={13} />
      </button>
    </span>
  );
}
