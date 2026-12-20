package app

// 应用品牌法律文档与「关于我们」正文。
//
// 单一真相源：
//   - 文档 key / 标题 / 默认模板只在本文件声明；
//   - apps 表只存「自定义正文」，空串表示使用本文件默认模板；
//   - 公开面由 DocsOf 投影，管理端由 AdminBrandDocOf 投影。
//
// 默认模板使用 {{app_name}} 占位符，投影时替换为应用展示名；模板不写版本号/
// 生效日，避免与客户端 packages/shared/src/legal/meta.ts 形成双真相源。

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"

	"lingdong-api/internal/model"
)

// BrandDocKey 是文档标识（白名单）。
type BrandDocKey string

const (
	BrandDocTerms      BrandDocKey = "terms"
	BrandDocPrivacy    BrandDocKey = "privacy"
	BrandDocRecharge   BrandDocKey = "recharge"
	BrandDocDisclaimer BrandDocKey = "disclaimer"
	BrandDocAbout      BrandDocKey = "about"
)

// MaxBrandDocRunes 是单份正文上限（按字符计）。
const MaxBrandDocRunes = 20000

var brandDocOrder = []BrandDocKey{
	BrandDocTerms, BrandDocPrivacy, BrandDocRecharge, BrandDocDisclaimer, BrandDocAbout,
}

var brandDocTitles = map[BrandDocKey]string{
	BrandDocTerms:      "用户协议",
	BrandDocPrivacy:    "隐私政策",
	BrandDocRecharge:   "充值服务协议",
	BrandDocDisclaimer: "免责声明",
	BrandDocAbout:      "关于我们",
}

var brandDocColumns = map[BrandDocKey]string{
	BrandDocTerms:      "legal_terms",
	BrandDocPrivacy:    "legal_privacy",
	BrandDocRecharge:   "legal_recharge",
	BrandDocDisclaimer: "legal_disclaimer",
	BrandDocAbout:      "about_content",
}

// BrandDocInputError 是文档 key/正文校验错误（controller 映射为 400 invalid_param）。
type BrandDocInputError struct{ Message string }

func (e *BrandDocInputError) Error() string { return e.Message }

// ErrBrandDocKey 是未知文档标识哨兵。
var ErrBrandDocKey = errors.New("app: 文档标识不合法")

// BrandDocKeys 返回固定顺序的文档 key 列表。
func BrandDocKeys() []BrandDocKey {
	out := make([]BrandDocKey, len(brandDocOrder))
	copy(out, brandDocOrder)
	return out
}

// BrandDocTitle 返回文档标题；未知 key 返回 false。
func BrandDocTitle(key string) (string, bool) {
	k := BrandDocKey(strings.TrimSpace(key))
	title, ok := brandDocTitles[k]
	return title, ok
}

func canonicalBrandDocKey(raw string) (BrandDocKey, bool) {
	k := BrandDocKey(strings.TrimSpace(raw))
	_, ok := brandDocTitles[k]
	return k, ok
}

// BrandDocSummary 是管理台品牌页签 5 个按钮的轻量摘要。
type BrandDocSummary struct {
	Key       string `json:"key"`
	Title     string `json:"title"`
	IsDefault bool   `json:"is_default"`
}

// AdminBrandDocView 是管理端文档编辑抽屉的返回体。
type AdminBrandDocView struct {
	Key            string `json:"key"`
	Title          string `json:"title"`
	Content        string `json:"content"`
	IsDefault      bool   `json:"is_default"`
	DefaultContent string `json:"default_content"`
}

// DocsView 是公开 GET /api/apps/{slug}/docs 的返回体。
type DocsView struct {
	Docs []DocView `json:"docs"`
}

// DocView 是单份公开文档。
type DocView struct {
	Key     string `json:"key"`
	Title   string `json:"title"`
	Content string `json:"content"`
}

// BrandDocSummariesOf 返回固定顺序的文档摘要（不读取正文）。
func BrandDocSummariesOf(a *model.App) []BrandDocSummary {
	out := make([]BrandDocSummary, 0, len(brandDocOrder))
	for _, key := range brandDocOrder {
		out = append(out, BrandDocSummary{
			Key:       string(key),
			Title:     brandDocTitles[key],
			IsDefault: customBrandDocContent(a, key) == "",
		})
	}
	return out
}

