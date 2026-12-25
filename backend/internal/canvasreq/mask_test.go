package canvasreq

import (
	"testing"

	"lingdong-api/internal/modelcontract"
)

func maskTestModel(maskField string) modelcontract.ModelElement {
	model := testModel()
	if model.Capabilities.Image == nil {
		model.Capabilities.Image = &modelcontract.CapabilitiesImage{}
	}
	model.Capabilities.Image.MaskField = maskField
	return model
}

func TestImageMaskFieldDirectAndNotUnsupported(t *testing.T) {
	model := maskTestModel("mask_image")
	values := map[string]any{
		"prompt":     "改图",
		"size":       "1024x1024",
		"mask_image": "https://cdn/mask.png",
	}
	issues := Validate(model, modelcontract.ImageGenerate, values)
	if len(issues) != 0 {
		t.Fatalf("动态蒙版字段不应被当作未声明或缺失参数：%+v", issues)
	}
	if dropped := UnsupportedKeys(model, modelcontract.ImageGenerate, values); len(dropped) != 0 {
		t.Fatalf("动态蒙版字段不应报未声明：%+v", dropped)
	}
	body, _, err := BuildBody(model, modelcontract.ImageGenerate, values)
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	if body["mask_image"] != "https://cdn/mask.png" {
		t.Fatalf("应按配置字段直通，实际 %+v", body)
	}
	if _, ok := body["mask_url"]; ok {
		t.Fatal("不得额外产生默认字段 mask_url")
	}
}
