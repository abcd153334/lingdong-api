package billing

import (
	"context"
	"strconv"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/money"
	"lingdong-api/internal/pkg/textx"
)

// prependFlags 把关键标记放到最前面再合并：截断时先丢的必须是次要标记。
func prependFlags(existing string, flags ...string) string {
	all := make([]string, 0, len(flags)+4)
	all = append(all, flags...)
	if existing != "" {
		all = append(all, strings.Split(existing, ",")...)
	}
	return joinFlagsLocal(all)
}

// appendFlag 追加异常标记（去重，逗号分隔）。
func appendFlag(existing string, flags ...string) string {
	all := []string{}
	if existing != "" {
		all = append(all, strings.Split(existing, ",")...)
	}
	all = append(all, flags...)
	return joinFlagsLocal(all)
}

// joinFlagsLocal 与 relay.joinFlags 同语义（billing 不反向依赖 relay，故本地保留一份）。
func joinFlagsLocal(flags []string) string {
	seen := make(map[string]bool, len(flags))
	out := make([]string, 0, len(flags))
	for _, f := range flags {
		f = strings.TrimSpace(f)
		if f == "" || seen[f] {
			continue
		}
		seen[f] = true
		out = append(out, f)
	}
	return strings.Join(out, ",")
}

// chargeCapFor 返回本次结算的金额上限与原因标签。
//
// 三条约束取「够用且不给谎报开口子」的那个：
//   - 冻结额 > 0：3×冻结额（对上游谎报用量的粗保护）；
//   - 冻结额 = 0：零冻结兜底（短请求估算被舍入成 0 的场景）；
//   - ceiling > 0：配置允许的最坏金额（max_seconds / max_n 显式声明）。
//
// ceiling 只可能**抬高**上限，且它来自运营自己配的上限、不是上游给的数字：
// 「模型声明最多 60 秒 × 0.01 元/秒」就是这一单的天花板。这种场景下再按
// 3×冻结（ASR 甚至为 0）去削它没有任何保护意义，只会系统性少收。
//
// 第三个返回值表示"冻结额×3 溢出"，调用方据此记录 cap_overflow 异常：
// 旧实现 `frozen*3` 在越过 int64 时回绕成负数，被 `triple > 0` 静默吞掉，
// 结果是**对本应收 3 倍的大额巨幅少收**。溢出时退回全局上限是正确结果，
// 但绝不能静默 —— 必须留标记。
func chargeCapFor(frozen, ceiling int64) (cap int64, reason string, overflow bool) {
	limit := maxCharge()
	cap, reason = limit, "global"
	if frozen > 0 {
		triple, err := money.MulDiv(frozen, 3, 1)
		if err != nil {
			overflow = true
		} else if triple < limit {
			cap, reason = triple, "frozen3x"
		}
	} else if z := zeroFrozenCap(); z > 0 && z < limit {
		cap, reason = z, "zero_frozen"
	}
	if ceiling > cap {
		cap, reason = ceiling, "configured_max"
	}
	if cap > limit {
		cap, reason = limit, "global"
	}
	return cap, reason, overflow
}

// Adjust 调账入口：人工增减余额（±，微），写 adjust 流水。
func (s *Service) Adjust(ctx context.Context, userID uint64, amount int64, reason string) error {
	if err := money.Check(amount); err != nil {
		return ErrAmountTooLarge
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var u model.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&u, userID).Error; err != nil {
			return err
		}
		newBalance, err := money.Sum(u.Balance, amount)
		if err != nil {
			return ErrAmountTooLarge
		}
		if newBalance < 0 {
			return ErrNegativeBalance
		}
		// 人工调账同样受余额上限约束（与 CreditTx.Cap 口径一致），
		// 否则管理员可以把余额加到远超 balance_limit。
		if capAmount := conf.BalanceLimitFor(u.BalanceLimit); capAmount > 0 && newBalance > capAmount {
			return ErrBalanceLimitExceeded
		}
		if err := tx.Model(&model.User{}).Where("id = ?", userID).Update("balance", newBalance).Error; err != nil {
			return err
		}
		return tx.Create(&model.Transaction{
			UserID:       userID,
			Type:         model.TxnAdjust,
			Amount:       amount,
			BalanceAfter: newBalance,
			FrozenAfter:  u.Frozen,
			RefType:      "admin_adjust",
			RefID:        strconv.FormatUint(userID, 10),
			Reason:       textx.TruncateRunes(reason, 200),
		}).Error
	})
}

// Credit 入账入口（自开事务）：余额增加/扣减 + 写 transactions（含 balance_after 快照）。
// 退款等需与订单状态同事务提交的场景，请改用 CreditTx。
func (s *Service) Credit(ctx context.Context, in CreditInput) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error { return CreditTx(tx, in) })
}

// CreditTx 在既有事务内执行入账，保证「余额变动 + 业务状态变更」原子提交。
// 余额写入口仍唯一收敛于本包（其他模块不得直写 users.balance）。
func CreditTx(tx *gorm.DB, in CreditInput) error {
	if err := money.Check(in.Amount); err != nil {
		return ErrAmountTooLarge
	}
	var u model.User
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&u, in.UserID).Error; err != nil {
		return err
	}
	newBalance, err := money.Sum(u.Balance, in.Amount)
	if err != nil {
		return ErrAmountTooLarge
	}
	if newBalance < 0 && !in.AllowNegative {
		return ErrNegativeBalance
	}
	if in.Cap > 0 && newBalance > in.Cap {
		return ErrBalanceLimitExceeded
	}
	if err := tx.Model(&model.User{}).Where("id = ?", in.UserID).Update("balance", newBalance).Error; err != nil {
		return err
	}
	return tx.Create(&model.Transaction{
		UserID: in.UserID, Type: in.Type, Amount: in.Amount,
		BalanceAfter: newBalance, FrozenAfter: u.Frozen,
		RefType: in.RefType, RefID: in.RefID, Reason: textx.TruncateRunes(in.Reason, 200),
	}).Error
}
