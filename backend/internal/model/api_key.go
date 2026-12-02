package model

import (
	"time"

	"gorm.io/gorm"
)

// APIKey 对应 api_keys 表（v2.0 §4.2.2 / §4.14.1）。
// key_cipher = AES-GCM 密文；key_hash = SHA-256 索引（鉴权查找用）。
//
// 这张表同时承担两个角色，靠 Kind 区分（**不要**用 AppID>0 判别）：
//
//	kind='user'    用户在门户/开放 API 自助创建的密钥。AppID 恒为 0（"平台直连"），
//	               Scopes 恒为 NULL（它不该有权限点概念，引入"默认 scope 集"
//	               就是第二套权限语义）。对 AuthWriter 端点一律拒绝。
//	kind='hosted'  应用后端为某个用户换取的托管密钥。AppID>0 且 Scopes 非空。
//	               它归因到应用（usages.key_id -> api_keys.app_id），
//	               并且是对外写操作 **唯一** 可用的长期凭证。
//
// 为什么托管密钥不放一张独立表：`TokenAuth`（/v1 网关）与 `billing.Freeze`
// 只认这一张表。新建第二张凭证表要么让 /v1 查两张（破坏"网关零改动"），
// 要么让托管密钥不能调模型（那它就没有存在的意义）。
type APIKey struct {
	ID     uint64 `gorm:"primaryKey"`
	UserID uint64 `gorm:"index;not null"`
	// AppID：0 = 平台直连（门户自建密钥）；>0 = 某接入应用。
	// 零值合法，所以 default:0 与 Go 零值一致，不存在被替换成别的值的风险。
	AppID uint64 `gorm:"column:app_id;not null;default:0"`
	// Kind 见上方类型注释。零值会被 GORM 替换成 'user'（default 标签），
	// 这正是想要的：所有存量创建路径不传 Kind 就是普通密钥。
	Kind string `gorm:"size:16;not null;default:'user'"`
	// Scopes 只对 kind='hosted' 有意义，内容由 apicontract.HostedScopes() 派生。
	Scopes              JSON       `gorm:"type:jsonb"`
	KeyCipher           string     `gorm:"type:text;not null"`
	KeyHash             string     `gorm:"size:64;uniqueIndex;not null"`
	KeyPrefix           string     `gorm:"size:32"`
	Name                string     `gorm:"size:64"`
	Status              int16      `gorm:"not null;default:1"` // 1 启用 / 2 禁用
	// ExpiredAt 是**自建 KEY** 的显式有效期（用户自己设，到期即拒、绝不续期）。
	// 托管密钥恒 nil（2026-12-02 起永不过期，M66 已清存量值）。
	ExpiredAt           *time.Time `gorm:"type:timestamptz"`
	AmountLimit         int64      `gorm:"column:amount_limit;not null;default:0"` // 0 = 不限（唯一判定点 billing.checkKeyLimit）
	Used                int64      `gorm:"column:used;not null;default:0"`         // 已发生消费，含冻结中占用
	ModelsAllowed       JSON       `gorm:"type:jsonb"`
	ModalitiesAllowed   JSON       `gorm:"type:jsonb"`
	AllowIPs            JSON       `gorm:"type:jsonb"`
	Group               string     `gorm:"size:32;not null;default:''"`
	AllowUserQuotaQuery bool       `gorm:"not null;default:true"`
	RPMLimit            int        `gorm:"not null;default:0"`
	ConcurrencyLimit    int        `gorm:"not null;default:0"`
	ResetSecretAt       *time.Time `gorm:"type:timestamptz"`
	// LastUsedAt 最近使用时间；NULL=从未使用。唯一写点 apikey.touchKey（节流）。
	// 仅作展示与运营统计，不参与任何时效判定（托管密钥永不过期，M66 起）。
	LastUsedAt *time.Time `gorm:"type:timestamptz"`
	// DisabledReason 记录 status=2 的**成因**。
	//
	// 2026-12-02（M66）起只剩 admin_block 一种成因：闲置过期机制已整体移除，
	// 重建了 `CanRotateRecover` 的场景不存在。字段保留的原因：管理台要能区分
	// "人封的"与未来可能出现的新成因，且列上已有存量语义注释价值。
	DisabledReason string         `gorm:"size:24;not null;default:''"`
	CreatedAt      time.Time      `gorm:"type:timestamptz"`
	UpdatedAt      time.Time      `gorm:"type:timestamptz"`
	DeletedAt      gorm.DeletedAt `gorm:"index;type:timestamptz"`
}

func (APIKey) TableName() string { return "api_keys" }

// 密钥类型常量（落库值，改变即数据迁移）。
const (
	// KeyKindUser 是用户自建密钥：只读面可用，写面与密钥管理一律不可用。
	KeyKindUser = "user"
	// KeyKindHosted 是应用托管密钥：按 Scopes 允许受限写操作。
	KeyKindHosted = "hosted"
)

// IsHosted 判断是否应用托管密钥。
//
// 用方法而不是到处写 `k.Kind == model.KeyKindHosted`：判据只有一处，
// 将来加第三种类型（如"临时密钥"）时改动点在编译器能指出的地方。
func (k APIKey) IsHosted() bool { return k.Kind == KeyKindHosted }

// status=2（Disabled）的成因取值，落库在 disabled_reason。
//
// M66 起唯一合法值是 admin_block（写入点：管理台 / 强制重置止血）。
const (
	// KeyDisabledAdminBlock 是管理员动作：管理台手动封禁、账号失陷后的强制重置。
	// 语义是"人认定这把凭证不可信"，任何自助动作都不得覆盖。
	KeyDisabledAdminBlock = "admin_block"
)
