package canvasreq

import (
	"testing"

	"lingdong-api/internal/modelcontract"
)

func param(key, name string, typ modelcontract.ParamType) modelcontract.ParamElement {
	return modelcontract.ParamElement{
		Key:    key,
		Label:  key,
		Type:   typ,
		Target: modelcontract.Target{In: modelcontract.Body, Name: name},
	}
}

func testModel() modelcontract.ModelElement {
	required := true
	max := 10.0
	return modelcontract.ModelElement{
		Model:      "demo-1",
		Operations: []modelcontract.OperationElement{{Shape: "image.generate"}},
		Params: []modelcontract.ParamElement{
			{Key: "prompt", Label: "提示词", Type: modelcontract.ParamTypeString,
				Target: modelcontract.Target{In: modelcontract.Body, Name: "prompt"}, Required: &required},
			{Key: "size", Label: "尺寸", Type: modelcontract.ParamTypeString,
				Target:  modelcontract.Target{In: modelcontract.Body, Name: "size"},
				Options: []modelcontract.OptionElement{{Value: valueOf("1024x1024")}}},
			{Key: "seconds", Label: "时长", Type: modelcontract.ParamTypeNumber,
				Target: modelcontract.Target{In: modelcontract.Body, Name: "seconds"}, Max: &max},
			{Key: "refs", Label: "参考图", Type: modelcontract.Array,
				Target: modelcontract.Target{In: modelcontract.Body, Name: "image_urls"}},
		},
	}
}

func valueOf(v any) *modelcontract.Value {
	value := modelcontract.Value{}
	// Value 是联合类型，按契约 JSON 解一次最稳；这里直接构造字符串成员。
	if s, ok := v.(string); ok {
		value.String = &s
	}
	return &value
}

func TestValidate(t *testing.T) {
	model := testModel()
	values := map[string]any{
		"size":  "512x512",
		"ghost": "x",
	}
	issues := Validate(model, "image.generate", values)
	if len(issues) != 2 {
		t.Fatalf("want 2 issues (required/option), got %d: %+v", len(issues), issues)
	}
	codes := map[string]bool{}
	for _, issue := range issues {
		codes[issue.Code] = true
	}
	for _, want := range []string{CodeMissingRequired, CodeUnsupportedOption} {
		if !codes[want] {
			t.Fatalf("missing issue code %s: %+v", want, issues)
		}
	}
	// 未声明键不报错（与桌面 buildContractBody 一致），但必须能被识别出来。
	if dropped := UnsupportedKeys(model, modelcontract.ImageGenerate, values); len(dropped) != 1 || dropped[0] != "ghost" {
		t.Fatalf("undeclared keys wrong: %+v", dropped)
	}
}

func TestUnsupportedKeysFormatAlias(t *testing.T) {
	formatModel := modelcontract.ModelElement{
		Model:  "tts-format",
		Params: []modelcontract.ParamElement{{Key: "format"}},
	}
	values := map[string]any{"format": "wav", "response_format": "wav"}
	if dropped := UnsupportedKeys(formatModel, modelcontract.AudioSpeech, values); len(dropped) != 0 {
		t.Fatalf("format/response_format 互为别名不应告警: %+v", dropped)
	}
	responseFormatModel := modelcontract.ModelElement{
		Model:  "tts-response-format",
		Params: []modelcontract.ParamElement{{Key: "response_format"}},
	}
	if dropped := UnsupportedKeys(responseFormatModel, modelcontract.AudioSpeech, values); len(dropped) != 0 {
		t.Fatalf("format/response_format 互为别名不应告警: %+v", dropped)
	}
}

func TestBuildBodyPlacesArraysAndDropsEmpty(t *testing.T) {
	model := testModel()
	body, _, err := BuildBody(model, "image.generate", map[string]any{
		"prompt": "a cat",
		"refs":   []any{"u1", nil, "u2"},
	})
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	if body["model"] != "demo-1" || body["prompt"] != "a cat" {
		t.Fatalf("model/prompt not placed: %+v", body)
	}
	refs, ok := body["image_urls"].([]any)
	if !ok || len(refs) != 2 {
		t.Fatalf("array not normalized: %+v", body["image_urls"])
	}
}

func TestBuildBodyRejectsUnsupportedShape(t *testing.T) {
	if _, _, err := BuildBody(testModel(), "video.generate", map[string]any{"prompt": "x"}); err == nil {
		t.Fatal("want error for unsupported shape")
	}
}

// 参考素材在 canvasmedia 里是 []string：必须扁平落位，不能被包成 [[]string]。
// 这条用例锁定 Go 与 TS `normalizeContractArray` 的同一语义。
func TestBuildBodyNormalizesTypedStringSlices(t *testing.T) {
	model := testModel()

	body, _, err := BuildBody(model, "image.generate", map[string]any{
		"prompt": "a cat",
		"refs":   []string{"https://cdn/a.png", "https://cdn/b.png"},
	})
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	refs, ok := body["image_urls"].([]any)
	if !ok {
		t.Fatalf("image_urls type = %T, want []any", body["image_urls"])
	}
	if len(refs) != 2 || refs[0] != "https://cdn/a.png" || refs[1] != "https://cdn/b.png" {
		t.Fatalf("typed slice not flattened: %#v", refs)
	}
	if _, nested := refs[0].([]string); nested {
		t.Fatalf("typed slice was nested: %#v", refs)
	}

	// string 参数收到 []string 时取第一个（与 TS contractBodyValue 一致）。
	body, _, err = BuildBody(model, "image.generate", map[string]any{
		"prompt": "a cat",
		"size":   []string{"1024x1024", "512x512"},
	})
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	if body["size"] != "1024x1024" {
		t.Fatalf("string param should take first element, got %#v", body["size"])
	}
}

func TestBuildBodyRejectsDroppedVideoRefs(t *testing.T) {
	model := modelcontract.ModelElement{
		Model:      "v-1",
		Operations: []modelcontract.OperationElement{{Shape: modelcontract.VideoSubmit}},
		Params: []modelcontract.ParamElement{
			{Key: "prompt", Label: "提示词", Type: modelcontract.ParamTypeString,
				Target: modelcontract.Target{In: modelcontract.Body, Name: "prompt"}},
		},
	}
	if _, _, err := BuildBody(model, modelcontract.VideoSubmit, map[string]any{
		"prompt":           "p",
		"reference_audios": []string{"https://cdn/a.mp3"},
	}); err == nil {
		t.Fatal("未声明的非空 reference_audios 应报错，不得静默丢弃")
	}
	if _, _, err := BuildBody(model, modelcontract.VideoSubmit, map[string]any{
		"prompt":           "p",
		"reference_audios": []string{},
		"generate_audio":   false,
	}); err != nil {
		t.Fatalf("空参考素材不应误报：%v", err)
	}
}
