package channel

import (
	"bytes"
	"encoding/json"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/relay"
	specsvc "lingdong-api/internal/service/spec"
)

/* ------------------------------ 出厂值 / 增量更新 / 适配器解析 ------------------------------ */

// Defaults 是新建渠道的出厂值。
//
// 为什么必须只有一个来源：管理台与 AI 编排各写一份字面量时，
// "AI 建出来的渠道"与"人建出来的渠道"会悄悄变成两种东西
// （历史事故：AI 侧用 1/1/0/0，保存后把 rpm 从 60 重置成 0，等于取消了限流）。
func Defaults() Req {
	return Req{
		Weight:         5,
		Priority:       1,
		RPMLimit:       60,
		MaxConcurrency: 10,
		AutoBan:        true,
		MultiKeyMode:   ModeRandom,
	}
}

// Patch 是「只改提到的字段」的渠道更新入参。
//
// 指针的意义：nil = 本次不改（沿用库内现值），显式 0 = 真的要写 0。
// 用值类型做不到这件事：`rpm_limit: 0` 是合法的"不限流"，与"没提这个字段"
// 必须能区分，否则要么改不了限流、要么每次保存都被重置。
type Patch struct {
	Name      *string
	Icon      *string
	AdapterID *string
	BaseURL   *string
	// Website：nil = 不改；显式 "" = 清空（回到适配器默认官网）。
	Website      *string
	MultiKeyMode *string
	Groups       *[]string
	// Keys 只为"显式拒绝"而保留：`Merge` 见到它就报错，指向密钥池接口。
	// 删掉字段会让调用方以为改成功了（静默忽略），留一个错误更诚实。
	Keys           *[]string
	Weight         *int
	Priority       *int
	RPMLimit       *int
	MaxConcurrency *int
	AutoBan        *bool
	// SwitchKeyRetry：nil = 不改。
	SwitchKeyRetry *bool
	// AdapterConfig / AdapterOptions：nil = 不改；显式 null/{}= 清空。
	AdapterConfig  json.RawMessage
	AdapterOptions json.RawMessage
}

// Merge 用库内现值补齐未提交字段，产出 UpdateTx 需要的完整 Req。
func (p Patch) Merge(cur *model.Channel) (Req, error) {
	req := Req{
		Name: cur.Name, AdapterID: cur.AdapterID, BaseURL: cur.BaseURL,
		MultiKeyMode: cur.MultiKeyMode,
		Weight:       cur.Weight, Priority: cur.Priority,
		RPMLimit: cur.RPMLimit, MaxConcurrency: cur.MaxConcurrency,
		AutoBan:        cur.AutoBan,
		SwitchKeyRetry: cur.SwitchKeyRetry,
		AdapterConfig:  json.RawMessage(cur.AdapterConfig),
	}
	// Icon 必须先从库里复制：UpdateTx 只在非 nil 时写，看起来"不复制也行"，
	// 但一旦哪天它改成全列写，nil 就会把图标静默清空 —— 与 display_name 的
	// 历史事故同一形态。复制后 req 始终是完整快照，语义不依赖下游实现。
	curIcon := cur.Icon
	req.Icon = &curIcon
	// 官网同理：先复制库内现值，保证 req 始终是完整快照（不依赖 UpdateTx 的非 nil 判断）。
	curWebsite := cur.Website
	req.Website = &curWebsite
	req.AdapterOptions = json.RawMessage(cur.AdapterOptions)
	if len(cur.Groups) > 0 {
		var g []string
		if err := json.Unmarshal(cur.Groups, &g); err == nil {
			req.Groups = g
		}
	}
	if p.Name != nil {
		req.Name = *p.Name
	}
	if p.Icon != nil {
		req.Icon = p.Icon
	}
	if p.AdapterID != nil {
		req.AdapterID = *p.AdapterID
	}
	if p.BaseURL != nil {
		req.BaseURL = *p.BaseURL
	}
	if p.Website != nil {
		req.Website = p.Website
	}
	if p.MultiKeyMode != nil {
		req.MultiKeyMode = *p.MultiKeyMode
	}
	if p.Groups != nil {
		req.Groups = *p.Groups
	}
	if p.Keys != nil {
		// 保留字段名而不删，是为了让"传了 keys"得到一句明确的错误，而不是被静默忽略：
		// 静默忽略会让 AI 提案显示"改成功"、密钥池却一行没变。
		return Req{}, &relay.ConfigError{
			Field: "keys", Scope: "渠道",
			Msg: "更新不支持修改密钥池；请用密钥池接口（PATCH /admin/channels/:id/keys）",
		}
	}
	if p.Weight != nil {
		req.Weight = *p.Weight
	}
	if p.Priority != nil {
		req.Priority = *p.Priority
	}
	if p.RPMLimit != nil {
		req.RPMLimit = *p.RPMLimit
	}
	if p.MaxConcurrency != nil {
		req.MaxConcurrency = *p.MaxConcurrency
	}
	if p.AutoBan != nil {
		req.AutoBan = *p.AutoBan
	}
	if p.SwitchKeyRetry != nil {
		req.SwitchKeyRetry = *p.SwitchKeyRetry
	}
	if p.AdapterConfig != nil {
		merged, err := mergeAdapterConfig(json.RawMessage(cur.AdapterConfig), p.AdapterConfig)
		if err != nil {
			return Req{}, err
		}
		req.AdapterConfig = merged
	}
	if p.AdapterOptions != nil {
		req.AdapterOptions = p.AdapterOptions
	}
	// 换适配器但没重新给声明式配置：旧配置可能不被新适配器支持。
	// 静默保留会让"配置在库里、运行期没人读"，比直接报错更难查。
	if p.AdapterID != nil && *p.AdapterID != cur.AdapterID && p.AdapterConfig == nil {
		if len(bytes.TrimSpace(cur.AdapterConfig)) > 0 && !relay.SupportsDeclarativeConfig(req.AdapterID) {
			return Req{}, &relay.ConfigError{
				Field: "adapter_config",
				Msg:   "新适配器不使用渠道级声明式配置，请显式清空 adapter_config（传 null）后再切换",
			}
		}
	}
	return req, nil
}

