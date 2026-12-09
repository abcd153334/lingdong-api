import { Tag } from "@/components/common/StatusTag";
import { moneyOf } from "@/lib/money";
import type { AdminModelItem } from "@/types";

/**
 * 列表里的两行价目摘要。
 *
 * 只回答“按什么算 + 代表价”，完整矩阵仍在编辑弹窗里。
 * 行高由模型名称/ID 两行决定，本单元格固定两行，不额外撑高。
 */
export function ModelPriceCell({ model }: { model: AdminModelItem }) {
  if (model.price_ready === false) {
    return (
      <span className="ms-price">
        <span className="ms-price__line">
          <Tag tone="warning">待定价</Tag>
        </span>
        <span className="ms-price__line ms-price__unit">补齐价格后可启用</span>
      </span>
    );
  }

  if (model.billing_mode === "tokens") {
    const input = model.prices?.input;
    const output = model.prices?.output;
    if (input == null && output == null) {
      return <Unset />;
    }
    return (
      <span className="ms-price">
        <span className="ms-price__line">{input == null ? "入 未配置" : `入 ${moneyOf(input)} /1M`}</span>
        <span className="ms-price__line">
          {output == null ? "出 未配置" : `出 ${moneyOf(output)} /1M`}
          {model.is_free ? <Tag tone="success">免费</Tag> : null}
        </span>
      </span>
    );
  }

  if (model.billing_mode === "call") {
    const call = model.prices?.call;
    return (
      <span className="ms-price">
        <span className="ms-price__line">按次</span>
        <span className="ms-price__line">{call == null ? "未配置" : `${moneyOf(call)} / 次`}</span>
      </span>
    );
  }

  const sp = model.spec_prices;
  if (!sp) return <Unset />;

  switch (sp.kind) {
    case "per_clip":
      return sp.per_clip_price == null ? (
        <Unset />
      ) : (
        <TwoLines top={`按条 · 最多 ${sp.max_n ?? 2} 条`} bottom={`${moneyOf(sp.per_clip_price)} / 条`} />
      );
    case "per_task":
      return sp.per_task_price == null ? (
        <Unset />
      ) : (
        <TwoLines top="按任务" bottom={moneyOf(sp.per_task_price)} />
      );
    case "per_second":
      return sp.per_second_price == null ? (
        <Unset />
      ) : (
        <TwoLines
          top="按秒"
          bottom={`${moneyOf(sp.per_second_price)} / 秒${
            sp.min_price != null ? ` · 最低 ${moneyOf(sp.min_price)}` : ""
          }`}
        />
      );
    case "per_video": {
      const [tier, price] = lowestTier(sp.second_price);
      return tier ? <TwoLines top={`视频 · ${tier}`} bottom={`${moneyOf(price)} / 秒`} /> : <Unset />;
    }
    default: {
      // per_image 与未知 kind 同路：档位价取最低一档，与旧列表概要一致。
      const [tier, price] = lowestTier(sp.tier_price);
      return tier ? <TwoLines top={`按张 · ${tier}`} bottom={`${moneyOf(price)} / 张`} /> : <Unset />;
    }
  }
}

function TwoLines({ top, bottom }: { top: string; bottom: string }) {
  return (
    <span className="ms-price">
      <span className="ms-price__line">{top}</span>
      <span className="ms-price__line">{bottom}</span>
    </span>
  );
}

function Unset() {
  return (
    <span className="ms-price">
      <span className="ms-price__line ms-price__unit">未配置</span>
    </span>
  );
}

/** 取价格最低的档位（键 + 价格）；没有档位返回空。 */
function lowestTier(tiers: Record<string, number> | undefined): [string, number] | [] {
  const entries = Object.entries(tiers ?? {});
  if (!entries.length) return [];
  return entries.sort((a, b) => a[1] - b[1])[0];
}
