// Package grouptier 负责「累计充值额度 → 用户分组自动升降档」。
//
// 三条不变量：
//  1. 累计值 = 已支付充值订单实付 + 兑换码入账。订单只认 orders.amount_cent 且
//     status='paid'；兑换码只认 transactions(type='redeem') 的 amount（微）。
//     两条来源互斥（兑换码不建订单，订单也不写 redeem 流水），不会重复计算；
//     不使用 credited（含套餐赠送），也不使用 invite/adjust 等其它入账类型。
//  2. 退款发起后订单离开 paid（refunding / refunded），累计立即下降；退款失败回到
//     paid 后由调用方再次触发本包，档位自然恢复。兑换码不支持退款，入账即永久计入。
//  3. group_manual=true 是硬闸：任何自动逻辑（支付、退款、兑换、批量重算）都不得改 group。
//
// 分组名单仍只有 system_config.group_discount 一个注册表；本包只消费阈值策略。
package grouptier

import (
	"context"

	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/groupcfg"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/money"
	"lingdong-api/internal/pkg/tiercfg"
	"lingdong-api/internal/service/pricing"
)

// Change 是一次套档的结果，供日志与管理员操作反馈使用。
type Change struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Total   int64  `json:"total"`
	Changed bool   `json:"changed"`
}

// Summary 是全量重算的统计。
type Summary struct {
	Skipped       bool  `json:"skipped"`
	Scanned       int64 `json:"scanned"`
	Changed       int64 `json:"changed"`
	ManualSkipped int64 `json:"manual_skipped"`
	Failed        int64 `json:"failed"`
}

// effective 返回经过分组存在性校验后的配置；未开启或非法时 ok=false。
func effective() (tiercfg.Config, bool) {
	c := tiercfg.Normalize(tiercfg.Load())
	if !tiercfg.Active(c) {
		return c, false
	}
	names := make(map[string]struct{}, 8)
	for _, g := range pricing.GroupNames() {
		names[g] = struct{}{}
	}
	if err := tiercfg.Validate(c, names); err != nil {
		logger.L().Warn("分组升级配置非法，按关闭处理（不自动改分组）", zap.Error(err))
		return tiercfg.Default(), false
	}
	return c, true
}

// Enabled 是「功能是否开启」的唯一判定：存在至少一个非 default 自动组，
// 且配置引用的分组都真实存在。门户开关、进度接口与自动挂接共用它。
func Enabled() bool {
	_, ok := effective()
	return ok
}

// StatsTx 返回用户「累计充值额度」（微）：已支付充值订单实付 + 兑换码入账。
//
// 只认 status='paid'：refunding / refunded / need_manual / pending 都不算。
func StatsTx(tx *gorm.DB, userID uint64) (int64, error) {
	var row struct {
		Cents int64 `gorm:"column:cents"`
	}
	if err := tx.Model(&model.Order{}).
		Select("COALESCE(SUM(amount_cent), 0) AS cents").
		Where("user_id = ? AND status = ?", userID, model.OrderPaid).
		Scan(&row).Error; err != nil {
		return 0, err
	}
	paid, err := money.FromCents(row.Cents)
	if err != nil {
		return 0, err
	}
	// 兑换码充值同样计入累计：流水表是唯一记录处（兑换码不建订单）。
	var redeem int64
	if err := tx.Model(&model.Transaction{}).
		Select("COALESCE(SUM(amount), 0)").
		Where("user_id = ? AND type = ?", userID, model.TxnRedeem).
		Scan(&redeem).Error; err != nil {
		return 0, err
	}
	return paid + redeem, nil
}

// ApplyTx 在既有事务内按累计额套档。
//
// 必须先锁用户行再做累计查询：重算与支付/退款因此串行，避免“旧累计覆盖新支付”。
func ApplyTx(tx *gorm.DB, userID uint64) (Change, error) {
	cfg, ok := effective()
	if !ok {
		return Change{}, nil
	}
	var u model.User
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Select("id", `"group"`, "group_manual").
		First(&u, userID).Error; err != nil {
		return Change{}, err
	}
	if u.GroupManual {
		return Change{From: u.Group, To: u.Group, Changed: false}, nil
	}
	total, err := StatsTx(tx, userID)
	if err != nil {
		return Change{}, err
	}
	desired, found := tiercfg.Desired(cfg, total)
	if !found {
		// default 一定是阈值 0，正常不会走到这里；兜底保持原分组更安全。
		return Change{From: u.Group, To: u.Group, Total: total}, nil
	}
	ch := Change{From: u.Group, To: desired.Group, Total: total}
	if u.Group == desired.Group {
		return ch, nil
	}
	if err := tx.Model(&model.User{}).Where("id = ?", userID).
		Update("group", desired.Group).Error; err != nil {
		return Change{}, err
	}
	ch.Changed = true
	logger.L().Info("用户分组按累计充值自动调整",
		zap.Uint64("user_id", userID),
		zap.String("from", u.Group),
		zap.String("to", desired.Group),
		zap.Int64("total_paid", total))
	return ch, nil
}

