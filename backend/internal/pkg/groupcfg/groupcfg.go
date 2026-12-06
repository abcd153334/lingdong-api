// Package groupcfg 是 `system_config.group_discount` 的**唯一**解析、归一、校验与
// 存储策略推导点。
//
// 为什么单独成包：
//   - pricing 需要把折扣投影到快照，但不应知道 storage_mb/retention_days；
//   - systemconfig 需要回显、保存、交叉校验与孤儿分组检测；
//   - upload 需要按用户组读取长期存储容量与有效期。
//
// 三处各写一份 `map[string]int64` 反序列化，必然在形状变化时漂移。本包只依赖 conf，
// 因此上述三个包都能安全引用，配置形状只有这一份。
package groupcfg

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/pkg/money"
)

const (
	// maxDiscount 是分组折扣上限（10 倍），与 pricing 的历史口径一致。
	maxDiscount = 10 * money.Scale
	// maxStorageMB 是单用户长期存储容量硬顶（1 TB），与 uploads.user_total_mb 同量级。
	maxStorageMB = 1_048_576
	// maxRetentionDays 是长期存储有效期硬顶（10 年）。
	maxRetentionDays = 3650
)

// Rule 是 group_discount 中单个分组的完整配置。
//
// 旧配置是裸整数（微比例折扣）；新配置是对象。UnmarshalJSON 同时接受两种形态，
// 因此存量库、旧客户端提交与手工改库都不会因为形状变化直接失效。
type Rule struct {
	Discount      int64 `json:"discount"`
	StorageMB     int64 `json:"storage_mb"`
	RetentionDays int64 `json:"retention_days"`
}

// UnmarshalJSON 兼容 `900000` 与 `{"discount":900000,...}`。
func (r *Rule) UnmarshalJSON(b []byte) error {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*r = Rule{}
		return nil
	}
	if trimmed[0] != '{' {
		var n int64
		if err := json.Unmarshal(trimmed, &n); err != nil {
			return fmt.Errorf("分组折扣必须是整数微比例或对象")
		}
		*r = Rule{Discount: n}
		return nil
	}
	type ruleAlias Rule
	var a ruleAlias
	if err := json.Unmarshal(trimmed, &a); err != nil {
		return err
	}
	*r = Rule(a)
	return nil
}

// Policy 是某个分组可用的长期存储策略。
type Policy struct {
	Group         string
	StorageMB     int64
	RetentionDays int64
}

// Decode 解析原始 JSON。空值返回空表，不返回错误。
func Decode(raw json.RawMessage) (map[string]Rule, error) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return map[string]Rule{}, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("分组折扣格式不合法")
	}
	out := make(map[string]Rule, len(m))
	for name, v := range m {
		var r Rule
		if err := json.Unmarshal(v, &r); err != nil {
			return nil, fmt.Errorf("分组「%s」的配置格式不合法", name)
		}
		out[name] = r
	}
	return out, nil
}

// Rules 返回当前生效的规则表；缺失/解析失败返回 nil。
func Rules() map[string]Rule {
	raw, ok := conf.System().Get("group_discount")
	if !ok {
		return nil
	}
	rules, err := Decode(raw)
	if err != nil {
		return nil
	}
	return rules
}

