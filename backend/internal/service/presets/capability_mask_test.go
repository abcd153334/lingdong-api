package presets

import (
	"testing"

	"lingdong-api/internal/modelcap"
)

func boolPtr(b bool) *bool { return &b }

func TestApplyPresetCapabilityMaskAndEditRegion(t *testing.T) {
	rules := modelcap.Rules{Image: &modelcap.ImageRules{Edit: true, MaskField: "keep_me"}}
	cap := &presetCapability{MaskField: "mask_url", EditRegion: boolPtr(true)}
	applyPresetCapability(&rules, cap)
	if rules.Image.EditRegion == nil || !*rules.Image.EditRegion {
		t.Fatalf("apply 应写入显式 editRegion=true，实际 %+v", rules.Image.EditRegion)
	}
	if rules.Image.MaskField != "mask_url" {
		t.Fatalf("apply 应写入预设 maskField，实际 %q", rules.Image.MaskField)
	}
}

func TestMergePresetCapabilityMaskOnlyFillsBlank(t *testing.T) {
	rules := modelcap.Rules{Image: &modelcap.ImageRules{Edit: true}}
	preset := &presetCapability{MaskField: "mask_url", EditRegion: boolPtr(true)}

	// 管理员未声明（空）：预设补齐 maskField / editRegion。
	mergePresetCapability(&rules, preset)
	if rules.Image.MaskField != "mask_url" {
		t.Fatalf("空 maskField 应被预设补齐，实际 %q", rules.Image.MaskField)
	}
	if rules.Image.EditRegion == nil || !*rules.Image.EditRegion {
		t.Fatalf("nil editRegion 应被预设 true 补齐")
	}

	// 管理员已显式设置：后组预设不得覆盖。
	rules.Image.MaskField = "keep_me"
	rules.Image.EditRegion = boolPtr(false)
	mergePresetCapability(&rules, preset)
	if rules.Image.MaskField != "keep_me" {
		t.Fatalf("管理员显式 maskField 被预设覆盖：%q", rules.Image.MaskField)
	}
	if rules.Image.EditRegion == nil || *rules.Image.EditRegion {
		t.Fatalf("管理员显式 editRegion=false 被预设覆盖")
	}
}
