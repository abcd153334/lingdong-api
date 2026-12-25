package presets

import (
	"testing"

	"lingdong-api/internal/modelcap"
)

func boolPtr(b bool) *bool { return &b }

func TestApplyPresetCapabilityMaskTriState(t *testing.T) {
	rules := modelcap.Rules{Image: &modelcap.ImageRules{Edit: true, MaskField: "keep_me"}}
	cap := &presetCapability{EditMask: boolPtr(false), EditRegion: boolPtr(true)}
	applyPresetCapability(&rules, cap)
	if rules.Image.EditMask == nil || *rules.Image.EditMask != false {
		t.Fatalf("apply 应写入显式 editMask=false，实际 %+v", rules.Image.EditMask)
	}
	if rules.Image.EditRegion == nil || *rules.Image.EditRegion != true {
		t.Fatalf("apply 应写入显式 editRegion=true，实际 %+v", rules.Image.EditRegion)
	}
	if rules.Image.MaskField != "keep_me" {
		t.Fatalf("apply 不应改动 rules.Image.MaskField，实际 %q", rules.Image.MaskField)
	}
}

func TestMergePresetCapabilityMaskOnlyFillsNil(t *testing.T) {
	rules := modelcap.Rules{Image: &modelcap.ImageRules{Edit: true}}
	preset := &presetCapability{EditMask: boolPtr(false), EditRegion: boolPtr(true)}

	// 管理员未声明（nil）：预设补齐显式 false / true。
	mergePresetCapability(&rules, preset)
	if rules.Image.EditMask == nil || *rules.Image.EditMask {
		t.Fatalf("nil editMask 应被预设 false 补齐")
	}
	if rules.Image.EditRegion == nil || !*rules.Image.EditRegion {
		t.Fatalf("nil editRegion 应被预设 true 补齐")
	}

	// 管理员已显式设置 true / false：后组预设不得覆盖（含 false 不被覆盖）。
	rules.Image.EditMask = boolPtr(true)
	rules.Image.EditRegion = boolPtr(false)
	mergePresetCapability(&rules, preset)
	if rules.Image.EditMask == nil || !*rules.Image.EditMask {
		t.Fatalf("管理员显式 editMask=true 被预设覆盖")
	}
	if rules.Image.EditRegion == nil || *rules.Image.EditRegion {
		t.Fatalf("管理员显式 editRegion=false 被预设覆盖")
	}
	if rules.Image.MaskField != "" {
		t.Fatalf("预设合并不得写入 maskField，实际 %q", rules.Image.MaskField)
	}
}
