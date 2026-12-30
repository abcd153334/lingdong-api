package systemconfig

import (
	"context"
	"encoding/json"

	"gorm.io/gorm"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/sitecfg"
	"lingdong-api/internal/service/contract"
)

// repriceKeys 是「改了它们必须重建定价快照」的配置键。
//
// 少一个键的表现是「保存成功但价格还是旧的」，一直持续到缓存自然过期；
// 多一个键只是白重建一次快照。所以宁可列全，但不要把什么都塞进来：
// site 只有**结算币种**变化才影响价签，改站点名/Logo 不该触发整份重建，
// 那种情况由 billingSwitchDiff 单独判定（见 Update ⑥）。
var repriceKeys = map[string]bool{
	"group_discount":    true,
	"cny_per_usd":       true,
	"modality_defaults": true,
}

// anyRepriceKey 报告本次变更键里是否含定价相关键。
func anyRepriceKey(keys []string) bool {
	for _, k := range keys {
		if repriceKeys[k] {
			return true
		}
	}
	return false
}

// checkDefaultModel 校验默认模型存在、已启用、模态匹配，并对 asr/imageEdit 校验契约能力。
func checkDefaultModel(ctx context.Context, gdb *gorm.DB, modality, modelID string) error {
	var m model.Model
	err := gdb.WithContext(ctx).Where("id = ?", modelID).Take(&m).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return errs.InvalidParam.WithMessage("默认模型「" + modality + "」在模型目录中不存在")
		}
		return err
	}
	if !m.Enabled {
		return errs.InvalidParam.WithMessage("默认模型「" + modality + "」未启用")
	}
	if modality == "imageEdit" {
		if m.Modality != "image" {
			return errs.InvalidParam.WithMessage("默认模型「图片编辑」与模型模态不符")
		}
		element, _, err := contract.RenderContract(gdb.WithContext(ctx), m)
		if err != nil {
			return err
		}
		if element == nil || element.Capabilities.Image == nil || !element.Capabilities.Image.Edit {
			return errs.InvalidParam.WithMessage("默认模型「图片编辑」不支持图片编辑能力")
		}
		return nil
	}
	if m.Modality != modality {
		return errs.InvalidParam.WithMessage("默认模型「" + modality + "」与模型模态不符")
	}
	if modality == "audioCaption" {
		element, _, err := contract.RenderContract(gdb.WithContext(ctx), m)
		if err != nil {
			return err
		}
		supported := false
		if element != nil {
			for _, op := range element.Operations {
				if op.Shape == modelcontract.AudioCaptions {
					supported = true
					break
				}
			}
		}
		if !supported {
			return errs.InvalidParam.WithMessage("默认模型「音频标注」不支持音频标注接口")
		}
	}
	if modality == "asr" {
		element, _, err := contract.RenderContract(gdb.WithContext(ctx), m)
		if err != nil {
			return err
		}
		supported := false
		if element != nil {
			for _, op := range element.Operations {
				if op.Shape == modelcontract.AudioTranscriptions {
					supported = true
					break
				}
			}
		}
		if !supported {
			return errs.InvalidParam.WithMessage("默认模型「语音识别」不支持语音识别接口")
		}
	}
	return nil
}

// currencyChanged 判断本次提交是否**真的**改变了结算币种。
//
// 只认「next 里有 site 且归一化后与现值不同」：运营改站点名/Logo 也会带 site，
// 那种提交不能被当成切换币种来处理（否则每次保存都要重填充值比例）。
func currencyChanged(next, prev map[string]json.RawMessage) bool {
	if _, ok := next["site"]; !ok {
		return false
	}
	return siteCurrencyOf(next) != siteCurrencyOf(prev)
}

// billingSwitchDiff 记录「结算口径切换」的前后值，供审计留痕。
//
// 为什么必须记录：审计只写 {keys:["site"]} 的话，事后只能看到「改过」，
// 无法回答「什么时候从人民币切到美元」。而这个事实决定了全部历史金额该按
// 哪种口径解释 —— 对账、客诉、退款都依赖它。
//
// 只在币种真的变了时返回；返回 nil 表示没有切换。
func billingSwitchDiff(next, prev map[string]json.RawMessage) map[string]any {
	fromCur, toCur := siteCurrencyOf(prev), siteCurrencyOf(next)
	if fromCur == toCur {
		return nil
	}
	return map[string]any{"currency": map[string]any{"from": fromCur, "to": toCur}}
}

// ledgerRecords 报告账务相关表里最早有记录的一张（表名, 条数）。
//
// 用途只有一个：判定「结算币种是否还能改」。三张表都要查，缺一不可 ——
// 只查 orders 会漏掉「兑换码入账但没有订单」的站点，
// 只查 usages 会漏掉「充过值但没调用过 API」的站点。
func ledgerRecords(ctx context.Context, gdb *gorm.DB) (table string, n int64, err error) {
	for _, t := range []struct {
		label string
		m     any
	}{
		{"订单", &model.Order{}},
		{"资金流水", &model.Transaction{}},
		{"调用账单", &model.Usage{}},
	} {
		var c int64
		if err := gdb.WithContext(ctx).Model(t.m).Limit(1).Count(&c).Error; err != nil {
			return "", 0, err
		}
		if c > 0 {
			return t.label, c, nil
		}
	}
	return "", 0, nil
}

// siteCurrencyOf 取 site 子树归一化后的结算币种（缺键/空串/非法 → CNY）。
// 与 conf.SiteCurrency 的回落口径保持一致：空串代表「未设置」，不是错误。
func siteCurrencyOf(m map[string]json.RawMessage) string {
	raw, ok := m["site"]
	if !ok {
		return conf.CurrencyCNY
	}
	var s sitecfg.Site
	if json.Unmarshal(raw, &s) != nil {
		return conf.CurrencyCNY
	}
	if c, ok := conf.NormalizeCurrency(s.Currency); ok {
		return c
	}
	return conf.CurrencyCNY
}

func badConfig(msg string) error { return errs.InvalidParam.WithMessage(msg) }
