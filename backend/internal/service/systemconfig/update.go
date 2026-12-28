package systemconfig

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"sync"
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

// updateMu 让同进程内的配置保存串行：事务内已用 FOR UPDATE 串行跨实例，
// 这里再保证「提交后写内存」的顺序不会倒置（旧保存晚写覆盖新保存）。
var updateMu sync.Mutex

// Update 保存配置：键集白名单 → 读取 DB 当前明文 → 敏感字段还原 → 逐键语义校验
// → 单事务落库（密文）→ 热更新内存（明文）→ 审计。
// values 为「键 → JSON 值」的扁平映射；未出现的键保持原值。
func Update(ctx context.Context, gdb *gorm.DB, adminID uint64, values map[string]json.RawMessage) error {
	if len(values) == 0 {
		return errs.InvalidParam
	}
	updateMu.Lock()
	defer updateMu.Unlock()

	// 键集白名单先于事务校验，避免把未知键带进事务。
	for k := range values {
		if !keySet[k] {
			return errs.InvalidParam
		}
	}

	var (
		next      map[string]json.RawMessage // 明文（用于热更新内存与审计）
		stored    map[string]json.RawMessage // 密文（用于落库）
		prevPlain map[string]json.RawMessage // DB 当前明文（用于审计 diff）
	)

	err := gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// ① 事务内读取当前全表（FOR UPDATE）并解封为明文。
		// 用数据库当前值而不是内存镜像：多副本/并发保存时内存可能滞后。
		var rows []model.SystemConfig
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Find(&rows).Error; err != nil {
			return err
		}
		prev := make(map[string]json.RawMessage, len(rows))
		secretKeys := make(map[string]bool)
		for _, key := range storage.SecretConfigKeys() {
			secretKeys[key] = true
		}
		for _, r := range rows {
			raw := json.RawMessage(r.Value)
			if secretKeys[r.Key] {
				plain, _, err := storage.UnsealSecrets(r.Key, raw)
				if err == nil {
					// 解密失败的字段会被置空；后续若提交 ****** 还原，RestoreSensitive 会报原值损坏。
					raw = plain
				}
			}
			prev[r.Key] = raw
		}
		prevPlain = prev

		// ② 敏感字段还原（与 DB 当前明文对齐）。
		next = make(map[string]json.RawMessage, len(values))
		for k, raw := range values {
			v, err := decode(raw)
			if err != nil {
				return errs.InvalidParam
			}
			var prevV any
			if p, ok := prev[k]; ok {
				prevV, _ = decode(p)
			}
			restored, rerr := storage.RestoreSensitive(v, prevV, k)
			if rerr != nil {
				return errs.InvalidParam.WithMessage(rerr.Error())
			}
			merged, err := json.Marshal(restored)
			if err != nil {
				return errs.InvalidParam
			}
			next[k] = merged
		}

		// ③ 逐键语义校验（与落库同一事务；prev 使用 DB 当前明文）。
		if raw, ok := next["group_discount"]; ok {
			merged, err := groupcfg.NormalizeSubmission(raw, prev["group_discount"])
			if err != nil {
				return errs.InvalidParam.WithMessage(err.Error())
			}
			next["group_discount"] = merged
		}
		if err := validate(ctx, tx, adminID, next, prev); err != nil {
			return err
		}

		// ④ 凭据封印：落库用密文，内存镜像仍放明文。
		stored = next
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
			if len(failed) > 0 {
				return errs.Internal.WithMessage(
					"凭据加密失败，本次配置未保存（请检查 APP_ENCRYPTION_KEY 与服务运行环境）")
			}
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

		// ⑤ 落库：单事务 upsert，updated_at 使用数据库时钟避免多副本应用时钟偏差。
		var dbNow time.Time
		if err := tx.Raw("SELECT clock_timestamp()").Scan(&dbNow).Error; err != nil {
			return err
		}
		for k, v := range stored {
			row := model.SystemConfig{Key: k, Value: model.JSON(v), UpdatedAt: dbNow}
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

	// ⑥ 热更新 + 多副本同步（与模型删除清理默认配置共用同一口径）。
	syncRuntimeMemory(next, changed)

	// ⑦ 定价缓存失效（pub/sub 实时；短轮询兜底）
	billDiff := billingSwitchDiff(next, prevPlain)
	if billDiff != nil || anyRepriceKey(changed) {
		pricing.InvalidatePricingCache()
	}

	// ⑧ 审计：一条汇总（含币种切换前后值）+ 每个受影响的域各一条子动作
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

// syncRuntimeMemory 把已落库的配置同步到本机内存并广播给其它实例。
//
// Update 与模型删除后的默认配置清理共用这一条口径：SetMany 在同一把写锁内写完整包，
// 随后从 DB 读回同版本快照记录已应用版本（避免旧重载/轮询覆盖刚保存的内存），
// 复位能力缓存并一次性通知订阅者。
func syncRuntimeMemory(values map[string]json.RawMessage, changed []string) {
	conf.System().SetMany(values)
	_ = configsync.ReloadNow(context.Background())
	uploadcfg.ResetCapCache()
	configsync.NotifySystem(changed)
}

// RemoveModelFromModalityDefaultsTx 从 system_config.modality_defaults 中移除指向 modelID 的条目。
//
// 事务内 FOR UPDATE 锁该行：与 Update 的整表 FOR UPDATE 串行，避免并发保存配置时
// 把已删除模型写回默认配置。返回清理后的原始 JSON（无变化返回 nil）与被清理的模态列表。
func RemoveModelFromModalityDefaultsTx(tx *gorm.DB, modelID string) (json.RawMessage, []string, error) {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return nil, nil, nil
	}
	var row model.SystemConfig
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("key = ?", "modality_defaults").Limit(1).Find(&row).Error; err != nil {
		return nil, nil, err
	}
	if row.Key == "" {
		return nil, nil, nil
	}
	var defaults map[string]string
	if err := json.Unmarshal(row.Value, &defaults); err != nil {
		return nil, nil, err
	}
	removed := make([]string, 0, 1)
	for modality, id := range defaults {
		if strings.TrimSpace(id) == modelID {
			delete(defaults, modality)
			removed = append(removed, modality)
		}
	}
	if len(removed) == 0 {
		return nil, nil, nil
	}
	sort.Strings(removed)
	raw, err := json.Marshal(defaults)
	if err != nil {
		return nil, nil, err
	}
	if err := tx.Exec(
		"UPDATE system_config SET value = ?, updated_at = clock_timestamp() WHERE key = ?",
		raw, "modality_defaults",
	).Error; err != nil {
		return nil, nil, err
	}
	return json.RawMessage(raw), removed, nil
}

// PublishModalityDefaults 把清理后的 modality_defaults 写入本机内存并广播其它实例。
//
// 调用方需在事务提交后调用；定价/契约缓存失效由调用方随后统一触发。
func PublishModalityDefaults(raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	syncRuntimeMemory(
		map[string]json.RawMessage{"modality_defaults": raw},
		[]string{"modality_defaults"},
	)
}