// mergeAdapterConfig 把增量补丁**按顶层键**合并进现值（path_overrides 按键合并）。
//
// 为什么不是整体替换：patch 语义的调用方（AI 提案）只提交要改的字段，
// 整体替换会顺手抹掉没提到的 auth_prefix / path_overrides ——
// 而工具描述明确写着"只提交要改的字段"。显式传 null 才是清空。
func mergeAdapterConfig(cur, patch json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(patch)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage(trimmed), nil
	}
	var patchMap map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &patchMap); err != nil {
		return nil, &relay.ConfigError{Field: "adapter_config", Msg: "adapter_config 必须是 JSON 对象"}
	}
	merged := map[string]json.RawMessage{}
	if base := bytes.TrimSpace(cur); len(base) > 0 && !bytes.Equal(base, []byte("null")) {
		_ = json.Unmarshal(base, &merged)
	}
	for k, v := range patchMap {
		// path_overrides 是"标准路径 → 上游路径"的字典：按键合并才有意义，
		// 整体覆盖会让"只加一条路径"变成"删掉其它所有路径"。
		if k == "path_overrides" {
			merged[k] = mergeStringMap(merged[k], v)
			continue
		}
		merged[k] = v
	}
	b, err := json.Marshal(merged)
	if err != nil {
		return nil, err
	}
	return b, nil
}

// mergeStringMap 按键合并两个 JSON 字符串字典（cur 可以是 nil/非对象）。
func mergeStringMap(cur, patch json.RawMessage) json.RawMessage {
	base := map[string]string{}
	if len(cur) > 0 {
		_ = json.Unmarshal(cur, &base)
	}
	if base == nil {
		base = map[string]string{}
	}
	add := map[string]string{}
	if err := json.Unmarshal(patch, &add); err != nil {
		return patch
	}
	for k, v := range add {
		base[k] = v
	}
	b, err := json.Marshal(base)
	if err != nil {
		return patch
	}
	return b
}

// AdapterResolvable 判断 adapter_id 是否对应一个可用的适配器。
//
// 规格形态（spec:<slug>）必须查**传入的连接**：同一提案里"建规格 + 建渠道"
// 在提交前 relay 的解析器（走 db.DB）看不到新规格，用全局连接会把正确配置判成
// "适配器不存在"。内置适配器则查内存注册表。
//
// 刻意不用 relay.GetAdapter：它会把失败写进 5s 负缓存，下一次重试会继续误判。
//
// 对 spec:<slug> 额外取 FOR SHARE 行锁：与 specsvc.Delete 的 FOR UPDATE 互斥，
// 保证「保存渠道」与「删除规格」不会交错出一个指向已删规格的渠道。
// 未在事务里时这条锁随语句结束释放，无副作用。
func AdapterResolvable(gdb *gorm.DB, adapterID string) bool {
	adapterID = strings.TrimSpace(adapterID)
	if adapterID == "" {
		return false
	}
	if slug, ok := specsvc.SlugOf(adapterID); ok {
		if gdb == nil {
			gdb = db.DB
		}
		var row model.AdapterSpec
		err := gdb.Clauses(clause.Locking{Strength: "SHARE"}).
			Select("id").
			Where("slug = ? AND status = ?", slug, model.SpecStatusEnabled).
			Limit(1).Find(&row).Error
		return err == nil && row.ID != 0
	}
	return relay.CanResolve(adapterID)
}
