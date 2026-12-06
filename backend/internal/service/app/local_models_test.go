package app

import (
	"encoding/json"
	"testing"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
	"lingdong-api/internal/service/grouptier"
)

func setLocalModelsCfg(t *testing.T, discount map[string]int64, tiers map[string]any) {
	t.Helper()
	set := func(key string, v any) {
		raw, _ := json.Marshal(v)
		conf.System().Set(key, raw)
	}
	set("group_discount", discount)
	set("group_tiers", tiers)
}

func tierCfg(groups map[string]any) map[string]any {
	return map[string]any{"groups": groups}
}

func activeTiers() map[string]any {
	return tierCfg(map[string]any{
		"default": map[string]any{"threshold": 0, "auto": true},
		"vip":     map[string]any{"threshold": 100_000_000, "auto": true},
	})
}

func inactiveTiers() map[string]any {
	return tierCfg(map[string]any{
		"default": map[string]any{"threshold": 0, "auto": true},
	})
}

func appWithMode(mode, minGroup string) *model.App {
	return &model.App{Slug: "default", LocalModelsMode: mode, LocalModelsMinGroup: minGroup}
}

func TestEvaluateLocalModels(t *testing.T) {
	t.Cleanup(func() { setLocalModelsCfg(t, map[string]int64{"default": 1_000_000}, inactiveTiers()) })
	setLocalModelsCfg(t, map[string]int64{"default": 1_000_000, "vip": 900_000}, activeTiers())

	cases := []struct {
		name    string
		app     *model.App
		group   string
		allowed bool
		reason  string
	}{
		{name: "off", app: appWithMode(LocalModelsOff, ""), group: "vip", allowed: false, reason: LocalModelsReasonDisabled},
		{name: "all", app: appWithMode(LocalModelsAll, ""), group: "default", allowed: true, reason: LocalModelsReasonAll},
		{name: "group reached", app: appWithMode(LocalModelsGroup, "vip"), group: "vip", allowed: true, reason: LocalModelsReasonGroupReached},
		{name: "group not reached", app: appWithMode(LocalModelsGroup, "vip"), group: "default", allowed: false, reason: LocalModelsReasonGroupNotReached},
		// 用户分组不在活跃档位：不能按阈值 0 处理，必须 fail-closed。
		{name: "unknown group", app: appWithMode(LocalModelsGroup, "vip"), group: "internal", allowed: false, reason: LocalModelsReasonGroupNotReached},
		// 门槛指向未知分组 / default：配置非法。
		{name: "unknown min group", app: appWithMode(LocalModelsGroup, "nope"), group: "vip", allowed: false, reason: LocalModelsReasonConfigInvalid},
		{name: "default min group", app: appWithMode(LocalModelsGroup, "default"), group: "vip", allowed: false, reason: LocalModelsReasonConfigInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateLocalModels(tc.app, tc.group)
			if got.Allowed != tc.allowed || got.Reason != tc.reason {
				t.Fatalf("allowed/reason = %v/%s，期望 %v/%s", got.Allowed, got.Reason, tc.allowed, tc.reason)
			}
		})
	}
}

func TestEvaluateLocalModelsGroupUpgradeDisabled(t *testing.T) {
	t.Cleanup(func() { setLocalModelsCfg(t, map[string]int64{"default": 1_000_000}, inactiveTiers()) })
	setLocalModelsCfg(t, map[string]int64{"default": 1_000_000}, inactiveTiers())

	got := EvaluateLocalModels(appWithMode(LocalModelsGroup, "vip"), "vip")
	if got.Allowed || got.Reason != LocalModelsReasonConfigInvalid {
		t.Fatalf("分组升级未启用时应 fail-closed，实际 %v/%s", got.Allowed, got.Reason)
	}
}

