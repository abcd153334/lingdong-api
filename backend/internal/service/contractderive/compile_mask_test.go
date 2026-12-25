package contractderive

import (
	"encoding/json"
	"testing"

	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/modelcontract"
)

func TestContractCapabilitiesImageMaskFieldAndTriState(t *testing.T) {
	edit := true
	mk := func(maskField string, editMask, editRegion *bool) modelcap.Rules {
		return modelcap.Rules{Image: &modelcap.ImageRules{
			Edit:       edit,
			EditMask:   editMask,
			EditRegion: editRegion,
			MaskField:  maskField,
		}}
	}
	marshalCaps := func(rules modelcap.Rules, facts []BindingFacts) map[string]any {
		t.Helper()
		caps := contractCapabilities(modelcontract.ModelCapabilityImage, rules, nil, facts)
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

	// 1. 显式 false 必须序列化出来，不能被 omitempty 吞掉；grsai 唯一绑定默认 mask。
	img := marshalCaps(mk("", boolPtr(false), boolPtr(true)), []BindingFacts{{AdapterID: "grsai"}})
	v, exists := img["editMask"]
	if !exists || v != false {
		t.Fatalf("editMask 应显式输出 false，实际 exists=%v value=%v", exists, v)
	}
	if img["editRegion"] != true {
		t.Fatalf("editRegion 应输出 true，实际 %v", img["editRegion"])
	}
	if img["maskField"] != "mask" {
		t.Fatalf("grsai 唯一绑定时契约 maskField 应为 mask，实际 %v", img["maskField"])
	}

	// 2. 混合适配器绑定契约默认回落 mask_url；真实出站仍按候选逐个解析。
	img = marshalCaps(mk("", boolPtr(false), nil), []BindingFacts{{AdapterID: "grsai"}, {AdapterID: "duomiapi"}})
	if img["maskField"] != "mask_url" {
		t.Fatalf("混合 facts 契约 maskField 应为 mask_url，实际 %v", img["maskField"])
	}

	// 3. 管理员显式 maskField 优先于绑定适配器。
	img = marshalCaps(mk("mask_custom", nil, nil), []BindingFacts{{AdapterID: "grsai"}})
	if img["maskField"] != "mask_custom" {
		t.Fatalf("显式 maskField 应优先，实际 %v", img["maskField"])
	}

	// 4. 未开启 edit 时 editMask 即使声明 true 也收敛为 false；未声明（nil）保持缺省不输出。
	rulesOff := mk("", boolPtr(true), nil)
	rulesOff.Image.Edit = false
	img = marshalCaps(rulesOff, nil)
	if img["editMask"] != false {
		t.Fatalf("edit=false 时 editMask 应为 false，实际 %v", img["editMask"])
	}
	if _, exists := img["editRegion"]; exists {
		t.Fatalf("未声明 editRegion（nil）不应输出键，实际 %v", img["editRegion"])
	}
}
