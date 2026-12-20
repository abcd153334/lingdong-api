package canvasapi

import (
	"reflect"
	"testing"
)

// 本地模型分池判据是纯函数：达到上限的类型必须被 block，未达上限/未知类型一律放行。

func TestBlockedLocalModelKinds(t *testing.T) {
	cases := []struct {
		name    string
		running map[string]int
		want    []string
	}{
		{"空跑量不 block", map[string]int{}, []string{}},
		{"未达上限不 block", map[string]int{"image": 1, "video": 0, "audio": 0}, []string{}},
		{"达到上限即 block", map[string]int{"image": 2}, []string{"image"}},
		{"音频超过上限仍 block", map[string]int{"audio": 2}, []string{"audio"}},
		{"多类型同时满额", map[string]int{"image": 2, "audio": 1}, []string{"audio", "image"}},
		{"已退休类型不参与判定", map[string]int{"video": 3}, []string{}},
		{"未知类型不参与判定", map[string]int{"unknown": 99}, []string{}},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			got := blockedLocalModelKinds(item.running)
			if !reflect.DeepEqual(got, item.want) {
				t.Fatalf("blockedLocalModelKinds(%v) = %v, want %v", item.running, got, item.want)
			}
		})
	}
}

func TestLocalModelMaxConcurrency(t *testing.T) {
	// 管理台旧字段 `concurrency` 必须等于分池上限的最大值（当前图片池 2）。
	if got := localModelMaxConcurrency(); got != 2 {
		t.Fatalf("localModelMaxConcurrency() = %d, want 2", got)
	}
}