func customBrandDocContent(a *model.App, key BrandDocKey) string {
	if a == nil {
		return ""
	}
	switch key {
	case BrandDocTerms:
		return strings.TrimSpace(a.LegalTerms)
	case BrandDocPrivacy:
		return strings.TrimSpace(a.LegalPrivacy)
	case BrandDocRecharge:
		return strings.TrimSpace(a.LegalRecharge)
	case BrandDocDisclaimer:
		return strings.TrimSpace(a.LegalDisclaimer)
	case BrandDocAbout:
		return strings.TrimSpace(a.AboutContent)
	default:
		return ""
	}
}

func defaultBrandDocTemplate(key BrandDocKey) string {
	switch key {
	case BrandDocTerms:
		return defaultTermsTemplate
	case BrandDocPrivacy:
		return defaultPrivacyTemplate
	case BrandDocRecharge:
		return defaultRechargeTemplate
	case BrandDocDisclaimer:
		return defaultDisclaimerTemplate
	case BrandDocAbout:
		return defaultAboutTemplate
	default:
		return ""
	}
}

// DefaultBrandDocContent 返回替换 {{app_name}} 后的默认模板。
func DefaultBrandDocContent(a *model.App, key BrandDocKey) string {
	name := ""
	if a != nil {
		name = DisplayNameOf(a)
	}
	return strings.ReplaceAll(defaultBrandDocTemplate(key), "{{app_name}}", name)
}

// EffectiveBrandDocContent 返回生效正文：自定义非空优先，否则默认模板。
func EffectiveBrandDocContent(a *model.App, key BrandDocKey) string {
	if custom := customBrandDocContent(a, key); custom != "" {
		return custom
	}
	return DefaultBrandDocContent(a, key)
}

// AdminBrandDocOf 组装管理端文档视图；未知 key 返回 BrandDocInputError。
func AdminBrandDocOf(a *model.App, rawKey string) (AdminBrandDocView, error) {
	key, ok := canonicalBrandDocKey(rawKey)
	if !ok {
		return AdminBrandDocView{}, &BrandDocInputError{Message: "文档标识不合法"}
	}
	defaultContent := DefaultBrandDocContent(a, key)
	custom := customBrandDocContent(a, key)
	content := defaultContent
	if custom != "" {
		content = custom
	}
	return AdminBrandDocView{
		Key:            string(key),
		Title:          brandDocTitles[key],
		Content:        content,
		IsDefault:      custom == "",
		DefaultContent: defaultContent,
	}, nil
}

// NormalizeBrandDoc 校验并归一化文档 key 与正文。
// 返回归一化后的 key、trim 后的正文、字段级错误文案（"" = 通过）。
func NormalizeBrandDoc(rawKey, content string) (BrandDocKey, string, string) {
	key, ok := canonicalBrandDocKey(rawKey)
	if !ok {
		return "", "", "文档标识不合法"
	}
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return key, "", "文档正文不能为空"
	}
	if utf8.RuneCountInString(trimmed) > MaxBrandDocRunes {
		return key, "", "文档正文不超过 20000 个字符"
	}
	return key, trimmed, ""
}

// SaveBrandDoc 保存单份自定义正文，返回更新后的应用行。
func SaveBrandDoc(ctx context.Context, gdb *gorm.DB, appID uint64, rawKey, content string) (*model.App, error) {
	key, normalized, msg := NormalizeBrandDoc(rawKey, content)
	if msg != "" {
		return nil, &BrandDocInputError{Message: msg}
	}
	col, ok := brandDocColumns[key]
	if !ok {
		return nil, ErrBrandDocKey
	}
	res := gdb.WithContext(ctx).Model(&model.App{}).Where("id = ?", appID).Update(col, normalized)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		var n int64
		if err := gdb.WithContext(ctx).Model(&model.App{}).Where("id = ?", appID).Count(&n).Error; err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, ErrNotFound
		}
	}
	return Get(ctx, gdb, appID)
}

