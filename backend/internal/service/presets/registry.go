package presets

import (
	"errors"
	"fmt"
	"lingdong-api/internal/model"
	channelsvc "lingdong-api/internal/service/channel"
	"net/url"
	"strings"
)

// presetGroups 是全部内置预设组（顺序即写入顺序，互不依赖）。
func presetGroups() []presetGroup {
	// 顺序即写入顺序：**先现网导出的组，再代码里的历史组（方舟）**。
	// 同一模型 ID 出现在两组时（如 duomi 与方舟都提供 seedance），先写入的那组
	// 决定全局价目与能力；后一组只补自己渠道的绑定（见 createPresetModels）。
	// 把现网数据放前面，是为了让"当前配置"成为唯一价目真相，而不是被代码里的
	// 占位价覆盖。
	groups := builtinPresetGroups()
	return append(groups, arkPreset(), qwenAudioPreset())
}

// Seed 写入内置厂商预设。
//
// 与 `db.Seed` 分开调用而不是塞进它：那一层是"没有它系统跑不起来"的基础设施，
// 无条件执行；本层是"可关、可恢复"的出厂内容（开关 `LD_BUILTIN_PRESETS`）。
// 两者混在一个函数里，就会重演"想关演示数据却连带丢了模型清单"的老问题。

// siblingGroupCount 返回与本组「同 adapter + 同归一化 base」的种子组数量。
//
// 用途只有一个：判断"两条渠道是不是同一个上游的兄弟组"（Metaso 标准/优先）。
// 兄弟组存在时，**不允许**把"base 相同、名字不同"当成运营改名去复用 ——
// 那会把第二组绑到第一组的渠道上（同一条渠道挂两套价，谁都不知道流量走了哪）。
func siblingGroupCount(g presetGroup) int {
	base := channelsvc.NormalizeBaseURL(g.Channel.BaseURL)
	n := 0
	for _, other := range presetGroups() {
		if other.Channel.AdapterID != g.Channel.AdapterID {
			continue
		}
		if channelsvc.NormalizeBaseURL(other.Channel.BaseURL) == base {
			n++
		}
	}
	return n
}

// validate 是纯函数校验（不连库）：拼错的 vendor / 计价方式 / 空端点必须在写库前报出来。
func (g presetGroup) validate() error {
	if !strings.HasPrefix(g.MarkerKey, "builtin_presets.") {
		return fmt.Errorf("marker key 必须以 builtin_presets. 开头：%q", g.MarkerKey)
	}
	if g.Channel.AdapterID == "" || g.Channel.Name == "" || g.Channel.BaseURL == "" {
		return errors.New("渠道的 adapter/name/base_url 必填")
	}
	if g.Channel.Website != "" {
		u, err := url.Parse(g.Channel.Website)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("官网页不是合法 http(s) 地址：%q", g.Channel.Website)
		}
	}
	vendors := map[string]bool{}
	if g.Vendor.ID != "" {
		vendors[g.Vendor.ID] = true
	}
	for _, v := range g.Vendors {
		if v.ID != "" {
			vendors[v.ID] = true
		}
	}
	seen := map[string]bool{}
	for _, m := range g.Models {
		if m.ID == "" || seen[m.ID] {
			return fmt.Errorf("模型 ID 为空或重复：%q", m.ID)
		}
		seen[m.ID] = true
		if m.Vendor != "" && !vendors[m.Vendor] {
			return fmt.Errorf("模型 %s 引用了未声明的 vendor %q", m.ID, m.Vendor)
		}
		if len(m.Endpoints) == 0 {
			return fmt.Errorf("模型 %s 缺端点", m.ID)
		}
		mode := m.BillingMode
		if mode == "" {
			mode = model.BillingModeSpec
		}
		if mode != model.BillingModeSpec && mode != model.BillingModeTokens && mode != model.BillingModeCall {
			return fmt.Errorf("模型 %s 的计费方式不合法：%q", m.ID, mode)
		}
		if m.BindingWeight < 0 || m.BindingPriority < 0 {
			return fmt.Errorf("模型 %s 的绑定权重/优先级不能为负", m.ID)
		}
	}
	return nil
}

// upsertPresetVendor 解析本组应使用的供应商 ID（返回给模型行用）。
//
// 三段：按 ID → 按名字 → 新建。
//
// 为什么不能只按 ID 查再插入：`vendors` 有 `uq_vendors_name`，运营若先手工建过
// "多米API"（ID 不同），插入会撞唯一约束 —— 那会让整个 Seed 失败、服务起不来。
// 而若直接跳过不插入，模型行的 vendor 就指向一个不存在的行：门户按 `vendors` 表投影
// 分组（pricing 的 vendorByID 取不到时名称为空），表现是"模型在，但不属于任何供应商"。

// channelReqOf 把预设声明翻成渠道写入口入参。
func channelReqOf(c presetChannel) channelsvc.Req {
	website, icon := c.Website, c.Icon
	req := channelsvc.Req{
		Name: c.Name, AdapterID: c.AdapterID, BaseURL: c.BaseURL,
		Website: &website, MultiKeyMode: channelsvc.ModePolling,
		Groups: []string{"default"}, Weight: c.Weight, Priority: c.Priority,
		RPMLimit: c.RPMLimit, MaxConcurrency: c.MaxConcurrency,
		AutoBan:        true,
		AdapterOptions: c.AdapterOptions,
	}
	if icon != "" {
		req.Icon = &icon
	}
	return req
}

// resolveGroupChannel 找到本组应绑定的渠道。返回 (nil,false,nil) = 本次跳过（不建绑定）。
//
// 八态匹配（按顺序短路；候选只含 preset_group 为空的活渠道）：
//  1. 本组已认领（preset_group 命中）→ 复用；
//  2. adapter+归一化 base+名称 全等 → 复用；同 base 有兄弟组也安全（名称是精确的）；
//  3. 同 base 唯一、名称不同、该 base 只有本组一个种子 → 视为运营改名，复用；
//  4. 同 base 命中多条，或该 base 有兄弟组 → 跳过（不猜）；
//  5. 同名但 adapter/base 不同 → 跳过（绑上去就是必然 404）；
//  6. 仅软删行命中 → 不复用（删除是明确意图），按新建处理（部分唯一索引允许同名）；
