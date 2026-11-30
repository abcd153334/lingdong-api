package presets

import (
	"encoding/json"
	"testing"
)

// TestNextMarkerOnSkip 锁住「失败不升版、到顶才放弃」这条语义。
//
// 这是出厂绑定能自愈的关键：以前失败也写目标版本，于是补好渠道后重启
// 永远不会再补绑定（标记说"已完成"）。这条用例就是为了防止那个行为回来。
func TestNextMarkerOnSkip(t *testing.T) {
	const target = 1
	prev := presetMarker{Version: 0}

	// 第 1、2 次：保持原版本，累计 attempts，留下原因。
	for i := 1; i < presetRetryLimit; i++ {
		next, giveUp := nextMarkerOnSkip(prev, target, "channel_name_taken")
		if giveUp {
			t.Fatalf("第 %d 次不应放弃（上限 %d）", i, presetRetryLimit)
		}
		if next.Version != prev.Version {
			t.Fatalf("第 %d 次不应升版：prev=%d next=%d（升版=下次启动不再重试）", i, prev.Version, next.Version)
		}
		if next.Attempts != i {
			t.Fatalf("第 %d 次 attempts 应为 %d，实际 %d", i, i, next.Attempts)
		}
		if next.Pending != "channel_name_taken" {
			t.Fatalf("原因必须留存，实际 %q", next.Pending)
		}
		prev = next
	}

	// 到上限：写目标版本并放弃。
	next, giveUp := nextMarkerOnSkip(prev, target, "channel_name_taken")
	if !giveUp {
		t.Fatalf("第 %d 次应放弃", presetRetryLimit)
	}
	if next.Version != target {
		t.Fatalf("放弃时必须写目标版本（否则每次启动都重跑），实际 %d", next.Version)
	}
	if next.Attempts != presetRetryLimit {
		t.Fatalf("attempts 应为 %d，实际 %d", presetRetryLimit, next.Attempts)
	}
}

// TestPresetMarkerBackwardCompatible 锁住旧标记的解析：老实例里只有 {"version":N}。
//
// 没有这条，升级后 Attempts 会被解析成"结构不合法"或整段失败，
// 表现是所有组都重新走一遍 Seed（在已有数据上等于一次不必要的写入）。
func TestPresetMarkerBackwardCompatible(t *testing.T) {
	cases := []struct {
		raw          string
		wantVersion  int
		wantAttempts int
		wantPending  string
	}{
		{`{"version":2}`, 2, 0, ""},
		{`{"version":1,"at":"2026-11-29T00:00:00Z"}`, 1, 0, ""},
		{`{"version":0,"attempts":2,"pending":"channel_name_taken"}`, 0, 2, "channel_name_taken"},
	}
	for _, c := range cases {
		var mk presetMarker
		if err := json.Unmarshal([]byte(c.raw), &mk); err != nil {
			t.Fatalf("解析 %s 失败: %v", c.raw, err)
		}
		if mk.Version != c.wantVersion || mk.Attempts != c.wantAttempts || mk.Pending != c.wantPending {
			t.Fatalf("解析 %s 得到 %+v，期望 version=%d attempts=%d pending=%q",
				c.raw, mk, c.wantVersion, c.wantAttempts, c.wantPending)
		}
	}
}