// ResetBrandDoc 清空自定义正文（恢复默认模板），返回更新后的应用行。
func ResetBrandDoc(ctx context.Context, gdb *gorm.DB, appID uint64, rawKey string) (*model.App, error) {
	key, ok := canonicalBrandDocKey(rawKey)
	if !ok {
		return nil, &BrandDocInputError{Message: "文档标识不合法"}
	}
	col, ok := brandDocColumns[key]
	if !ok {
		return nil, ErrBrandDocKey
	}
	res := gdb.WithContext(ctx).Model(&model.App{}).Where("id = ?", appID).Update(col, "")
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		var n int64
		if err := gdb.WithContext(ctx).Model(&model.App{}).Where("id = ?", appID).Count(&n).Error; err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, ErrNotFound
		}
	}
	return Get(ctx, gdb, appID)
}

// DocsOf 读取应用五份生效文档（公开面）。按 app_id 单独查 5 个正文列，
// 不依赖公开面快照（快照已 Omit 这些长文本列）。
func DocsOf(ctx context.Context, gdb *gorm.DB, appID uint64) (DocsView, error) {
	var a model.App
	err := gdb.WithContext(ctx).
		Select("id", "name", "display_name", "legal_terms", "legal_privacy", "legal_recharge", "legal_disclaimer", "about_content").
		Where("id = ?", appID).Take(&a).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return DocsView{}, ErrNotFound
	}
	if err != nil {
		return DocsView{}, err
	}
	out := DocsView{Docs: make([]DocView, 0, len(brandDocOrder))}
	for _, key := range brandDocOrder {
		out.Docs = append(out.Docs, DocView{
			Key:     string(key),
			Title:   brandDocTitles[key],
			Content: EffectiveBrandDocContent(&a, key),
		})
	}
	return out, nil
}

const defaultTermsTemplate = `欢迎使用 {{app_name}}（以下简称「本产品」）。请仔细阅读并同意《用户协议》《隐私政策》《充值服务协议》与《免责声明》。您安装、登录或使用本产品，即表示已阅读并同意上述全部文档；若不同意，请停止使用。

## 1. 接受与适用范围

- 本协议是您与本产品之间关于客户端及关联云端服务的法律协议。
- 本协议与《隐私政策》《充值服务协议》《免责声明》共同构成完整约定；就特定事项存在专门约定时，以专门文档为准。
- 若您不同意本协议任何条款，请停止安装或使用本产品。

## 2. 服务性质

- 本产品为内容创作编排工具；文本、图像、视频、音频等 AI 生成能力可能由您自行配置或平台接入的第三方服务执行。
- 云端模型按页面展示的计费口径结算；我们不对第三方平台的响应速度、内容审核结果或账号状态作担保。

## 3. 账号注册、登录与安全

- 您应使用合法注册的账号登录云端服务；账号仅供本人使用，不得出租、出借、转让或用于未授权商业再分发。
- 您应妥善保管账号、密码与验证码，并对账号下的操作负责；发现异常请立即修改密码或联系我们。
- 您可以停止使用并申请注销账号；注销后云端数据按《隐私政策》处理，本地项目文件与素材由您自行保管。

## 4. 用户内容与版权

- 您对输入本产品的全部内容拥有合法权利或已取得必要授权，并保证不侵犯他人合法权益。
- 使用改编、二创等功能时，您须真实确认拥有相应版权或改编权；虚假确认导致的后果由您承担。
- 您对上传至云端服务的素材合法性负责；我们仅为实现功能而处理，不意味着对内容合法性的认可。

## 5. 禁止行为

- 不得制作、复制、发布、传播违反法律法规或公序良俗的内容。
- 不得利用深度合成技术伪造他人肖像、声音用于欺诈、骚扰、诽谤或未授权商业用途。
- 不得对本产品或关联系统进行反向工程、恶意爬取、攻击、干扰正常运行，或规避鉴权、计费与合规机制。

## 6. AI 生成内容标识与对外发布

- 依据相关法律法规，您通过本产品生成并对外发布的内容，应显著标明「AI 生成」或法律法规要求的其他标识。
- 本产品不保证导出文件或第三方服务返回结果自带显式或隐式标识；您不得故意移除、篡改已添加的合规标识。
- 您须自行确保发布行为符合各平台社区规范及当地法律法规。

## 7. 第三方服务与密钥

- 您配置第三方 AI 服务时，须同时遵守该平台用户协议与隐私政策；API Key 等凭证由您妥善保管。
- 我们不对第三方 API 的变更、停服、限流或内容策略调整负责。

## 8. 知识产权

- 本产品及相关文档、界面设计、内置模板等的知识产权归权利人所有；未经授权不得复制、修改、传播或用于衍生产品。
- 在遵守本协议及法律的前提下，您对合法输入并生成的内容享有相应权利；AI 输出可能与他人作品相同或相似，您应自行核实。

## 9. 费用与充值

- 云端模型与增值服务按页面展示的价格与计费口径结算；充值、赠送、退款、发票等规则以《充值服务协议》为准。
- 您应在支付前确认金额、套餐与支付方式；支付成功后额度入账，具体到账时间以支付渠道回调为准。

## 10. 隐私保护

- 我们按照《隐私政策》处理您的个人信息；请在使用前阅读并理解该政策。
- 本地项目文件、素材与生成记录默认保存在您的设备；仅在实现云端功能时按需上传。

## 11. 未成年人

- 若您为未成年人，应在监护人同意与指导下使用本产品；监护人应对未成年人的使用行为负责。
- 本产品不向未成年人提供与其年龄不相适应的付费或生成服务。

## 12. 违约处理

- 若您违反本协议，我们有权采取警告、限制功能、暂停或终止账号服务、拒绝处理相关内容等措施，并依法向主管部门报告。
- 我们有权保存与违约行为有关的必要日志与记录，用于合规处置与维权。

## 13. 协议变更与争议解决

- 我们可更新本协议并在软件内公示；更新后继续使用视为接受。若您不同意更新，应停止使用本产品。
- 本协议适用中华人民共和国法律（不含冲突法）。因本协议引起的争议，由有管辖权的人民法院管辖。`

