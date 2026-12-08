package modelcfg

import (
	"errors"

	"lingdong-api/internal/model"
	"lingdong-api/internal/service/billing"
)

// ErrPriceMissing 表示模型尚未配置完整价格，不能启用。
//
// 与 billing.ErrPriceMissing 区分：那个是运行期“调用时发现没价”，这里是
// 保存期“根本不允许把未定价草稿上架”。控制器统一映射为 400。
var ErrPriceMissing = errors.New("modelcfg: 模型尚未配置完整价格")

// PricingReady 是“模型价格是否完整”的**唯一**判定。
//
// 0 是合法免费价，必须与“未配置（nil）”区分：
//   - tokens：Input != nil；
//   - call：Call != nil；
//   - spec：Normalize + ValidateSpecPrices 通过（档位/上限齐全）。
func PricingReady(m *model.Model) bool {
	if m == nil {
		return false
	}
	switch m.BillingMode {
	case model.BillingModeTokens:
		return m.Prices.Input != nil
	case model.BillingModeCall:
		return m.Prices.Call != nil
	case model.BillingModeSpec:
		norm, err := billing.NormalizeSpecPrices(m.Modality, m.SpecPrices)
		if err != nil {
			return false
		}
		_, err = billing.ValidateSpecPrices(m.Modality, norm)
		return err == nil
	default:
		return false
	}
}
