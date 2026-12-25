package contractderive

import (
	"encoding/json"
	"testing"

	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/modelcontract"
)

func TestContractCapabilitiesImageMaskFieldAndEditRegion(t *testing.T) {
	edit := true
	mk := func(maskField string, editRegion *bool) modelcap.Rules {
		return modelcap.Rules{Image: &modelcap.ImageRules{
			Edit:       edit,
			EditRegion: editRegion,
			MaskField:  maskField,
		}}
	}
	marshalCaps := func(rules modelcap.Rules) map[string]any {
		t.Helper()
		caps := contractCapabilities(modelcontract.ModelCapabilityImage, rules, nil)
		raw, err := json.Marshal(caps)
		if err != nil {
			t.Fatalf("marshal capabilities: %v", err)
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatalf("unmarshal capabilities: %v", err)
		}
		img, ok := obj["image"].(map[string]any)
		if !ok {
			t.Fatalf("缺少 image 能力块: %s", string(raw))
		}
		return img
	}

	// 1. 留空统一默认 mask；editRegion 显式声明正常输出；editMask 不再出现在契约。
	img := marshalCaps(mk("", boolPtr(true)))
	if _, exists := img["editMask"]; exists {
		t.Fatalf("契约不应再输出 editMask，实际 %v", img["editMask"])
	}
	if img["editRegion"] != true {
		t.Fatalf("editRegion 应输出 true，实际 %v", img["editRegion"])
	}
	if img["maskField"] != "mask" {
		t.Fatalf("留空 maskField 默认应为 mask，实际 %v", img["maskField"])
	}

	// 2. 显式配置（如多米内置模型 mask_url）优先。
	img = marshalCaps(mk("mask_url", nil))
	if img["maskField"] != "mask_url" {
		t.Fatalf("显式 maskField 应保留，实际 %v", img["maskField"])
	}

	// 3. 管理员显式自定义字段优先。
	img = marshalCaps(mk("mask_custom", nil))
	if img["maskField"] != "mask_custom" {
		t.Fatalf("显式 maskField 应优先，实际 %v", img["maskField"])
	}

	// 4. 未开启 edit 时 editRegion 即使声明 true 也收敛为 false；未声明（nil）保持缺省不输出。
	rulesOff := mk("", boolPtr(true))
	rulesOff.Image.Edit = false
	img = marshalCaps(rulesOff)
	if img["editRegion"] != false {
		t.Fatalf("edit=false 时 editRegion 应为 false，实际 %v", img["editRegion"])
	}
	rulesDefault := mk("", nil)
	img = marshalCaps(rulesDefault)
	if _, exists := img["editRegion"]; exists {
		t.Fatalf("未声明 editRegion（nil）不应输出键，实际 %v", img["editRegion"])
	}
}