// ApplyBestEffortTx 用于支付/退款事务：失败只记日志，绝不回滚资金事实。
func ApplyBestEffortTx(tx *gorm.DB, userID uint64) {
	if _, ok := effective(); !ok {
		return
	}
	err := tx.Transaction(func(ntx *gorm.DB) error {
		_, e := ApplyTx(ntx, userID)
		return e
	})
	if err != nil {
		logger.L().Error("分组自动调整失败（不阻断资金事务，可管理员重算修复）",
			zap.Uint64("user_id", userID), zap.Error(err))
	}
}

// Apply 在独立事务内套档，供管理员解锁/手工重算使用（错误要回给调用方）。
func Apply(ctx context.Context, gdb *gorm.DB, userID uint64) (Change, error) {
	var ch Change
	err := gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var e error
		ch, e = ApplyTx(tx, userID)
		return e
	})
	return ch, err
}

// RecomputeAll 逐用户重算。绝不使用全局聚合快照写用户分组：
// 那会把「聚合后又完成支付」的用户按旧累计降回去。
func RecomputeAll(ctx context.Context, gdb *gorm.DB) (Summary, error) {
	var s Summary
	if _, ok := effective(); !ok {
		s.Skipped = true
		return s, nil
	}
	if err := gdb.WithContext(ctx).Model(&model.User{}).
		Where("group_manual = ?", true).Count(&s.ManualSkipped).Error; err != nil {
		return s, err
	}

	var lastID uint64
	for {
		var ids []uint64
		if err := gdb.WithContext(ctx).Model(&model.User{}).
			Where("id > ? AND group_manual = ?", lastID, false).
			Order("id").Limit(500).Pluck("id", &ids).Error; err != nil {
			return s, err
		}
		if len(ids) == 0 {
			break
		}
		for _, id := range ids {
			s.Scanned++
			var ch Change
			err := gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				var e error
				ch, e = ApplyTx(tx, id)
				return e
			})
			if err != nil {
				s.Failed++
				logger.L().Error("重算用户分组失败（继续处理其他用户）",
					zap.Uint64("user_id", id), zap.Error(err))
				continue
			}
			if ch.Changed {
				s.Changed++
			}
		}
		lastID = ids[len(ids)-1]
	}
	logger.L().Info("用户分组累计重算完成",
		zap.Int64("scanned", s.Scanned),
		zap.Int64("changed", s.Changed),
		zap.Int64("manual_skipped", s.ManualSkipped),
		zap.Int64("failed", s.Failed))
	return s, nil
}

// LevelView 是门户里程碑：分组、门槛、折扣、存储权益与达成状态。
//
// `storage_mb/retention_days` 恒下发（0 = 该档未分配存储）：
// 旧客户端忽略新字段即可；新客户端用「字段缺失」区分旧网关（显示「—」）。
type LevelView struct {
	Group         string `json:"group"`
	Threshold     int64  `json:"threshold"`
	Discount      int64  `json:"discount"`
	StorageMB     int64  `json:"storage_mb"`
	RetentionDays int64  `json:"retention_days"`
	Reached       bool   `json:"reached"`
	Current       bool   `json:"current"`
}

// Progress 是 GET /api/portal/group-progress 的严格响应。
type Progress struct {
	Enabled      bool        `json:"enabled"`
	Manual       bool        `json:"manual"`
	TotalPaid    int64       `json:"total_paid"`
	NextGroup    string      `json:"next_group"`
	Remaining    int64       `json:"remaining"`
	TopThreshold int64       `json:"top_threshold"`
	Percent      int         `json:"percent"`
	Levels       []LevelView `json:"levels"`
}

// BuildProgress 组装门户进度卡数据。未开启时早返回，不查订单。
func BuildProgress(ctx context.Context, gdb *gorm.DB, user *model.User) (Progress, error) {
	cfg, ok := effective()
	if !ok {
		return Progress{Enabled: false, Manual: user.GroupManual}, nil
	}
	total, err := StatsTx(gdb.WithContext(ctx), user.ID)
	if err != nil {
		return Progress{}, err
	}

	levels := tiercfg.Levels(cfg)
	p := Progress{
		Enabled:   true,
		Manual:    user.GroupManual,
		TotalPaid: total,
		Levels:    make([]LevelView, 0, len(levels)),
	}
	for _, l := range levels {
		// 存储权益与上传侧同一口径：未分配/配置非法一律 fail-closed 为 0。
		policy, hasStorage := groupcfg.StoragePolicy(l.Group)
		var storageMB, retentionDays int64
		if hasStorage {
			storageMB = policy.StorageMB
			retentionDays = policy.RetentionDays
		}
		p.Levels = append(p.Levels, LevelView{
			Group:         l.Group,
			Threshold:     l.Threshold,
			Discount:      pricing.GroupDiscount(l.Group),
			StorageMB:     storageMB,
			RetentionDays: retentionDays,
			Reached:       total >= l.Threshold,
			Current:       l.Group == user.Group,
		})
		if l.Threshold > p.TopThreshold {
			p.TopThreshold = l.Threshold
		}
		if l.Threshold > total && p.NextGroup == "" {
			p.NextGroup = l.Group
			p.Remaining = l.Threshold - total
		}
	}
	if p.TopThreshold > 0 {
		if total >= p.TopThreshold {
			p.Percent = 100
		} else {
			p.Percent = int(total * 100 / p.TopThreshold)
		}
	}
	return p, nil
}
