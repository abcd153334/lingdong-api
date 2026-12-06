package tiercfg

import "testing"

func TestValidateAndDesired(t *testing.T) {
	names := map[string]struct{}{"default": {}, "vip": {}, "svip": {}}
	c := Normalize(Config{Groups: map[string]GroupRule{
		"vip":  {Threshold: 100_000_000, Auto: true},
		"svip": {Threshold: 500_000_000, Auto: true},
	}})
	if err := Validate(c, names); err != nil {
		t.Fatalf("合法配置被拒绝: %v", err)
	}
	if !Active(c) {
		t.Fatal("有非 default 自动组时应为活跃")
	}
	if l, ok := Desired(c, 0); !ok || l.Group != "default" {
		t.Fatalf("0 应命中 default，实际 %+v %v", l, ok)
	}
	if l, ok := Desired(c, 100_000_000); !ok || l.Group != "vip" {
		t.Fatalf("阈值应命中 vip，实际 %+v %v", l, ok)
	}
	if l, ok := Desired(c, 900_000_000); !ok || l.Group != "svip" {
		t.Fatalf("超最高阈值应命中 svip，实际 %+v %v", l, ok)
	}
	levels := Levels(c)
	if len(levels) != 3 || levels[0].Group != "default" || levels[2].Group != "svip" {
		t.Fatalf("档位排序错误: %+v", levels)
	}
}

func TestValidateRejects(t *testing.T) {
	names := map[string]struct{}{"default": {}, "vip": {}}
	cases := []struct {
		name string
		c    Config
	}{
		{"缺 default", Config{Groups: map[string]GroupRule{"vip": {1, true}}}},
		{"default 非 0", Config{Groups: map[string]GroupRule{"default": {1, true}}}},
		{"default 未启用", Config{Groups: map[string]GroupRule{"default": {0, false}, "vip": {1, true}}}},
		{"重复阈值", Config{Groups: map[string]GroupRule{"default": {0, true}, "vip": {0, true}}}},
		{"未知分组", Config{Groups: map[string]GroupRule{"default": {0, true}, "nope": {1, true}}}},
		{"负数", Config{Groups: map[string]GroupRule{"default": {0, true}, "vip": {-1, true}}}},
		{"自动组额度为 0", Config{Groups: map[string]GroupRule{"default": {0, true}, "vip": {0, true}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := Validate(tc.c, names); err == nil {
				t.Fatalf("应拒绝：%+v", tc.c)
			}
		})
	}
}

func TestDisabledGroupIgnored(t *testing.T) {
	c := Normalize(Config{Groups: map[string]GroupRule{
		"vip": {Threshold: 100_000_000, Auto: false},
	}})
	if Active(c) {
		t.Fatal("只有 default 与关闭的 vip 时不应活跃")
	}
	if got := Levels(c); len(got) != 1 || got[0].Group != "default" {
		t.Fatalf("关闭的组不应成为档位: %+v", got)
	}
	// 关闭组保留阈值是合法的
	if err := Validate(c, map[string]struct{}{"default": {}, "vip": {}}); err != nil {
		t.Fatalf("关闭组保留阈值应合法: %v", err)
	}
}