const defaultPrivacyTemplate = `我们深知个人信息对您的重要性。本政策说明 {{app_name}} 如何收集、使用、存储、共享和保护您的个人信息，以及您享有的权利。请在使用前仔细阅读。

## 1. 适用范围与定义

- 本政策适用于 {{app_name}} 客户端及关联云端服务。
- 个人信息指以电子或其他方式记录的与已识别或可识别的自然人有关的各种信息。

## 2. 我们收集的信息

- 账号信息：用户名、加密存储的密码、角色与分组、余额与订单记录。
- 联系方式与资料：您主动填写的邮箱、手机号与上传的头像。
- 生成与上传内容：为完成云端生成而提交的提示词、参考素材与生成记录。
- 设备与日志：设备型号、操作系统、客户端版本、IP 地址、操作日志与错误日志。
- 支付信息：订单号、金额、支付方式与支付状态；我们不保存银行卡号或支付密码。

## 3. 信息的使用目的

- 提供登录、账号安全、权益校验、计费与充值服务。
- 完成云端模型调用、素材处理、任务排队与结果回传。
- 保障服务安全、排查故障、防止欺诈与滥用。
- 在取得同意或法律允许的范围内改进产品体验。

## 4. 本地存储与安全

- 登录凭证由主进程通过系统安全存储加密保存在本机，渲染页面不可读取。
- 项目文件、素材与生成记录默认保存在本地；除实现云端功能所必需外，我们不会主动上传。
- 云端传输采用 HTTPS 等安全措施；但互联网环境不存在绝对安全，请妥善保管账号与设备。

## 5. 共享、委托处理与第三方服务

- 为完成支付，我们会向支付渠道提供订单号与金额等必要信息。
- 为完成云端生成，我们可能将您提交的提示词与参考素材发送至您选择或平台配置的模型服务商。
- 我们不会出售您的个人信息；除法律要求或取得您的同意外，不会向无关第三方提供。

## 6. 保存期限与删除

- 我们在实现服务目的所必需的最短期限内保存您的个人信息，法律法规另有规定的除外。
- 您注销账号后，我们将按法律要求删除或匿名化处理您的个人信息，法律要求保留的除外。

## 7. 您的权利

- 您有权查询、更正、复制、删除您的个人信息，或撤回授权、注销账号。
- 您可通过本政策末尾的联系方式联系我们；我们将在合理期限内响应。

## 8. 未成年人保护

- 我们重视未成年人个人信息保护；若您为未成年人，请在监护人同意与指导下使用本产品。
- 我们不会主动收集不满十四周岁儿童的个人信息；如发现误收集，将尽快删除。

## 9. 政策更新

- 本政策可能随业务或法律变化更新，我们会在软件内公示更新后的版本。
- 重大变更会以显著方式提示；继续使用即表示同意更新后的政策。

## 10. 联系我们

- 如您对本政策或个人信息处理有疑问、意见或投诉，请通过应用内「更多」浮层中的联系方式与我们联系。`

