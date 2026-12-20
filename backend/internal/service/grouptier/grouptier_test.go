package grouptier

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
)

const testSchema = "ld_test_grouptier"

func withTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("LD_TEST_DSN"))
	if dsn == "" {
		if os.Getenv("LD_REQUIRE_TEST_DSN") == "1" {
			t.Fatal("LD_REQUIRE_TEST_DSN=1 但 LD_TEST_DSN 为空")
		}
		t.Skip("未设置 LD_TEST_DSN，跳过数据库集成用例")
	}
	silent := &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)}
	admin, err := gorm.Open(postgres.Open(dsn), silent)
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + testSchema).Error; err != nil {
		t.Fatalf("创建 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+testSchema), silent)
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + testSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	if err := gdb.AutoMigrate(&model.User{}, &model.Order{}, &model.Transaction{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	return gdb
}

func setCfg(key string, v any) {
	raw, _ := json.Marshal(v)
	conf.System().Set(key, raw)
}

func baseCfg(t *testing.T) {
	t.Helper()
	setCfg("group_discount", map[string]int64{"default": 1_000_000, "vip": 900_000})
	setCfg("group_tiers", map[string]any{
		"groups": map[string]any{
			"default": map[string]any{"threshold": 0, "auto": true},
			"vip":     map[string]any{"threshold": 100_000_000, "auto": true},
		},
	})
	t.Cleanup(func() {
		setCfg("group_tiers", map[string]any{
			"groups": map[string]any{
				"default": map[string]any{"threshold": 0, "auto": true},
			},
		})
	})
}

var seq int

func seedUser(t *testing.T, gdb *gorm.DB, group string, manual bool) model.User {
	t.Helper()
	seq++
	u := model.User{
		Username:     fmt.Sprintf("tier_user_%d", seq),
		PasswordHash: "x",
		Group:        group,
		GroupManual:  manual,
		Status:       1,
		Role:         1,
	}
	if err := gdb.Create(&u).Error; err != nil {
		t.Fatalf("造用户失败: %v", err)
	}
	return u
}

func seedOrder(t *testing.T, gdb *gorm.DB, userID uint64, cents int64, status string) model.Order {
	t.Helper()
	seq++
	o := model.Order{
		UserID:     userID,
		OutTradeNo: fmt.Sprintf("tier_order_%d", seq),
		AmountCent: cents,
		Status:     status,
	}
	if err := gdb.Create(&o).Error; err != nil {
		t.Fatalf("造订单失败: %v", err)
	}
	return o
}

func loadUser(t *testing.T, gdb *gorm.DB, id uint64) model.User {
	t.Helper()
	var u model.User
	if err := gdb.First(&u, id).Error; err != nil {
		t.Fatalf("读用户失败: %v", err)
	}
	return u
}

func seedTxn(t *testing.T, gdb *gorm.DB, userID uint64, typ string, micro int64) {
	t.Helper()
	if err := gdb.Create(&model.Transaction{
		UserID: userID, Type: typ, Amount: micro, BalanceAfter: micro, Reason: "test",
	}).Error; err != nil {
		t.Fatalf("造流水失败: %v", err)
	}
}

// TestRedeemCountsTowardTotal 锁死「兑换码充值计入累计充值额度」：
// 只有 type=redeem 的入账算充值，邀请返利等其它入账不得混入。
func TestRedeemCountsTowardTotal(t *testing.T) {
	gdb := withTestDB(t)
	baseCfg(t)
	u := seedUser(t, gdb, "default", false)
	// 70 元充值 + 40 元兑换码 = 110 元 > 100 元阈值
	seedOrder(t, gdb, u.ID, 7000, model.OrderPaid)
	seedTxn(t, gdb, u.ID, model.TxnRedeem, 40_000_000)
	// 邀请返利不是充值：不得计入累计
	seedTxn(t, gdb, u.ID, model.TxnInvite, 50_000_000)

	total, err := StatsTx(gdb, u.ID)
	if err != nil {
		t.Fatalf("累计失败: %v", err)
	}
	if total != 110_000_000 {
		t.Fatalf("累计应为 70+40=110 元（%d 微），实际 %d", 110_000_000, total)
	}
	ch, err := Apply(context.Background(), gdb, u.ID)
	if err != nil {
		t.Fatalf("套档失败: %v", err)
	}
	if !ch.Changed || ch.To != "vip" {
		t.Fatalf("兑换码应计入累计并升档到 vip，实际 %+v", ch)
	}
}

func TestApplyUpgradeAndRefundDowngrade(t *testing.T) {
	gdb := withTestDB(t)
	baseCfg(t)
	u := seedUser(t, gdb, "default", false)
	// 60 + 50 = 110 元 > 100 元阈值
	o1 := seedOrder(t, gdb, u.ID, 6000, model.OrderPaid)
	seedOrder(t, gdb, u.ID, 5000, model.OrderPaid)

	ch, err := Apply(context.Background(), gdb, u.ID)
	if err != nil {
		t.Fatalf("套档失败: %v", err)
	}
	if !ch.Changed || ch.To != "vip" {
		t.Fatalf("应升级到 vip，实际 %+v", ch)
	}
	if got := loadUser(t, gdb, u.ID); got.Group != "vip" {
		t.Fatalf("用户分组应为 vip，实际 %q", got.Group)
	}

	// 退款发起（订单离开 paid）→ 累计 50 元，降回 default
	if err := gdb.Model(&model.Order{}).Where("id = ?", o1.ID).Update("status", model.OrderRefunding).Error; err != nil {
		t.Fatal(err)
	}
	ch, err = Apply(context.Background(), gdb, u.ID)
	if err != nil {
		t.Fatalf("降档失败: %v", err)
	}
	if !ch.Changed || ch.To != "default" {
		t.Fatalf("应降回 default，实际 %+v", ch)
	}

	// 退款失败回到 paid → 恢复 vip
	if err := gdb.Model(&model.Order{}).Where("id = ?", o1.ID).Update("status", model.OrderPaid).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(context.Background(), gdb, u.ID); err != nil {
		t.Fatal(err)
	}
	if got := loadUser(t, gdb, u.ID); got.Group != "vip" {
		t.Fatalf("退款失败后应恢复 vip，实际 %q", got.Group)
	}
}

func TestManualLockAndDisabled(t *testing.T) {
	gdb := withTestDB(t)
	baseCfg(t)

	manual := seedUser(t, gdb, "default", true)
	seedOrder(t, gdb, manual.ID, 20000, model.OrderPaid)
	if _, err := Apply(context.Background(), gdb, manual.ID); err != nil {
		t.Fatal(err)
	}
	if got := loadUser(t, gdb, manual.ID); got.Group != "default" {
		t.Fatalf("手动锁档不应被自动升级，实际 %q", got.Group)
	}

	// 关闭开关：即使累计足够也不改
	setCfg("group_tiers", map[string]any{
		"groups": map[string]any{
			"default": map[string]any{"threshold": 0, "auto": true},
		},
	})
	auto := seedUser(t, gdb, "default", false)
	seedOrder(t, gdb, auto.ID, 20000, model.OrderPaid)
	if _, err := Apply(context.Background(), gdb, auto.ID); err != nil {
		t.Fatal(err)
	}
	if got := loadUser(t, gdb, auto.ID); got.Group != "default" {
		t.Fatalf("关闭时不应自动升级，实际 %q", got.Group)
	}
}

func TestProgressManualFlag(t *testing.T) {
	gdb := withTestDB(t)
	baseCfg(t)
	u := seedUser(t, gdb, "default", true)
	seedOrder(t, gdb, u.ID, 1200, model.OrderPaid)

	got := loadUser(t, gdb, u.ID)
	p, err := BuildProgress(context.Background(), gdb, &got)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Enabled || !p.Manual {
		t.Fatalf("手动分组应返回 enabled=true、manual=true：%+v", p)
	}
	if p.TotalPaid != 12_000_000 || p.NextGroup != "vip" || p.Remaining != 88_000_000 {
		t.Fatalf("手动分组进度数据错误：%+v", p)
	}
}

func TestRecomputeHistoryAndProgress(t *testing.T) {
	gdb := withTestDB(t)
	baseCfg(t)
	u := seedUser(t, gdb, "default", false)
	seedOrder(t, gdb, u.ID, 12000, model.OrderPaid)

	s, err := RecomputeAll(context.Background(), gdb)
	if err != nil {
		t.Fatalf("重算失败: %v", err)
	}
	if s.Changed != 1 {
		t.Fatalf("应变更 1 人，实际 %+v", s)
	}
	got := loadUser(t, gdb, u.ID)
	if got.Group != "vip" {
		t.Fatalf("历史累计应升级到 vip，实际 %q", got.Group)
	}

	p, err := BuildProgress(context.Background(), gdb, &got)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Enabled || p.TotalPaid != 120_000_000 || p.Percent != 100 {
		t.Fatalf("进度计算错误: %+v", p)
	}
	if p.NextGroup != "" || p.Remaining != 0 {
		t.Fatalf("最高档不应有 next：%+v", p)
	}
	if len(p.Levels) != 2 || !p.Levels[1].Current || !p.Levels[1].Reached {
		t.Fatalf("档位状态错误: %+v", p.Levels)
	}
	if p.Levels[1].Discount != 900_000 {
		t.Fatalf("里程碑必须带折扣，实际 %+v", p.Levels[1])
	}
}

// TestProgressLevelStorage 守住逐档存储权益：配置合法时下发容量/时效，
// 未分配（StoragePolicy fail-closed）时下发 0/0，且不伪造容量。
func TestProgressLevelStorage(t *testing.T) {
	gdb := withTestDB(t)
	baseCfg(t)
	setCfg("group_discount", map[string]any{
		"default": map[string]any{"discount": 1_000_000, "storage_mb": 5120, "retention_days": 180},
		"vip":     map[string]any{"discount": 900_000, "storage_mb": 10240, "retention_days": 360},
		// svip 只配折扣、不分配存储：必须 fail-closed 成 0/0
		"svip": map[string]any{"discount": 800_000},
	})
	t.Cleanup(func() {
		setCfg("group_discount", map[string]int64{"default": 1_000_000, "vip": 900_000})
	})
	setCfg("group_tiers", map[string]any{
		"groups": map[string]any{
			"default": map[string]any{"threshold": 0, "auto": true},
			"vip":     map[string]any{"threshold": 100_000_000, "auto": true},
			"svip":    map[string]any{"threshold": 200_000_000, "auto": true},
		},
	})

	u := seedUser(t, gdb, "vip", false)
	got := loadUser(t, gdb, u.ID)
	p, err := BuildProgress(context.Background(), gdb, &got)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Levels) != 3 {
		t.Fatalf("应有 3 个档位，实际 %+v", p.Levels)
	}
	if p.Levels[0].StorageMB != 5120 || p.Levels[0].RetentionDays != 180 {
		t.Fatalf("default 档存储权益错误：%+v", p.Levels[0])
	}
	if p.Levels[1].StorageMB != 10240 || p.Levels[1].RetentionDays != 360 {
		t.Fatalf("vip 档存储权益错误：%+v", p.Levels[1])
	}
	if p.Levels[1].Discount != 900_000 || !p.Levels[1].Current {
		t.Fatalf("vip 档折扣/当前状态错误：%+v", p.Levels[1])
	}
	if p.Levels[2].StorageMB != 0 || p.Levels[2].RetentionDays != 0 {
		t.Fatalf("未分配存储的档位应为 0/0，实际 %+v", p.Levels[2])
	}
}
