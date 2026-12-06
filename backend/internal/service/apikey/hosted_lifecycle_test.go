package apikey

// 托管密钥生命周期集成用例：kind 过滤止血、轮换 CAS 裁决、明文常取回。
// 均为白盒（同包），直接操作 db.DB 全局（与被测代码同一管线，不另造入口）。
//
// 历史注：本文件曾覆盖重叠窗口 / 闲置过期滑动续期 / 临期预续 —— 该组机制已于
// 2026-12-02（M66）整体移除，对应用例随之删除；时限相关的存活断言收敛为
// 「轮换后旧明文立即失效 + expired_at 恒 nil」两条。

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/apicontract"
	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
)

const hkSchema = "apikey_hk_test"

// withHKDB 在独立 schema 里准备 users/api_keys 并指向 db.DB（apikey 包用全局句柄）。
func withHKDB(t *testing.T) *gorm.DB {
	t.Helper()
	// rotateHosted 的 Encrypt/Decrypt 需要进程级主密钥；与其它包的测试同一注入方式。
	t.Setenv("APP_ENCRYPTION_KEY", "unit-test-secret")
	conf.Load()
	dsn := DSNOf(t)
	silent := &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)}
	admin, err := gorm.Open(postgres.Open(dsn), silent)
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + hkSchema).Error; err != nil {
		t.Fatalf("创建测试 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+hkSchema), silent)
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(&model.User{}, &model.APIKey{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	prev := db.DB
	db.DB = gdb
	// 节流 map 是包级全局：每个用例从干净状态开始，避免上一个用例的条目吞掉本次落库。
	touchMu.Lock()
	touchAt = map[uint64]time.Time{}
	touchMu.Unlock()
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + hkSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
		db.DB = prev
	})
	return gdb
}

// seedHostedKey 造一把托管密钥并返回（明文、行）。cipher 默认塞占位串 ——
// 需要**真明文回显**的用例（revealExisting 走 Decrypt）必须改用 seedHostedKeyEnc。
func seedHostedKey(t *testing.T, gdb *gorm.DB, uid uint64, status int16, expiredAt, lastUsed *time.Time) (string, model.APIKey) {
	t.Helper()
	plain := "ld-hktest-" + time.Now().Format("150405.000000000")
	k := model.APIKey{
		UserID: uid, AppID: 7, Kind: model.KeyKindHosted,
		KeyCipher: "x", KeyHash: Hash(plain), KeyPrefix: "ld-hktest",
		Name: "托管", Status: status, Scopes: mustJSON(t, []string{"chat:write"}),
		ExpiredAt: expiredAt, LastUsedAt: lastUsed,
	}
	if err := gdb.Create(&k).Error; err != nil {
		t.Fatalf("建托管密钥失败: %v", err)
	}
	return plain, k
}

// seedHostedKeyEnc 与 seedHostedKey 的差别只有一处：key_cipher 存**真实密文**
// （Encrypt(plain)），让 revealExisting 的 Decrypt 路径可达。
func seedHostedKeyEnc(t *testing.T, gdb *gorm.DB, uid uint64, status int16) (string, model.APIKey) {
	t.Helper()
	plain := "ld-hkenc-" + time.Now().Format("150405.000000000")
	cipher, err := Encrypt(plain)
	if err != nil {
		t.Fatalf("加密失败: %v", err)
	}
	k := model.APIKey{
		UserID: uid, AppID: 7, Kind: model.KeyKindHosted,
		KeyCipher: cipher, KeyHash: Hash(plain), KeyPrefix: "ld-hkenc",
		Name: "托管", Status: status, Scopes: mustJSON(t, []string{"chat:write"}),
	}
	if err := gdb.Create(&k).Error; err != nil {
		t.Fatalf("建托管密钥失败: %v", err)
	}
	return plain, k
}

func mustJSON(t *testing.T, v any) model.JSON {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return model.JSON(raw)
}

// TestRevokeSelfBuiltTx_KindFilter 断言止血只禁自建 KEY：hosted 行不动、
// user 行禁用、返回数恰好等于自建启用数。
func TestRevokeSelfBuiltTx_KindFilter(t *testing.T) {
	gdb := withHKDB(t)
	u := model.User{Username: "hk-revoke", Balance: 1000}
	if err := gdb.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	hosted := model.APIKey{UserID: u.ID, AppID: 1, Kind: model.KeyKindHosted, KeyCipher: "x",
		KeyHash: "hk1", Name: "h", Status: KeyStatusEnabled}
	self := model.APIKey{UserID: u.ID, Kind: model.KeyKindUser, KeyCipher: "x",
		KeyHash: "uk1", Name: "s", Status: KeyStatusEnabled}
	selfDisabled := model.APIKey{UserID: u.ID, Kind: model.KeyKindUser, KeyCipher: "x",
		KeyHash: "uk2", Name: "s2", Status: KeyStatusDisabled}
	for _, k := range []model.APIKey{hosted, self, selfDisabled} {
		if err := gdb.Create(&k).Error; err != nil {
			t.Fatal(err)
		}
	}

	n, err := RevokeSelfBuiltTx(gdb, u.ID)
	if err != nil {
		t.Fatalf("RevokeSelfBuiltTx 失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("应只禁 1 把自建启用 KEY，实际 %d", n)
	}
	var got model.APIKey
	if err := gdb.Take(&got, "key_hash = ?", "hk1").Error; err != nil {
		t.Fatal(err)
	}
	if got.Status != KeyStatusEnabled {
		t.Fatalf("托管密钥必须保持启用，实际 status=%d", got.Status)
	}
	// dest 必须清零重用：Take/First 会把 dest 的非零主键（上次查到的 id=1）
	// 追加为查询条件，复用 got 会让本查询变成 key_hash=? AND id=1 → 必然 not found。
	got = model.APIKey{}
	if err := gdb.Take(&got, "key_hash = ?", "uk1").Error; err != nil {
		t.Fatal(err)
	}
	if got.Status != KeyStatusDisabled {
		t.Fatalf("自建启用 KEY 应被禁用，实际 status=%d", got.Status)
	}

	// RevokeAllTx 仍是全禁语义（管理员强制重置路径）。
	n, err = RevokeAllTx(gdb, u.ID)
	if err != nil || n != 1 {
		t.Fatalf("RevokeAllTx 应再禁 1 把托管 KEY，n=%d err=%v", n, err)
	}
}

// TestRotate_RejectsAdminBlock 断言 admin_block 的钥**不会被轮换**：既不生成
// 新明文，也不改动库中任何字段。
//
// 这是安全处置的最后一道闸。旧实现会返回 200 + 一个新明文，但库中那把钥
// 仍是 status=2 —— 应用把必然 401 的值写进配置，还以为"轮换成功了"。
func TestRotate_RejectsAdminBlock(t *testing.T) {
	gdb := withHKDB(t)
	u := model.User{Username: "hk-rotate", Balance: 1000}
	if err := gdb.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	plain, k := seedHostedKey(t, gdb, u.ID, KeyStatusDisabled, nil, nil)
	// 管理员封禁：唯一不可被轮换覆盖的禁用类型。
	if err := gdb.Model(&model.APIKey{}).Where("id = ?", k.ID).
		Update("disabled_reason", model.KeyDisabledAdminBlock).Error; err != nil {
		t.Fatal(err)
	}
	k.DisabledReason = model.KeyDisabledAdminBlock

	res, err := rotateHosted(context.Background(), &k)
	if !errors.Is(err, ErrKeyDisabled) {
		t.Fatalf("admin_block 必须拒绝轮换，实际 err=%v res=%+v", err, res)
	}
	if res != nil {
		t.Fatal("拒绝时不得返回任何结果（含明文）")
	}
	var got model.APIKey
	if err := gdb.First(&got, k.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.KeyHash != Hash(plain) {
		t.Fatal("拒绝时不得改动 key_hash（旧明文必须仍然有效）")
	}
	if got.Status != KeyStatusDisabled || got.DisabledReason != model.KeyDisabledAdminBlock {
		t.Fatalf("拒绝时不得改动禁用状态：status=%d reason=%q", got.Status, got.DisabledReason)
	}
}

// TestRotate_RotatesAndRenewsExpiry 断言正常轮换三件事：换明文、expired_at 续期、刷 last_used_at。
func TestRotate_RotatesAndRenewsExpiry(t *testing.T) {
	gdb := withHKDB(t)
	u := model.User{Username: "hk-rotate-renew", Balance: 1000}
	if err := gdb.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	future := time.Now().AddDate(0, 0, 30)
	plain, k := seedHostedKey(t, gdb, u.ID, KeyStatusEnabled, &future, nil)

	res, err := rotateHosted(context.Background(), &k)
	if err != nil {
		t.Fatalf("轮换失败: %v", err)
	}
	if res.Plaintext == "" || res.Plaintext == plain {
		t.Fatal("轮换必须产生新明文")
	}
	var got model.APIKey
	if err := gdb.First(&got, k.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.ExpiredAt == nil || got.ExpiredAt.Before(time.Now()) {
		t.Fatalf("轮换后 expired_at 必须续期到未来，实际 %v", got.ExpiredAt)
	}
	if got.KeyHash == Hash(plain) {
		t.Fatal("旧 hash 必须被替换")
	}
	if got.LastUsedAt == nil || got.LastUsedAt.Before(time.Now().Add(-time.Minute)) {
		t.Fatalf("轮换应刷新 last_used_at，实际 %v", got.LastUsedAt)
	}
	if got.Status != KeyStatusEnabled {
		t.Fatalf("启用中的钥轮换后仍应启用，实际 %d", got.Status)
	}
}

// TestRotate_OldPlainImmediatelyInvalid 断言轮换后**旧明文立即失效**（无重叠窗口）：
// 旧 hash 已不在表中（行内 hash 被整体替换），旧明文必须鉴权失败；
// 新明文同时可用。这是"先分发新钥、后轮换"运维约定的行为锚点。
func TestRotate_OldPlainImmediatelyInvalid(t *testing.T) {
	gdb := withHKDB(t)
	u := model.User{Username: "hk-overlap", Balance: 1000}
	if err := gdb.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	plain, k := seedHostedKey(t, gdb, u.ID, KeyStatusEnabled, nil, nil)

	res, err := rotateHosted(context.Background(), &k)
	if err != nil {
		t.Fatalf("轮换失败: %v", err)
	}
	// 旧明文：立即失效（找不到任何一行，映射为"密钥非法"）。
	if _, err := Authenticate(plain); err == nil || errors.Is(err, ErrAuthUnavailable) {
		t.Fatalf("旧明文必须立即失效，实际 err=%v", err)
	}
	// 新明文：立即可用。
	if _, err := Authenticate(res.Plaintext); err != nil {
		t.Fatalf("新明文应立即可用，实际 %v", err)
	}
}

// TestRotate_DisabledWrittenConcurrently 断言「读取后被管理员禁用」时轮换必须失败，
// 且**不得把死明文发给调用方**。
//
// 回归 A2（时限移除后保留的那一半）：CAS 绑定 status/disabled_reason —— 加载时
// status=1、期间被置为禁用的钥，轮换必须重读后按新快照拒绝，而不是返回 200 +
// 一把必然 401 的明文。
func TestRotate_DisabledWrittenConcurrently(t *testing.T) {
	gdb := withHKDB(t)
	u := model.User{Username: "hk-cas-expire", Balance: 1000}
	if err := gdb.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	_, k := seedHostedKey(t, gdb, u.ID, KeyStatusEnabled, nil, nil)
	// 读取之后：管理员禁用（人工处置）。
	if err := gdb.Model(&model.APIKey{}).Where("id = ?", k.ID).
		Updates(map[string]any{
			"status":          KeyStatusDisabled,
			"disabled_reason": model.KeyDisabledAdminBlock,
		}).Error; err != nil {
		t.Fatal(err)
	}

	res, err := rotateHosted(context.Background(), &k)
	if !errors.Is(err, ErrKeyDisabled) {
		t.Fatalf("期间被封禁必须拒绝轮换，实际 err=%v res=%+v", err, res)
	}
	if res != nil {
		t.Fatal("拒绝时不得返回任何结果（含明文）")
	}
	var got model.APIKey
	if err := gdb.First(&got, k.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.Status != KeyStatusDisabled || got.DisabledReason != model.KeyDisabledAdminBlock {
		t.Fatalf("不得覆盖管理员裁决：status=%d reason=%q", got.Status, got.DisabledReason)
	}
}

// TestRotate_NoOverwriteAfterCompetitorWins 断言「别人已经换过钥」时直接退出竞争，
// 不再生成第二把。
//
// 回归 A4：旧实现重试循环会在冲突后继续轮换，把胜者刚交付的明文作废；
// 调用方已拿到 200 + 明文，无从察觉。
func TestRotate_NoOverwriteAfterCompetitorWins(t *testing.T) {
	gdb := withHKDB(t)
	u := model.User{Username: "hk-cas-lose", Balance: 1000}
	if err := gdb.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	_, k := seedHostedKey(t, gdb, u.ID, KeyStatusEnabled, nil, nil)
	// 读取之后：另一个请求轮换成功（hash 变了）。
	winnerHash := strings.Repeat("a", 64)
	if err := gdb.Model(&model.APIKey{}).Where("id = ?", k.ID).
		Update("key_hash", winnerHash).Error; err != nil {
		t.Fatal(err)
	}

	res, err := rotateHosted(context.Background(), &k)
	if !errors.Is(err, ErrRotateConflict) {
		t.Fatalf("别人赢了必须返回 ErrRotateConflict，实际 err=%v res=%+v", err, res)
	}
	if res != nil {
		t.Fatal("冲突时不得返回任何明文")
	}
	var got model.APIKey
	if err := gdb.First(&got, k.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.KeyHash != winnerHash {
		t.Fatal("绝不覆盖胜者的密钥哈希")
	}
}

// TestHostedScopesForIssue_ClipsBillingWrite 断言权限集只有**一个出口**。
//
// 回归 A8：旧实现 insert 走裁剪、rotate 直接传契约全集，于是
// allow_billing_write=false 被一次轮换静默推翻（billing:write 又回来了）。
func TestHostedScopesForIssue_ClipsBillingWrite(t *testing.T) {
	conf.System().Set("hosted_key", json.RawMessage(`{"allow_billing_write":false}`))
	t.Cleanup(func() { conf.System().Set("hosted_key", nil) })

	hasBilling := func(list []string) bool {
		for _, s := range list {
			if s == apicontract.ScopeBillingWrite {
				return true
			}
		}
		return false
	}
	if hasBilling(hostedScopesForIssue()) {
		t.Fatal("allow_billing_write=false 时不得下发 billing:write")
	}

	conf.System().Set("hosted_key", json.RawMessage(`{"allow_billing_write":true}`))
	if !hasBilling(hostedScopesForIssue()) {
		t.Fatal("allow_billing_write=true 时必须下发 billing:write（否则开关形同虚设）")
	}
}

// TestRotateSelf_ClipsBillingWrite 端到端验证轮换不会把 billing:write 加回来。
func TestRotateSelf_ClipsBillingWrite(t *testing.T) {
	gdb := withHKDB(t)
	conf.System().Set("hosted_key", json.RawMessage(`{"allow_billing_write":false}`))
	t.Cleanup(func() { conf.System().Set("hosted_key", nil) })

	u := model.User{Username: "hk-self-clip", Balance: 1000}
	if err := gdb.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	_, k := seedHostedKey(t, gdb, u.ID, KeyStatusEnabled, nil, nil)
	// 先人为塞进 billing:write（模拟改造前签发的钥）。
	if err := gdb.Model(&model.APIKey{}).Where("id = ?", k.ID).
		Update("scopes", mustJSON(t, []string{apicontract.ScopeBillingWrite, "task:write"})).Error; err != nil {
		t.Fatal(err)
	}

	if _, err := RotateSelf(context.Background(), k.ID); err != nil {
		t.Fatalf("自举轮换失败: %v", err)
	}
	var got model.APIKey
	if err := gdb.First(&got, k.ID).Error; err != nil {
		t.Fatal(err)
	}
	for _, s := range DecodeStrings(got.Scopes) {
		if s == apicontract.ScopeBillingWrite {
			t.Fatal("轮换后不得保留 billing:write（配置说不要就是不要）")
		}
	}
}

// TestRotateSelf_Gone 断言目标行消失时返回 ErrKeyGone（对客映射为 401 无效密钥，
// 而不是 401 已禁用 —— 后者会让应用去等平台解锁）。
func TestRotateSelf_Gone(t *testing.T) {
	withHKDB(t)
	if _, err := RotateSelf(context.Background(), 999999); !errors.Is(err, ErrKeyGone) {
		t.Fatalf("不存在的钥应返回 ErrKeyGone，实际 %v", err)
	}
}

// ---- 明文常取回（2026-12-02 起）----

// TestCreateHosted_RevealsExistingPlaintext 断言幂等回显：已持有**可用**托管钥
// + rotate=false → 返回同一行 + 实时明文（与 Encrypt 前的明文一致），created=false。
func TestCreateHosted_RevealsExistingPlaintext(t *testing.T) {
	gdb := withHKDB(t)
	u := model.User{Username: "hk-reveal", Balance: 1000}
	if err := gdb.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	plain, k := seedHostedKeyEnc(t, gdb, u.ID, KeyStatusEnabled)

	res, err := CreateHosted(context.Background(), HostedInput{
		AppID: k.AppID, UserID: u.ID, Existing: &k,
	})
	if err != nil {
		t.Fatalf("已持有可用钥应回显明文，实际 %v", err)
	}
	if res.Created {
		t.Fatal("命中已有钥时 created 必须为 false")
	}
	if res.Plaintext == "" {
		t.Fatal("回显明文不得为空串（调用方会把空串当密钥写进配置）")
	}
	if res.Plaintext != plain {
		t.Fatalf("回显明文必须与签发时一致：want %q got %q", plain, res.Plaintext)
	}
}

// TestCreateHosted_RevealRejectsDisabled 断言停用钥（admin_block）不回显：
// 不能"只是看看"绕过人工处置 —— 与轮换的拒绝口径一致。
func TestCreateHosted_RevealRejectsDisabled(t *testing.T) {
	gdb := withHKDB(t)
	u := model.User{Username: "hk-reveal-block", Balance: 1000}
	if err := gdb.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	_, k := seedHostedKeyEnc(t, gdb, u.ID, KeyStatusDisabled)
	if err := gdb.Model(&model.APIKey{}).Where("id = ?", k.ID).
		Update("disabled_reason", model.KeyDisabledAdminBlock).Error; err != nil {
		t.Fatal(err)
	}
	k.DisabledReason = model.KeyDisabledAdminBlock

	res, err := CreateHosted(context.Background(), HostedInput{
		AppID: k.AppID, UserID: u.ID, Existing: &k,
	})
	if !errors.Is(err, ErrKeyDisabled) {
		t.Fatalf("停用钥必须拒绝回显，实际 err=%v res=%+v", err, res)
	}
	if res != nil {
		t.Fatal("拒绝时不得返回任何结果（含明文）")
	}
}

// TestCreateHosted_RevealFailsOnBadCipher 断言密文解不开时必须报错（503 语义），
// 绝不能把空串/半截明文交出去 —— 存储损坏比拒绝服务更危险的是"交付坏凭证"。
func TestCreateHosted_RevealFailsOnBadCipher(t *testing.T) {
	gdb := withHKDB(t)
	u := model.User{Username: "hk-reveal-bad", Balance: 1000}
	if err := gdb.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	plain, k := seedHostedKey(t, gdb, u.ID, KeyStatusEnabled, nil, nil) // cipher="x" 占位
	_ = plain

	res, err := CreateHosted(context.Background(), HostedInput{
		AppID: k.AppID, UserID: u.ID, Existing: &k,
	})
	if !errors.Is(err, ErrCipherUnreadable) {
		t.Fatalf("密文损坏必须返回 ErrCipherUnreadable，实际 err=%v res=%+v", err, res)
	}
	if res != nil {
		t.Fatal("解密失败时不得返回任何结果")
	}
}

// TestHostedPolicy_ReadsLegacyExpireDays 断言 expire_days 重新生效，未知键被容忍。
func TestHostedPolicy_ReadsLegacyExpireDays(t *testing.T) {
	conf.System().Set("hosted_key", json.RawMessage(
		`{"expire_days":180,"rotate_overlap_hours":72,"rpm_limit":123,"amount_limit_floor":555}`))
	t.Cleanup(func() { conf.System().Set("hosted_key", nil) })

	p := hostedPolicyOf()
	if p.RPMLimit != 123 {
		t.Fatalf("rpm_limit 应正常解析，实际 %d", p.RPMLimit)
	}
	if p.AmountLimitFloor != 555 {
		t.Fatalf("amount_limit_floor 应正常解析，实际 %d", p.AmountLimitFloor)
	}
	if p.ExpireDays != 180 {
		t.Fatalf("expire_days 应解析为 180，实际 %d", p.ExpireDays)
	}
}

// ---- 其余存活断言 ----

// TestAuthenticate_UserKeyHardExpire 断言自建 KEY 硬过期：绝不续期（用户自建钥
// 行为零变化的守卫用例）。
func TestAuthenticate_UserKeyHardExpire(t *testing.T) {
	gdb := withHKDB(t)
	u := model.User{Username: "uk-exp", Balance: 1000}
	if err := gdb.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	past := time.Now().AddDate(0, 0, -1)
	plain := "ld-uk-exp-" + time.Now().Format("150405.000000000")
	k := model.APIKey{UserID: u.ID, Kind: model.KeyKindUser, KeyCipher: "x",
		KeyHash: Hash(plain), Name: "s", Status: KeyStatusEnabled, ExpiredAt: &past,
		LastUsedAt: &past}
	if err := gdb.Create(&k).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := Authenticate(plain); err != ErrKeyExpired {
		t.Fatalf("自建过期应 ErrKeyExpired，实际 %v", err)
	}
	var got model.APIKey
	if err := gdb.First(&got, k.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.ExpiredAt == nil || got.ExpiredAt.Sub(past).Abs() > time.Second {
		t.Fatalf("自建 KEY 的 expired_at 不得被改，实际 %v", got.ExpiredAt)
	}
}

// TestTouchKey_ThrottleAndCleanup 断言节流：间隔内二次调用不落库。
func TestTouchKey_ThrottleAndCleanup(t *testing.T) {
	gdb := withHKDB(t)
	u := model.User{Username: "hk-touch", Balance: 1000}
	if err := gdb.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	_, k := seedHostedKey(t, gdb, u.ID, KeyStatusEnabled, nil, nil)

	now := time.Now()
	touchKey(&k, now)
	var first model.APIKey
	if err := gdb.First(&first, k.ID).Error; err != nil {
		t.Fatal(err)
	}
	if first.LastUsedAt == nil {
		t.Fatal("首次 touch 必须落库")
	}

	// 间隔内第二次：不落库（last_used_at 不变）
	touchMu.Lock()
	touchAt[k.ID] = now // 强制视为刚写过
	touchMu.Unlock()
	later := now.Add(time.Minute)
	touchKey(&k, later)
	var second model.APIKey
	if err := gdb.First(&second, k.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !second.LastUsedAt.Equal(*first.LastUsedAt) {
		t.Fatalf("节流窗口内不得落库：first=%v second=%v", first.LastUsedAt, second.LastUsedAt)
	}
}

// DSNOf 独立命名，避免与 potential future testutil 导入冲突。
func DSNOf(t *testing.T) string {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("LD_TEST_DSN"))
	if dsn == "" {
		t.Skip("未设置 LD_TEST_DSN，跳过数据库集成用例")
	}
	return dsn
}

// TestAuthenticate_StorageErrorIsUnavailable 断言存储层错误被包装成
// ErrAuthUnavailable（中间件据此回 503），而不是原始错误（会被默认分支
// 折成「密钥非法 401」—— 那会让接入方误以为凭证失效去换钥）。
func TestAuthenticate_StorageErrorIsUnavailable(t *testing.T) {
	// 用真实连接后**关闭连接池**制造查询期错误：gorm.Open 会立刻 ping，
	// 指向坏端口在 Open 就失败，测不到查询期路径。
	gdb := withHKDB(t)
	sqlDB, err := gdb.DB()
	if err != nil {
		t.Fatalf("取连接池失败: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("关闭连接池失败: %v", err)
	}

	if _, err := Authenticate("ld-whatever"); !errors.Is(err, ErrAuthUnavailable) {
		t.Fatalf("存储错误必须包装成 ErrAuthUnavailable，实际 %v", err)
	}
}
