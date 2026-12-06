package router_test

import (
	"encoding/json"
	"strings"
	"testing"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
)

// setRegisterBonus 直接改内存配置（不落库），返回清理函数。
// 注册赠送的保存期校验在 systemconfig；这里验的是运行期发放与兜底。
func setRegisterBonus(t *testing.T, bonus, limit int64) {
	t.Helper()
	prev := conf.System().All()
	t.Cleanup(func() { conf.System().Reload(prev) })
	conf.System().Set("register_bonus", json.RawMessage(mustJSONNumber(bonus)))
	if limit >= 0 {
		conf.System().Set("balance_limit", json.RawMessage(mustJSONNumber(limit)))
	}
}

func mustJSONNumber(v int64) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// TestRegisterBonus 覆盖：正常发放 / 0 不发放 / 超过余额上限按上限截断。
func TestRegisterBonus(t *testing.T) {
	gdb, r := authTestEnv(t)
	setRegisterBonus(t, 1_500_000, 0)

	registerUser(t, r, "bonus_user")
	var u model.User
	if err := gdb.Where("username = ?", "bonus_user").First(&u).Error; err != nil {
		t.Fatalf("查询注册用户失败: %v", err)
	}
	if u.Balance != 1_500_000 {
		t.Fatalf("注册赠送后余额应为 1500000，实际 %d", u.Balance)
	}
	var txn model.Transaction
	if err := gdb.Where("user_id = ? AND type = ?", u.ID, model.TxnRegisterBonus).First(&txn).Error; err != nil {
		t.Fatalf("缺少 register_bonus 流水: %v", err)
	}
	if txn.Amount != 1_500_000 || txn.Type != model.TxnRegisterBonus || txn.RefType != model.RefTypeUser {
		t.Fatalf("注册赠送流水字段不符: %+v", txn)
	}
	if !strings.Contains(txn.Reason, "注册赠送") {
		t.Fatalf("流水原因应包含“注册赠送”，实际 %q", txn.Reason)
	}

	// 0 = 不赠送：余额 0 且不写流水。
	setRegisterBonus(t, 0, 0)
	registerUser(t, r, "no_bonus_user")
	var none model.User
	if err := gdb.Where("username = ?", "no_bonus_user").First(&none).Error; err != nil {
		t.Fatalf("查询无赠金用户失败: %v", err)
	}
	if none.Balance != 0 {
		t.Fatalf("赠金为 0 时余额应为 0，实际 %d", none.Balance)
	}
	var count int64
	if err := gdb.Model(&model.Transaction{}).
		Where("user_id = ? AND type = ?", none.ID, model.TxnRegisterBonus).Count(&count).Error; err != nil {
		t.Fatalf("统计流水失败: %v", err)
	}
	if count != 0 {
		t.Fatalf("赠金为 0 时不应写流水，实际 %d 条", count)
	}

	// 运行期配置被改成“赠金 > 余额上限”：注册不能失败，按上限截断。
	setRegisterBonus(t, 2_000_000, 1_000_000)
	registerUser(t, r, "clamped_user")
	var clamped model.User
	if err := gdb.Where("username = ?", "clamped_user").First(&clamped).Error; err != nil {
		t.Fatalf("查询截断用户失败: %v", err)
	}
	if clamped.Balance != 1_000_000 {
		t.Fatalf("超上限时应按 1000000 发放，实际 %d", clamped.Balance)
	}
	var clampedTxn model.Transaction
	if err := gdb.Where("user_id = ? AND type = ?", clamped.ID, model.TxnRegisterBonus).First(&clampedTxn).Error; err != nil {
		t.Fatalf("缺少截断后的 register_bonus 流水: %v", err)
	}
	if clampedTxn.Amount != 1_000_000 || !strings.Contains(clampedTxn.Reason, "截断") {
		t.Fatalf("截断流水不符: %+v", clampedTxn)
	}
}
