package channel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"gorm.io/gorm"

	"lingdong-api/internal/assets/brandicon"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/channelkeys"
	"lingdong-api/internal/pkg/netguard"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/relay/adapters"
	iconsvc "lingdong-api/internal/service/icon"
	"lingdong-api/internal/service/pricing"
)

// normalize 归一所有自由文本字段，并把密钥池收敛成「可直接落库」的形态。
//
// 密钥的三件事（逐条归一、去重、容量）必须在这里做完，而且**顺序固定**：
//  1. 归一在去重之前 —— `" sk-a"` 与 `"sk-a"` 只有 trim 后才相等；
//  2. 去重在校验容量之前 —— 反过来的话「101 行里有 2 行重复」会被误判超限。
//
// 放这里而不是 validateWith：validate 是值接收者（`r Req`），改不了 r.Keys，
// 而这三个动作都会改写池子本身。
func (r *Req) normalize() error {
	r.Name = strings.TrimSpace(r.Name)
	r.AdapterID = strings.TrimSpace(r.AdapterID)
	r.BaseURL = strings.TrimSpace(r.BaseURL)
	if r.Icon != nil {
		v := strings.TrimSpace(*r.Icon)
		r.Icon = &v
	}
	if r.Website != nil {
		v := strings.TrimSpace(*r.Website)
		r.Website = &v
	}
	if r.MultiKeyMode == "" {
		r.MultiKeyMode = ModeRandom
	}
	r.Groups = trimAll(r.Groups)
	r.Keys = dropEmpty(trimAll(r.Keys))
	for i, k := range r.Keys {
		norm, err := channelkeys.NormalizeKey(k)
		if err != nil {
			return fmt.Errorf("channel: 第 %d 个密钥：%w", i+1, err)
		}
		r.Keys[i] = norm
	}
	r.Keys, _ = channelkeys.Dedupe(r.Keys)
	if len(r.Keys) > channelkeys.MaxKeysPerChannel {
		return fmt.Errorf("channel: 密钥池最多 %d 把，当前 %d 把",
			channelkeys.MaxKeysPerChannel, len(r.Keys))
	}
	return nil
}

// resolveIcon 校验并归一图标 token（nil 保持 nil = 不修改）。
//
// 走 icon.Validate 而不是 brandicon.Normalize：后者只看形状，放行一个对象已被
// 清理的 upload:<ulid>，结果是「保存成功、对外 404」。三处写路径（模型/渠道/
// 供应商）共用同一个入口，才不会出现「管理台存得进、AI 提案存不进」这种分叉。
//
// ErrNotFound 与形状错误对外同为 ErrIconInvalid：用户视角的答案都是「重选一张」。
func (r *Req) resolveIcon(ctx context.Context) error {
	if r.Icon == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	v, err := iconsvc.Validate(ctx, *r.Icon)
	if err != nil {
		if errors.Is(err, brandicon.ErrInvalid) || errors.Is(err, iconsvc.ErrNotFound) {
			return ErrIconInvalid
		}
		return err
	}
	r.Icon = &v
	return nil
}