const defaultRechargeTemplate = `本协议是您与 {{app_name}} 之间关于充值、余额与增值服务使用的约定。请在下单前仔细阅读。

## 1. 服务说明

- 充值服务用于购买平台提供的云端模型调用额度及增值服务。
- 页面展示的套餐、价格、赠送额度与计费口径构成交易条件；请以支付前页面展示为准。

## 2. 充值方式与到账

- 您可通过平台支持的支付渠道完成支付；支付成功后额度按页面约定入账。
- 到账时间以支付渠道回调与系统处理为准；如遇延迟，请先保留支付凭证并联系我们。
- 您应确保支付账户合法且有权进行支付；因支付账户问题导致的损失由您自行承担。

## 3. 赠送与优惠

- 赠送额度、优惠活动按活动页面规则执行，可能设有有效期、适用范围与使用限制。
- 赠送额度通常不可提现、不可转让；具体以活动规则为准。

## 4. 退款与异常处理

- 充值额度属于虚拟服务，已消费部分不支持退款；未消费部分按法律法规及平台规则处理。
- 如发生重复扣款、支付成功未到账等异常，请在合理期限内联系客服并提供订单号与支付凭证。
- 经核实确需退款的，按原支付渠道退回；到账时间以支付渠道为准。

## 5. 发票

- 如需发票，请按平台页面指引提交申请；发票内容与金额以实际支付及法律要求为准。

## 6. 账号与安全

- 您应妥善保管账号与支付信息；因账号泄露或转借导致的损失由您承担。
- 如发现异常扣款或账号异常，请立即修改密码并联系我们。

## 7. 协议变更

- 我们可能根据业务与法律要求更新本协议，并在软件内公示。
- 更新后继续使用充值服务即表示接受更新后的协议。`

const defaultDisclaimerTemplate = `请在使用 {{app_name}} 前仔细阅读本免责声明。

## 1. AI 生成内容风险

- AI 生成结果具有不确定性与随机性，可能存在不准确、不完整、与事实不符或与他人作品相似的情况。
- 您应自行核实生成内容的真实性、合法性与适用性，并承担使用该内容的相应责任。

## 2. 第三方服务风险

- 本产品可能接入或允许您配置第三方 AI、存储、支付等服务；第三方服务的可用性、响应速度、内容策略与合规性由该第三方负责。
- 因第三方服务变更、停服、限流、审核或数据问题导致的损失，我们按法律允许的范围不承担责任。

## 3. 版权与合规责任

- 您应确保输入内容与生成内容的使用不侵犯他人著作权、商标权、肖像权、声音权、隐私权等合法权益。
- 您对外发布生成内容时，应遵守法律法规关于 AI 生成内容标识的要求及各平台社区规范。

## 4. 不可抗力

- 因自然灾害、网络故障、电力故障、政府行为、黑客攻击等不可抗力或非我们可控原因导致服务中断或数据受损的，我们在法律允许范围内不承担责任。

## 5. 责任限制

- 在法律允许的最大范围内，我们对因使用或无法使用本产品产生的间接损失、附带损失或预期利益损失不承担责任。
- 本免责声明不排除或限制依法不得排除或限制的责任。

## 6. 其他

- 本免责声明与《用户协议》《隐私政策》《充值服务协议》共同适用；未尽事宜以相关法律及上述文档为准。
- 如您对本声明有疑问，请通过应用内「更多」浮层中的联系方式与我们联系。`

const defaultAboutTemplate = `## 关于 {{app_name}}

{{app_name}} 是一款面向内容创作者的 AI 创作与视频制作工具，致力于把创意构思、素材整理、分镜编排与生成能力整合在统一工作台中。

## 主要能力

- 项目与素材管理：本地与云端项目、素材库与灵感内容管理。
- AI 创作：文本、图像、视频、音频等多模态模型的统一接入与编排。
- 内容生产：分镜、画布、剪辑与导出等创作流程支持。

## 联系我们

如您有商务合作、技术支持或产品建议，可通过应用内「更多」浮层中展示的联系方式与我们取得联系。`
