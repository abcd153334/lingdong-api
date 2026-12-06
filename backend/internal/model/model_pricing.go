package model

// PricingIsFree 判定模型是否「价格全部为 0」（免费模型）。
//
// 这是 is_free 的**唯一派生判据**（单真相源）：运行期计费只看价格数值，
// is_free 只是这个判据落库后的展示投影，供门户徽标与管理台回显使用，绝不参与扣费。
//
// 三种计费方式各有各的"0 价"形态：
//   - tokens：Input 必填；其余 lane 允许 nil（nil = 按输入价）。全部已配置值为 0 才算免费。
//   - call：Call 必填，== 0 即免费。
//   - spec：价目里所有已配置值全为 0 才算免费。
//
// 未配置（Input/Call 为 nil、spec 为空）视为**收费**：
// 无法证明它免费时，宁可让保存期报"未配置价格"，也不要静默标成免费放行。
func (m *Model) PricingIsFree() bool {
	if m == nil {
		return true
	}
	switch m.BillingMode {
	case BillingModeTokens:
		if m.Input == nil {
			return false
		}
		return m.Prices.AllConfiguredFree()
	case BillingModeCall:
		if m.Call == nil {
			return false
		}
		return *m.Call == 0
	case BillingModeSpec:
		return m.SpecPrices.AllConfiguredZero()
	default:
		return false
	}
}

// AllConfiguredZero 报告 spec 价目里是否存在价格，且全部为 0。
//
// 返回 false 有两种情况，两者都不是"免费"：完全没有配置；存在正价。
//
// **只看金额字段**。max_n / max_seconds / ref_image_free / long_after_seconds 是
// 数量，long_video_multiplier 是比例 —— 把它们算进"是否全零"，会让一个
// 0 元视频模型（秒价 0 + max_seconds 30）被判成"不免费"，门户的免费徽标就没了。
// 这个 bug 之前真实存在：数量字段混进金额判断，正是「单位混用」的另一种形态。
func (s SpecPrices) AllConfiguredZero() bool {
	any := false
	check := func(v *int64) bool {
		if v == nil {
			return true
		}
		any = true
		return *v == 0
	}
	checkMap := func(m map[string]int64) bool {
		for k := range m {
			v := m[k]
			if !check(&v) {
				return false
			}
		}
		return true
	}
	if !check(s.PerTaskPrice) || !check(s.PerSecondPrice) ||
		!check(s.MinPrice) || !check(s.RefImagePrice) || !check(s.RefAudioPrice) ||
		!check(s.RefVideoPrice) ||
		!checkMap(s.TierPrice) || !checkMap(s.SecondPrice) || !checkMap(s.RefVideoSecondPrice) {
		return false
	}
	return any
}
