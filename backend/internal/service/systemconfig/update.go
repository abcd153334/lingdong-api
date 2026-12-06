package systemconfig

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/groupcfg"
	"lingdong-api/internal/pkg/uploadcfg"
	"lingdong-api/internal/service/audit"
	"lingdong-api/internal/service/configsync"
	"lingdong-api/internal/service/pricing"
	"lingdong-api/internal/service/storage"
)

// Update 保存配置：键集白名单 → 敏感字段还原 → 逐键语义校验 → 单事务落库 → 热更新 → 审计。
// values 为「键 → JSON 值」的扁平映射；未出现的键保持原值。
func Update(ctx context.Context, gdb *gorm.DB, adminID uint64, values map[string]json.RawMessage) error {
	if len(values) == 0 {
		return errs.InvalidParam
	}
	prev := conf.System().All()

	// ① 键集白名单 + 敏感字段还原
	next := make(map[string]json.RawMessage, len(values))
	for k, raw := range values {
		if !keySet[k] {
			return errs.InvalidParam
		}
		v, err := decode(raw)
		if err != nil {
			return errs.InvalidParam
		}
		var prevV any
		if p, ok := prev[k]; ok {
			prevV, _ = decode(p)
		}
		restored, rerr := restoreSensitive(v, prevV, k)
		if rerr != nil {
			return rerr
		}
		merged, err := json.Marshal(restored)
		if err != nil {
			return errs.InvalidParam
		}
		next[k] = merged
	}

	// ② 逐键语义校验
	// 旧客户端保存计费页签时只提交裸整数（不认识 storage_mb/retention_days）。
	// 在落库前把合计结果归一成对象，并保留已有分组的存储字段，避免静默清零。
	if raw, ok := next["group_discount"]; ok {
		merged, err := groupcfg.NormalizeSubmission(raw, prev["group_discount"])
		if err != nil {
			return errs.InvalidParam.WithMessage(err.Error())
		}
		next["group_discount"] = merged
	}
	if err := validate(ctx, gdb, adminID, next, prev); err != nil {
		return err
	}

	// ③ 凭据封印：**只有落库用密文，内存镜像仍放明文**。
	//
	// 内存必须是明文：configsync 每轮用 db.LoadSystemConfig 整表重载，只要装载侧解封、
	// 写入侧封印两头对齐，镜像里就永远是明文；漏掉任何一头，都会出现
	// 「配置页显示正常、几十秒后所有云端写入开始 401 / 回调验签全失败」——
	// 因为镜像里躺的是密文，被当成密钥发去了上游。
	//
	// 哪些键要封由 storage.SecretConfigKeys() 决定（云存储后端 + 支付渠道），
	// 这里不写死键名：写死的那一刻就注定了「新加的凭据配置忘了封印」。
	stored := next
	copied := false
	for _, key := range storage.SecretConfigKeys() {
		raw, ok := next[key]
		if !ok {
			continue
		}
		sealed, failed, err := storage.SealSecrets(key, raw)
		if err != nil {
			return errs.InvalidParam.WithMessage("配置格式不合法，无法保存")
		}
		// 加密失败时字段已被置空（绝不落明文），照常保存等于把凭据清空 ——
		// 必须中止，并点明是主密钥/运行环境的问题，而不是让运营去猜。
		if len(failed) > 0 {
			return errs.Internal.WithMessage(
				"凭据加密失败，本次配置未保存（请检查 APP_ENCRYPTION_KEY 与服务运行环境）")
		}
		// 逐字节比较而不是无条件复制：封印对已是密文的输入是幂等的，
		// 但 map 键序不保证，重排过的同值也会被判定为「变了」。只在真需要时才复制整表。
		if string(sealed) != string(raw) {
			if !copied {
				stored = make(map[string]json.RawMessage, len(next))
				for k, v := range next {
					stored[k] = v
				}
				copied = true
			}
			stored[key] = sealed
		}
	}

	// ④ 落库：单事务 upsert。任一键失败整次回滚 —— 配置是「一整套口径」，
	// 半份落库（比如币种写进去了、汇率没写）比整次失败难查得多。
	now := time.Now()
	err := gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for k, v := range stored {
			row := model.SystemConfig{Key: k, Value: model.JSON(v), UpdatedAt: now}
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "key"}},
				DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"}),
			}).Create(&row).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	changed := make([]string, 0, len(next))
	for k := range next {
		changed = append(changed, k)
	}
	sort.Strings(changed)

	// ⑤ 热更新：SetMany 在同一把写锁内写完整包，随后一次性通知订阅者。
	// 逐个 Set 会留下「币种已改成 USD、汇率还是人民币」的真实窗口，此刻任何一次
	// 冻结都会把错误口径写进快照，事后无法复现也无法追溯。
	conf.System().SetMany(next)
	// 请求体门带 3 秒缓存（热路径不解析配置）：保存后立刻失效，
	// 免得「刚把上限调大、下一个请求仍被旧门拦」被当成配置没生效。
	uploadcfg.ResetCapCache()

	// ⑥ 多副本同步 + 定价缓存失效（pub/sub 实时；30s 轮询兜底）
	configsync.NotifySystem(changed)
	billDiff := billingSwitchDiff(next, prev)
	if billDiff != nil || anyRepriceKey(changed) {
		pricing.InvalidatePricingCache()
	}

	// ⑦ 审计：一条汇总（含币种切换前后值）+ 每个受影响的域各一条子动作
	detail := map[string]any{"keys": changed}
	for k, v := range billDiff {
		detail[k] = v
	}
	audit.RecordOrWarn(gdb, adminID, audit.ActionConfigUpdate, "system_config", "", detail)
	for _, k := range changed {
		if act, ok := auditByKey[k]; ok {
			audit.RecordOrWarn(gdb, adminID, act, "system_config", k, map[string]any{"key": k})
		}
	}
	return nil
}
