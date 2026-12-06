package db

import (
	"encoding/json"
	"testing"
)

func TestApplyGroupStorageDefaults(t *testing.T) {
	raw := json.RawMessage(`{
		"default": 1000000,
		"vip": {"discount":900000},
		"svip": {"discount":800000,"storage_mb":0,"retention_days":0},
		"ssvip": {"discount":700000,"storage_mb":1024},
		"custom": {"discount":950000}
	}`)
	next, changed, err := applyGroupStorageDefaults(raw)
	if err != nil {
		t.Fatalf("applyGroupStorageDefaults 失败: %v", err)
	}
	if !changed {
		t.Fatal("应发生回填")
	}
	var groups map[string]map[string]json.RawMessage
	if err := json.Unmarshal(next, &groups); err != nil {
		t.Fatalf("结果不是对象: %v", err)
	}
	// 旧整数 → 默认值 + 保留折扣。
	var def struct {
		Discount      int64 `json:"discount"`
		StorageMB     int64 `json:"storage_mb"`
		RetentionDays int64 `json:"retention_days"`
	}
	if err := json.Unmarshal(mustMarshal(t, groups["default"]), &def); err != nil {
		t.Fatalf("default 解析失败: %v", err)
	}
	if def.Discount != 1_000_000 || def.StorageMB != 5120 || def.RetentionDays != 180 {
		t.Fatalf("default 默认值错误: %+v", def)
	}
	// 对象缺字段 → 补默认值。
	var vip struct {
		StorageMB     int64 `json:"storage_mb"`
		RetentionDays int64 `json:"retention_days"`
	}
	if err := json.Unmarshal(mustMarshal(t, groups["vip"]), &vip); err != nil {
		t.Fatalf("vip 解析失败: %v", err)
	}
	if vip.StorageMB != 10240 || vip.RetentionDays != 360 {
		t.Fatalf("vip 默认值错误: %+v", vip)
	}
	// 显式 0 视为上一版 seed 默认值，升级时补默认值。
	var svip struct {
		StorageMB     int64 `json:"storage_mb"`
		RetentionDays int64 `json:"retention_days"`
	}
	if err := json.Unmarshal(mustMarshal(t, groups["svip"]), &svip); err != nil {
		t.Fatalf("svip 解析失败: %v", err)
	}
	if svip.StorageMB != 20480 || svip.RetentionDays != 720 {
		t.Fatalf("svip 默认值错误: %+v", svip)
	}
	// 已有非 0 容量、缺有效期 → 保留容量，只补默认有效期。
	var ssvip struct {
		StorageMB     int64 `json:"storage_mb"`
		RetentionDays int64 `json:"retention_days"`
	}
	if err := json.Unmarshal(mustMarshal(t, groups["ssvip"]), &ssvip); err != nil {
		t.Fatalf("ssvip 解析失败: %v", err)
	}
	if ssvip.StorageMB != 1024 || ssvip.RetentionDays != 720 {
		t.Fatalf("部分配置未按预期补齐: %+v", ssvip)
	}
	// 未知分组原样保留。
	if _, ok := groups["custom"]; !ok {
		t.Fatal("未知分组被删除")
	}
}

func TestApplyGroupStorageDefaultsNoop(t *testing.T) {
	cases := []string{
		`{"default":{"discount":1000000,"storage_mb":5120,"retention_days":180}}`,
		`{"unknown":1000000}`,
		`null`,
	}
	for _, c := range cases {
		next, changed, err := applyGroupStorageDefaults(json.RawMessage(c))
		if err != nil {
			t.Fatalf("%s 解析失败: %v", c, err)
		}
		if changed {
			t.Fatalf("%s 不应发生回填: %s", c, next)
		}
	}
	if _, _, err := applyGroupStorageDefaults(json.RawMessage(`not-json`)); err == nil {
		t.Fatal("坏 JSON 应返回错误")
	}
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal 失败: %v", err)
	}
	return b
}
