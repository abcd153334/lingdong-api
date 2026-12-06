package modelfield

import (
	"encoding/json"
	"testing"
)

type fieldOption struct {
	Value string `json:"value"`
}

// 类型模板的 optionDefaults 只能引用 capabilities.fields 已声明的取值，
// 否则同一份“画幅/分辨率/格式”词表会分裂成两份真相。
func TestTemplatesUseCatalogOptionValues(t *testing.T) {
	c, err := load()
	if err != nil {
		t.Fatalf("加载目录失败: %v", err)
	}
	valuesOf := func(path string) map[string]bool {
		raw, ok := c.Capabilities.Fields[path]
		if !ok {
			t.Fatalf("capabilities.fields 缺少 %s", path)
		}
		var field struct {
			Options []fieldOption `json:"options"`
		}
		if err := json.Unmarshal(raw, &field); err != nil {
			t.Fatalf("解析 %s 失败: %v", path, err)
		}
		out := make(map[string]bool, len(field.Options))
		for _, option := range field.Options {
			out[option.Value] = true
		}
		return out
	}

	checks := []struct {
		field  string
		values []string
	}{
		{"image.aspects", c.Templates["image"].OptionDefaults.Aspects},
		{"video.aspects", c.Templates["video"].OptionDefaults.Aspects},
		{"video.resolutions", c.Templates["video"].OptionDefaults.Resolutions},
		{"tts.formats", c.Templates["tts"].OptionDefaults.Formats},
	}
	for _, check := range checks {
		allowed := valuesOf(check.field)
		for _, value := range check.values {
			if !allowed[value] {
				t.Fatalf("模板取值 %q 不在 capabilities.fields.%s 的 options 中", value, check.field)
			}
		}
	}
}

func TestTemplateParamsAreAddressable(t *testing.T) {
	c, err := load()
	if err != nil {
		t.Fatalf("加载目录失败: %v", err)
	}
	for modality, template := range c.Templates {
		if len(template.Operations) == 0 {
			t.Fatalf("模板 %s 缺少 operations", modality)
		}
		for _, param := range template.Params {
			if param.Key == "" || param.Label == "" || param.Control == "" || param.Type == "" {
				t.Fatalf("模板 %s 的参数 %q 缺少 key/label/control/type", modality, param.Key)
			}
			if param.Target == nil || param.Target.Name == "" {
				t.Fatalf("模板 %s 的参数 %q 缺少 target", modality, param.Key)
			}
			if param.Target.In != "body" && param.Target.In != "query" && param.Target.In != "form" {
				t.Fatalf("模板 %s 的参数 %q target.in 非法: %s", modality, param.Key, param.Target.In)
			}
		}
	}
}