// iconValue 取 Req 的图标值（nil 视为空串，供新建用）。
func iconValue(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// stringValue 取可选字符串的落库值（nil 视为空串，供新建用）。
func stringValue(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// configuredGroups 读取当前**实际配置**的分组折扣表（与计费侧同一真相源）。
//
// 返回 nil 表示「无真相源可比对」（配置未加载或 JSON 损坏），调用方据此跳过校验，
// 而不是把渠道判成非法——配置故障不该表现成「渠道保存不了」。
func configuredGroups() map[string]int64 { return pricing.ConfiguredGroupDiscounts() }

func (r Req) validate(isCreate bool) error { return r.validateWith(db.DB, isCreate) }

// validateWith 用指定连接做校验。
//
// 为什么要传 gdb：`adapter_id` 必须命中注册表，而规格渠道（spec:<slug>）在
// 同一事务里刚建、尚未提交时，relay 的解析器（查 db.DB）是看不见它的。
// 提案试跑与"建规格 + 立刻建渠道"都发生在同一事务里，用全局连接会误判成
// "适配器不存在"。
func (r Req) validateWith(gdb *gorm.DB, isCreate bool) error {
	if r.Name == "" || len([]rune(r.Name)) > 64 {
		return errors.New("channel: 渠道名称必填且不超过 64 字")
	}
	if !adapterIDPattern.MatchString(r.AdapterID) {
		return errors.New("channel: 适配器标识不合法")
	}
	// 适配器必须在保存期就命中注册表。
	//
	// 只校验格式（正则）是不够的：`builtin:openai` 这种写法格式合法但从未注册，
	// 保存后管理台显示"启用"，而每次选路 GetAdapter 都失败 → 该渠道的每个调用
	// 都是 503。这类配置错误无法在运行期自愈，只能在这里拦。
	if !AdapterResolvable(gdb, r.AdapterID) {
		return &relay.ConfigError{
			Field: "adapter_id",
			Msg:   "适配器不存在或未启用：" + r.AdapterID,
		}
	}
	// 出站地址统一走 netguard：拒非 http(s)、拒内嵌凭据、拒私网/回环（自建上游需 LD_UPSTREAM_ALLOW_PRIVATE=1）。
	if err := netguard.ValidateURL(r.BaseURL, netguard.PolicyFromEnv()); err != nil {
		return errors.New("channel: Base URL 不合法（需为 http/https 公网地址；自建内网需开启 LD_UPSTREAM_ALLOW_PRIVATE）")
	}
	// Base URL 的新校验只对「新建 / 本次真的改了 Base URL」生效：
	// 存量渠道可能因为历史原因带着 ?# 或完整接口路径，不能因为改个名字就锁死保存。
	if isCreate || r.baseURLChanged {
		if err := validateBaseURLNew(r.BaseURL); err != nil {
			return err
		}
	}
	// 官网是**展示链接**，不是出站地址：不能走 netguard（它会拒私网/回环），
	// 但必须拦住 javascript:/data: 这类可执行 scheme 与带凭据的 URL。
	if err := validateWebsite(r.Website); err != nil {
		return err
	}
	if r.MultiKeyMode != ModePolling && r.MultiKeyMode != ModeRandom {
		return errors.New("channel: 多密钥调度模式不合法")
	}
	if len(r.Groups) == 0 {
		return errors.New("channel: 至少选择一个可用分组")
	}
	// 分组必须真的存在于 group_discount：选路按「模型分组 ∩ 渠道分组」命中折扣，
	// 存进一个不存在的分组名不会有任何报错，但这个渠道**永远不会被选中**——
	// 管理台显示「启用」，调用方却一直 503，是排障成本最高的一类配置错误。
	// 配置未加载（单测/极早期启动）时跳过：那时没有可比对的真相源，不该拦保存。
	if known := configuredGroups(); known != nil {
		for _, g := range r.Groups {
			if g == "" {
				return errors.New("channel: 分组名不能为空")
			}
			if _, ok := known[g]; !ok {
				return fmt.Errorf("channel: 分组 %q 不存在，请先在系统配置的分组折扣（group_discount）中添加", g)
			}
		}
	}
	if r.Weight < 0 || r.Priority < 1 || r.RPMLimit < 0 || r.MaxConcurrency < 0 {
		return errors.New("channel: 数值字段不合法（权重≥0、优先级≥1、上限≥0）")
	}
	if isCreate && len(r.Keys) == 0 && !r.allowEmptyKeys {
		return errors.New("channel: 新建渠道至少填 1 个密钥")
	}
	// 声明式配置必须在保存期校验完：留到运行期会被记成渠道失败（可能自动熔断），
	// 而 JSONB 存进去不解析就永远不会报错，直到第一个真实请求。
	if len(r.AdapterConfig) > 0 {
		cfg, err := relay.ParseAdapterConfig(r.AdapterConfig)
		if err != nil {
			return err
		}
		if !cfg.IsZero() && !relay.SupportsDeclarativeConfig(r.AdapterID) {
			return &relay.ConfigError{
				Field: "adapter_config",
				Msg:   "适配器 " + r.AdapterID + " 不使用渠道级声明式配置（插件渠道请在插件清单里声明鉴权头与允许域名）",
			}
		}
	}
	// 私有配置同理：保存期必须校验完，否则"存进去了但没人读"或"第一次真实请求才报错"。
	if len(r.AdapterOptions) > 0 && !isClearingJSON(r.AdapterOptions) {
		if !relay.SupportsAdapterOptions(r.AdapterID) {
			return &relay.ConfigError{
				Scope: "渠道适配器配置错误",
				Field: "adapter_options",
				Msg:   "适配器 " + r.AdapterID + " 不使用渠道私有配置",
			}
		}
		if err := relay.ValidateAdapterOptions(r.AdapterID, r.AdapterOptions); err != nil {
			return err
		}
	}
	return nil
}

// validateWebsite 校验「上游官网」这个展示用链接。
//
// 与 BaseURL 的校验刻意不同：
//   - 不能走 netguard —— 它拒私网/回环，而官网可能是内网控制台；
//   - 不要求是 origin —— 官网允许带路径（/product/ark）与查询参数；
//   - 必须拦 javascript:/data:（scheme 白名单）与 userinfo（https://user:pass@host）。
func validateWebsite(raw *string) error {
	if raw == nil {
		return nil
	}
	s := strings.TrimSpace(*raw)
	if s == "" {
		return nil
	}
	if len(s) > 512 {
		return errors.New("channel: 官网链接不能超过 512 个字符")
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("channel: 官网链接需为 http/https 地址")
	}
	if u.User != nil {
		return errors.New("channel: 官网链接不能包含用户名或密码")
	}
	return nil
}

// effectiveWebsite 是「这条渠道的有效官网」的唯一判定：自己配置的优先，否则回落适配器默认。
func effectiveWebsite(c *model.Channel) string {
	if s := strings.TrimSpace(c.Website); s != "" {
		return s
	}
	return WebsiteFor(c.AdapterID, c.BaseURL)
}

// WebsiteFor 返回「渠道没有单独配置官网」时的默认官网。
//
// 唯一回落规则（展示、回填、出厂导出三处共用）：
//  1. 适配器默认（adapters.Meta.Website）；
//  2. openai 是协议适配器，官网由 base_url 的 host 决定；
//  3. 其余返回空（前端不渲染跳转按钮）。
func WebsiteFor(adapterID, baseURL string) string {
	if s := adapters.WebsiteOf(adapterID); s != "" {
		return s
	}
	if adapterID == "openai" {
		switch baseHost(baseURL) {
		case "api.deepseek.com":
			return "https://www.deepseek.com"
		case "api.openai.com":
			return "https://openai.com"
		}
	}
	return ""
}

// baseHost 取 Base URL 的 host（小写，不含端口/userinfo）。
func baseHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// NormalizeBaseURL 把 Base URL 归一成可比较的形态：
// scheme/host 小写、去默认端口、去尾部斜杠、丢 query/fragment。
//
// 用途只有「判断两条渠道是不是同一个上游」（出厂预设匹配、导出分组、回填）。
// 不能用于出站请求：它是有损的（路径尾斜杠被去掉）。
// 无法解析时返回 ""，调用方必须把它当成「不可匹配」而不是「空字符串匹配」。
func NormalizeBaseURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	u.Scheme = strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Host)
	if (u.Scheme == "http" && strings.HasSuffix(host, ":80")) ||
		(u.Scheme == "https" && strings.HasSuffix(host, ":443")) {
		host = host[:strings.LastIndex(host, ":")]
	}
	u.Host = host
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

// validateBaseURLNew 是 Base URL 的新增校验（唯一实现）。
//
// 只允许对「新建 / 本次改了 Base URL」调用：存量脏数据不能因为改个名字被锁死。
func validateBaseURLNew(raw string) error {
	if strings.ContainsAny(raw, "?#") {
		return errors.New("channel: Base URL 不能包含 ? 或 #")
	}
	if relay.BaseURLLooksLikeEndpoint(raw) {
		return errors.New("channel: Base URL 不能包含具体接口路径，请填到版本前缀（如 /v1、/api/v3）")
	}
	return nil
}

// isClearingJSON 判断原始 JSON 是否表示「清空」（null 或空对象）。
func isClearingJSON(raw json.RawMessage) bool {
	s := string(bytes.TrimSpace(raw))
	return s == "null" || s == "{}"
}

// normalizeAdapterConfig 解析校验并规范化，返回要落库的 JSONB 值（nil = 清空）。
func normalizeAdapterConfig(raw json.RawMessage, adapterID string) (model.JSON, error) {
	cfg, err := relay.ParseAdapterConfig(raw)
	if err != nil {
		return nil, err
	}
	if cfg.IsZero() {
		return nil, nil
	}
	if !relay.SupportsDeclarativeConfig(adapterID) {
		return nil, &relay.ConfigError{
			Field: "adapter_config",
			Msg:   "适配器 " + adapterID + " 不使用渠道级声明式配置（插件渠道请在插件清单里声明鉴权头与允许域名）",
		}
	}
	enc, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	return model.JSON(enc), nil
}

// normalizeAdapterOptions 解析校验并规范化适配器私有配置，返回要落库的 JSONB 值（nil = 清空）。
//
// 与 normalizeAdapterConfig 的区别：形状完全由适配器定义，这里只做「能力门禁 + 交给适配器校验」，
// 不认识任何字段——否则每接一个厂商就要改一次通用层。
func normalizeAdapterOptions(raw json.RawMessage, adapterID string) (model.JSON, error) {
	if len(bytes.TrimSpace(raw)) == 0 || isClearingJSON(raw) {
		return nil, nil
	}
	if !relay.SupportsAdapterOptions(adapterID) {
		return nil, &relay.ConfigError{
			Scope: "渠道适配器配置错误",
			Field: "adapter_options",
			Msg:   "适配器 " + adapterID + " 不使用渠道私有配置",
		}
	}
	if err := relay.ValidateAdapterOptions(adapterID, raw); err != nil {
		return nil, err
	}
	// 重新序列化：去掉多余空白/键序差异，保证落库后的字节与运行期解析结果稳定可 diff。
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, &relay.ConfigError{Scope: "渠道适配器配置错误", Field: "adapter_options", Msg: "不是合法的配置对象：" + err.Error()}
	}
	enc, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	return model.JSON(enc), nil
}
