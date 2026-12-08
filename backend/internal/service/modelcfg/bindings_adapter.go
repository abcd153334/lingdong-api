package modelcfg

import (
	"fmt"
	"strings"

	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/relay"
	specsvc "lingdong-api/internal/service/spec"
)

// ResolveBindingAdapter 是“绑定实际适配器”的**唯一**解析入口。
//
// 规则（顺序固定）：
//  1. 显式指定：必须存在；不支持该模态只告警，不阻断（管理员负责）。
//  2. 渠道原生适配器支持该模态 → 用它。
//  3. 渠道适配器不是 openai 且 openai 支持该模态 → 用 openai 兜底。
//  4. 都不支持 → 返回渠道适配器 + 告警。
//
// 为什么落库解析结果而不是运行时再算：选路、任务轮询、契约、用量记录必须同源；
// 运行时再解析会让同一绑定在不同链路可能出现不同适配器。
func ResolveBindingAdapter(tx *gorm.DB, channelAdapterID, requestedAdapterID, modality string) (string, string, error) {
	channelAdapterID = strings.TrimSpace(channelAdapterID)
	requestedAdapterID = strings.TrimSpace(requestedAdapterID)
	modality = strings.TrimSpace(modality)
	if modality == "" {
		modality = "chat"
	}

	if requestedAdapterID != "" {
		if !adapterKnownTx(tx, requestedAdapterID) {
			return "", "", fe("adapter_id", "适配器 %q 不存在或不可用", requestedAdapterID)
		}
		if !adapterSatisfiesModality(tx, requestedAdapterID, modality) {
			return requestedAdapterID, fmt.Sprintf(
				"所选适配器 %s 不支持模态 %s；绑定已保存，但调用可能失败，请确认上游实际能力。",
				requestedAdapterID, modality), nil
		}
		return requestedAdapterID, "", nil
	}

	if channelAdapterID == "" {
		if adapterSatisfiesModality(tx, "openai", modality) {
			return "openai", "", nil
		}
		return "", fmt.Sprintf("渠道没有配置适配器，且 OpenAI 兼容适配器不支持模态 %s；绑定已保存，但调用可能失败。", modality), nil
	}

	if adapterSatisfiesModality(tx, channelAdapterID, modality) {
		return channelAdapterID, "", nil
	}
	if channelAdapterID != "openai" && adapterSatisfiesModality(tx, "openai", modality) {
		return "openai", "", nil
	}
	return channelAdapterID, fmt.Sprintf(
		"本渠道适配器 %s 与 OpenAI 兼容适配器均不支持模态 %s；绑定已保存，但调用可能失败，请确认上游实际能力。",
		channelAdapterID, modality), nil
}

// adapterKnownTx 判断适配器是否存在（内置或规格）。
//
// 不能用 relay.CanResolve 单独判：规格可能在本次事务内刚创建，注册表里还没有；
// 也不能只看规格表：内置适配器不在表里。
func adapterKnownTx(tx *gorm.DB, adapterID string) bool {
	if adapterID == "" {
		return false
	}
	if relay.CanResolve(adapterID) {
		return true
	}
	slug, ok := specsvc.SlugOf(adapterID)
	if !ok {
		return false
	}
	var row model.AdapterSpec
	// 与渠道侧 AdapterResolvable 同口径：停用的规格不能被显式选中。
	// 新规格默认启用，不影响「同提案建规格→建渠道→建绑定」。
	if err := tx.Where("slug = ? AND status = ?", slug, model.SpecStatusEnabled).
		Limit(1).Find(&row).Error; err != nil {
		return false
	}
	return row.ID != 0
}