// Discounts 返回可用于计费的分组折扣表（只含合法折扣），保留 pricing 的三态语义：
// 无键/解析失败/全部取值非法 → nil。
func Discounts() map[string]int64 {
	rules := Rules()
	if rules == nil {
		return nil
	}
	out := make(map[string]int64, len(rules))
	for name, r := range rules {
		if strings.TrimSpace(name) == "" {
			continue
		}
		if r.Discount <= 0 || r.Discount > maxDiscount {
			continue
		}
		out[name] = r.Discount
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// RuleOf 返回某分组规则；未配置时按“不打折”兜底。
func RuleOf(group string) Rule {
	group = normalizeGroup(group)
	if r, ok := Rules()[group]; ok {
		return r
	}
	return Rule{Discount: money.Scale}
}

// StorageAllocation 是某个分组的长期存储分配（不含折扣）。
type StorageAllocation struct {
	StorageMB     int64
	RetentionDays int64
}

// DefaultStorageAllocations 返回内置分组的出厂长期存储分配。
//
// seed（新库）与 M69 存量迁移共用这一份，避免“新库 5GB、升级库 0GB”的双真相源。
func DefaultStorageAllocations() map[string]StorageAllocation {
	return map[string]StorageAllocation{
		"default": {StorageMB: 5120, RetentionDays: 180},
		"vip":     {StorageMB: 10240, RetentionDays: 360},
		"svip":    {StorageMB: 20480, RetentionDays: 720},
		"ssvip":   {StorageMB: 51200, RetentionDays: 720},
	}
}

// StoragePolicy 返回该分组可用的长期存储策略。
//
// 未配置、容量为 0、有效期越界、折扣非法一律 fail-closed（ok=false）：
// 长期存储是“分配制”，任何不确定都应按“未分配”处理，而不是给一个默认容量。
func StoragePolicy(group string) (Policy, bool) {
	group = normalizeGroup(group)
	r, ok := Rules()[group]
	if !ok {
		return Policy{}, false
	}
	if r.Discount <= 0 || r.Discount > maxDiscount {
		return Policy{}, false
	}
	if r.StorageMB <= 0 || r.StorageMB > maxStorageMB {
		return Policy{}, false
	}
	if r.RetentionDays < 1 || r.RetentionDays > maxRetentionDays {
		return Policy{}, false
	}
	return Policy{Group: group, StorageMB: r.StorageMB, RetentionDays: r.RetentionDays}, true
}

// Validate 校验完整规则表。错误文案直接面向运营。
func Validate(rules map[string]Rule) error {
	if _, ok := rules["default"]; !ok {
		return fmt.Errorf("分组折扣必须包含 default 分组")
	}
	for name, r := range rules {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("分组名不能为空")
		}
		if r.Discount <= 0 {
			return fmt.Errorf("分组折扣「%s」必须大于 0", name)
		}
		if r.Discount > maxDiscount {
			return fmt.Errorf("分组折扣「%s」不能超过 10 倍", name)
		}
		if r.StorageMB < 0 || r.StorageMB > maxStorageMB {
			return fmt.Errorf("分组「%s」的存储容量须在 0–%d MB", name, maxStorageMB)
		}
		if r.StorageMB == 0 && r.RetentionDays != 0 {
			return fmt.Errorf("分组「%s」未分配存储容量时，存储有效期必须为 0", name)
		}
		if r.StorageMB > 0 && (r.RetentionDays < 1 || r.RetentionDays > maxRetentionDays) {
			return fmt.Errorf("分组「%s」的存储有效期须在 1–%d 天", name, maxRetentionDays)
		}
	}
	return nil
}

// NormalizeSubmission 兼容“旧客户端只提交裸整数”的保存请求。
//
// 旧前端不认识 storage_mb/retention_days，保存计费页签时会把 group_discount 写成
// `{"vip":900000}`。若直接落库，已有分组的存储分配会被静默清零。本函数对裸整数
// 保留 prev 中同名分组的存储字段；对象形状则原样采用（允许显式改 0）。
func NormalizeSubmission(nextRaw, prevRaw json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(nextRaw)) == 0 {
		return nextRaw, nil
	}
	next, err := Decode(nextRaw)
	if err != nil {
		return nil, err
	}
	prev, _ := Decode(prevRaw)

	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(nextRaw, &rawMap); err != nil {
		return nil, fmt.Errorf("分组折扣格式不合法")
	}
	out := make(map[string]Rule, len(next))
	for name, r := range next {
		raw := bytes.TrimSpace(rawMap[name])
		legacyNumber := len(raw) > 0 && raw[0] != '{'
		if legacyNumber {
			if p, ok := prev[name]; ok {
				r.StorageMB = p.StorageMB
				r.RetentionDays = p.RetentionDays
			}
		}
		out[name] = r
	}
	merged, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return merged, nil
}

// normalizeGroup 把空分组名归到 default。
func normalizeGroup(group string) string {
	group = strings.TrimSpace(group)
	if group == "" {
		return "default"
	}
	return group
}
