package groupcfg

import (
	"encoding/json"
	"testing"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/pkg/money"
)

func reload(t *testing.T, raw string) {
	t.Helper()
	prev := conf.System().All()
	t.Cleanup(func() { conf.System().Reload(prev) })
	conf.System().Reload(map[string]json.RawMessage{
		"group_discount": json.RawMessage(raw),
	})
}

func TestDecodeLegacyAndObject(t *testing.T) {
	rules, err := Decode(json.RawMessage(`{"default":1000000,"vip":{"discount":900000,"storage_mb":10240,"retention_days":365}}`))
	if err != nil {
		t.Fatalf("Decode 失败: %v", err)
	}
	if rules["default"].Discount != 1_000_000 || rules["default"].StorageMB != 0 {
		t.Fatalf("旧整数未正确归一: %+v", rules["default"])
	}
	if rules["vip"].Discount != 900_000 || rules["vip"].StorageMB != 10240 || rules["vip"].RetentionDays != 365 {
		t.Fatalf("对象形状解析错误: %+v", rules["vip"])
	}
}

func TestDefaultStorageAllocations(t *testing.T) {
	got := DefaultStorageAllocations()
	want := map[string]StorageAllocation{
		"default": {StorageMB: 5120, RetentionDays: 180},
		"vip":     {StorageMB: 10240, RetentionDays: 360},
		"svip":    {StorageMB: 20480, RetentionDays: 720},
		"ssvip":   {StorageMB: 51200, RetentionDays: 720},
	}
	for name, w := range want {
		if got[name] != w {
			t.Fatalf("%s 默认分配 = %+v，期望 %+v", name, got[name], w)
		}
	}
}

func TestValidateStorageCombination(t *testing.T) {
	ok := map[string]Rule{
		"default": {Discount: money.Scale},
		"vip":     {Discount: 900_000, StorageMB: 10240, RetentionDays: 365},
	}
	if err := Validate(ok); err != nil {
		t.Fatalf("合法配置被拒绝: %v", err)
	}
	bad := []map[string]Rule{
		{"vip": {Discount: money.Scale}},
		{"default": {Discount: 0}},
		{"default": {Discount: money.Scale, StorageMB: -1}},
		{"default": {Discount: money.Scale, StorageMB: 1, RetentionDays: 0}},
		{"default": {Discount: money.Scale, StorageMB: 1, RetentionDays: 3651}},
		{"default": {Discount: money.Scale, StorageMB: 0, RetentionDays: 1}},
	}
	for i, m := range bad {
		if err := Validate(m); err == nil {
			t.Fatalf("非法配置 #%d 未被拒绝: %+v", i, m)
		}
	}
}

func TestStoragePolicyFailsClosed(t *testing.T) {
	reload(t, `{"default":{"discount":1000000,"storage_mb":0,"retention_days":0},
		"vip":{"discount":900000,"storage_mb":10240,"retention_days":365},
		"bad":{"discount":900000,"storage_mb":1024,"retention_days":0}}`)
	if _, ok := StoragePolicy("vip"); !ok {
		t.Fatal("vip 应可用")
	}
	for _, g := range []string{"default", "bad", "missing"} {
		if p, ok := StoragePolicy(g); ok {
			t.Fatalf("%s 不应可用: %+v", g, p)
		}
	}
}

func TestNormalizeSubmissionPreservesStorageForLegacyNumber(t *testing.T) {
	prev := json.RawMessage(`{"default":{"discount":1000000,"storage_mb":0,"retention_days":0},
		"vip":{"discount":900000,"storage_mb":10240,"retention_days":365}}`)
	next := json.RawMessage(`{"default":1000000,"vip":850000}`)
	merged, err := NormalizeSubmission(next, prev)
	if err != nil {
		t.Fatalf("NormalizeSubmission 失败: %v", err)
	}
	var rules map[string]Rule
	if err := json.Unmarshal(merged, &rules); err != nil {
		t.Fatalf("结果不是对象形状: %v", err)
	}
	if rules["vip"].Discount != 850_000 || rules["vip"].StorageMB != 10240 || rules["vip"].RetentionDays != 365 {
		t.Fatalf("旧提交未保留存储字段: %+v", rules["vip"])
	}
}

func TestDiscountsTriState(t *testing.T) {
	reload(t, `{"default":1000000,"vip":900000}`)
	if got := Discounts(); len(got) != 2 || got["vip"] != 900_000 {
		t.Fatalf("旧整数折扣解析错误: %+v", got)
	}
	reload(t, `{"default":{"discount":0}}`)
	if got := Discounts(); got != nil {
		t.Fatalf("全非法折扣应返回 nil，实际 %+v", got)
	}
}