func TestApplyLocalModelsProgress(t *testing.T) {
	p := &LocalModelsPolicy{
		Mode:         LocalModelsGroup,
		MinGroup:     "svip",
		CurrentGroup: "vip",
		Reason:       LocalModelsReasonGroupNotReached,
	}
	progress := grouptier.Progress{
		Enabled:   true,
		TotalPaid: 120_000_000,
		Levels: []grouptier.LevelView{
			{Group: "default", Threshold: 0, Reached: true},
			{Group: "vip", Threshold: 100_000_000, Discount: 950_000, Reached: true, Current: true},
			{Group: "svip", Threshold: 500_000_000, Discount: 900_000},
		},
	}
	ApplyLocalModelsProgress(p, progress)
	if p.Unlock == nil {
		t.Fatal("未达标时应生成解锁进度")
	}
	if p.Unlock.RequiredGroup != "svip" || p.Unlock.RequiredThreshold != 500_000_000 {
		t.Fatalf("解锁门槛不符: %+v", p.Unlock)
	}
	if p.Unlock.Remaining != 380_000_000 || p.Unlock.Percent != 24 {
		t.Fatalf("剩余/百分比不符: %+v", p.Unlock)
	}
	// default 是兜底档，不进入进度条里程碑。
	if len(p.Unlock.Levels) != 2 {
		t.Fatalf("里程碑应只有 vip/svip，实际 %+v", p.Unlock.Levels)
	}
	if p.Unlock.Levels[1].Discount != 900_000 {
		t.Fatalf("档位折扣必须下发，实际 %+v", p.Unlock.Levels[1])
	}
}

func TestApplyLocalModelsProgressSkipsWhenAllowed(t *testing.T) {
	p := &LocalModelsPolicy{Mode: LocalModelsGroup, MinGroup: "vip", Allowed: true}
	ApplyLocalModelsProgress(p, grouptier.Progress{Enabled: true, Levels: []grouptier.LevelView{
		{Group: "vip", Threshold: 100_000_000},
	}})
	if p.Unlock != nil {
		t.Fatal("已解锁时不应下发进度")
	}
}

func TestNormalizeLocalModelsInput(t *testing.T) {
	t.Cleanup(func() { setLocalModelsCfg(t, map[string]int64{"default": 1_000_000}, inactiveTiers()) })
	setLocalModelsCfg(t, map[string]int64{"default": 1_000_000, "vip": 900_000}, activeTiers())

	if min, msg := NormalizeLocalModelsInput("off", "vip"); min != "" || msg != "" {
		t.Fatalf("off 必须清空 min_group，实际 %q/%q", min, msg)
	}
	if min, msg := NormalizeLocalModelsInput("all", ""); min != "" || msg != "" {
		t.Fatalf("all 应通过，实际 %q/%q", min, msg)
	}
	if min, msg := NormalizeLocalModelsInput("group", "vip"); min != "vip" || msg != "" {
		t.Fatalf("group+vip 应通过，实际 %q/%q", min, msg)
	}
	if _, msg := NormalizeLocalModelsInput("group", ""); msg == "" {
		t.Fatal("group 缺少 min_group 应报错")
	}
	if _, msg := NormalizeLocalModelsInput("group", "default"); msg == "" {
		t.Fatal("group 指向 default 应报错")
	}
	if _, msg := NormalizeLocalModelsInput("oops", ""); msg == "" {
		t.Fatal("非法 mode 应报错")
	}
}

func TestAdminLocalModelsOfHidesDefaultGroup(t *testing.T) {
	t.Cleanup(func() { setLocalModelsCfg(t, map[string]int64{"default": 1_000_000}, inactiveTiers()) })
	setLocalModelsCfg(t, map[string]int64{"default": 1_000_000, "vip": 900_000}, activeTiers())

	v := AdminLocalModelsOf(appWithMode(LocalModelsGroup, "vip"))
	if !v.GroupUpgradeEnabled || len(v.Groups) != 1 || v.Groups[0].Name != "vip" {
		t.Fatalf("运营视图应只含非 default 档位，实际 %+v", v)
	}
	// 非 group 模式不回填 min_group。
	v = AdminLocalModelsOf(appWithMode(LocalModelsAll, "vip"))
	if v.MinGroup != "" {
		t.Fatalf("all 模式不应回填 min_group，实际 %q", v.MinGroup)
	}
}
