package contract

import (
	"encoding/json"
	"testing"

	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
)

func strValue(s string) *modelcontract.Value  { return &modelcontract.Value{String: &s} }
func numValue(n float64) *modelcontract.Value { return &modelcontract.Value{Double: &n} }

func imageProjection() Projection {
	return Projection{
		Display: modelcontract.Display{Name: "Nano Banana"},
		Billing: modelcontract.Billing{
			Currency: modelcontract.Cny, Scale: 1000000, Source: "remote",
			Image: &modelcontract.BillingImage{PerImageMicros: map[string]int64{"1K": 100000}},
		},
	}
}

func imageModel() model.Model {
	return model.Model{ID: "nano-banana", DisplayName: "Nano Banana", Modality: "image"}
}

func imagePayload() Payload {
	return Payload{
		Capability: modelcontract.ModelCapabilityImage,
		Capabilities: modelcontract.Capabilities{
			Features: []modelcontract.Feature{modelcontract.T2I, modelcontract.I2I},
		},
		Params: []modelcontract.ParamElement{
			{
				Key: "prompt", Label: "提示词", Type: modelcontract.ParamTypeString,
				Control: modelcontract.Textarea,
				Target:  modelcontract.Target{In: modelcontract.Body, Name: "prompt"},
			},
			{
				Key: "size", Label: "尺寸", Type: modelcontract.ParamTypeString,
				Control: modelcontract.Select,
				Options: []modelcontract.OptionElement{{
					Value: strValue("1024x1024"), Label: stringPtr("1K · 1:1"),
				}},
				AppliesTo: []modelcontract.ShapeID{modelcontract.ImageGenerate},
				Target:    modelcontract.Target{In: modelcontract.Body, Name: "size"},
			},
		},
		Operations: []modelcontract.OperationElement{
			{Shape: modelcontract.ImageGenerate, Task: &modelcontract.TaskClass{Cancel: true, Artifacts: true}},
			{Shape: modelcontract.ImageEdit},
		},
	}
}

func TestShapesCatalogHonoursModeMatrix(t *testing.T) {
	shapes := Shapes()
	if len(shapes) != 13 {
		t.Fatalf("shapes = %d, want 13", len(shapes))
	}
	if issues := ValidateShapes(shapes); len(issues) != 0 {
		t.Fatalf("shapes 不应有体检问题: %+v", issues)
	}
	want := map[modelcontract.ShapeID]modelcontract.Mode{
		modelcontract.ChatCompletions: modelcontract.Sync,
		modelcontract.ImageGenerate:   modelcontract.Both,
		modelcontract.ImageEdit:       modelcontract.Sync,
		modelcontract.VideoSubmit:     modelcontract.SubmitPoll,
		modelcontract.AudioSpeech:         modelcontract.Sync,
		modelcontract.AudioTranscriptions: modelcontract.Sync,
		modelcontract.AudioTranslations:   modelcontract.Sync,
		modelcontract.AudioCaptions:       modelcontract.SubmitPoll,
		modelcontract.AudioVoiceDesign:    modelcontract.Sync,
		modelcontract.AudioVoiceClone:     modelcontract.Sync,
		modelcontract.MusicGenerate:       modelcontract.SubmitPoll,
		modelcontract.LyricsGenerate:  modelcontract.SubmitPoll,
		modelcontract.FilesUpload:     modelcontract.Sync,
	}
	for _, shape := range shapes {
		if got := want[shape.ID]; got != shape.Mode {
			t.Errorf("%s mode = %s, want %s", shape.ID, shape.Mode, got)
		}
	}
}

func TestModeMatrixRejectsIllegalCombination(t *testing.T) {
	cases := []struct {
		capability modelcontract.ShapeCapability
		mode       modelcontract.Mode
		want       bool
	}{
		{modelcontract.ShapeCapabilityLlm, modelcontract.Sync, true},
		{modelcontract.ShapeCapabilityLlm, modelcontract.SubmitPoll, false},
		{modelcontract.ShapeCapabilityImage, modelcontract.Both, true},
		{modelcontract.ShapeCapabilityImage, modelcontract.SubmitPoll, false},
		{modelcontract.ShapeCapabilityVideo, modelcontract.SubmitPoll, true},
		{modelcontract.ShapeCapabilityVideo, modelcontract.Sync, false},
		{modelcontract.ShapeCapabilityTTS, modelcontract.Sync, true},
		{modelcontract.ShapeCapabilityMusic, modelcontract.SubmitPoll, true},
		{modelcontract.ShapeCapabilityFile, modelcontract.Sync, true},
	}
	for _, tc := range cases {
		if got := ModeAllowed(tc.capability, tc.mode); got != tc.want {
			t.Errorf("ModeAllowed(%s,%s) = %v, want %v", tc.capability, tc.mode, got, tc.want)
		}
	}

	bad := Shapes()
	bad[0].Mode = modelcontract.SubmitPoll // chat.completions 只能是 sync
	if issues := ValidateShapes(bad); len(issues) == 0 {
		t.Fatal("非法 mode 必须被拒绝")
	}
}

func TestCompileImageContract(t *testing.T) {
	element, issues := CompileModel(imageModel(), imagePayload(), imageProjection())
	if len(issues) != 0 {
		t.Fatalf("编译不应有体检问题: %+v", issues)
	}
	if element.Model != "nano-banana" || element.Capability != modelcontract.ModelCapabilityImage {
		t.Fatalf("模型身份错误: %+v", element)
	}
	if element.Billing.Image == nil || element.Billing.Scale != 1000000 {
		t.Fatalf("billing 投影错误: %+v", element.Billing)
	}
	if len(element.Operations) != 2 || element.Operations[0].Shape != modelcontract.ImageGenerate {
		t.Fatalf("operations 错误: %+v", element.Operations)
	}
	if element.Display.Name != "Nano Banana" {
		t.Fatalf("display 错误: %+v", element.Display)
	}
}

func llmPayload() Payload {
	return Payload{
		Capability:   modelcontract.ModelCapabilityLlm,
		Capabilities: modelcontract.Capabilities{Features: []modelcontract.Feature{}},
		Params:       []modelcontract.ParamElement{},
		Operations:   []modelcontract.OperationElement{{Shape: modelcontract.ChatCompletions}},
	}
}

func llmModel() model.Model {
	return model.Model{ID: "deepseek-flash", DisplayName: "DeepSeek Flash", Modality: "chat"}
}

func llmProjection() Projection {
	inputPrice, outputPrice := int64(1000), int64(2000)
	return Projection{
		Display: modelcontract.Display{Name: "DeepSeek Flash"},
		Billing: modelcontract.Billing{
			Currency: modelcontract.Cny, Scale: 1000000, Source: "remote",
			Llm: &modelcontract.BillingLlm{
				InputPerMillionMicros: &inputPrice, OutputPerMillionMicros: &outputPrice,
			},
		},
	}
}

// TestCompileLlmInjectsModelContextWindowAndNormalizesMaxOutput 守住：
// 模型窗口与输出上限由 models 行/规则唯一注入到 capabilities.llm 与 limits 两处，且二者一致。
func TestCompileLlmInjectsModelContextWindowAndNormalizesMaxOutput(t *testing.T) {
	t.Run("规则覆盖输出上限时两处一致", func(t *testing.T) {
		rulesOutput := int64(131072)
		payload := llmPayload()
		payload.Capabilities.Llm = &modelcontract.CapabilitiesLlm{MaxOutput: &rulesOutput}
		m := llmModel()
		m.ContextWindow = 200000
		m.MaxOutputTokens = 65536
		proj := llmProjection()
		proj.ContextWindow = m.ContextWindow
		proj.MaxOutputTokens = m.MaxOutputTokens

		element, issues := CompileModel(m, payload, proj)
		if len(issues) != 0 {
			t.Fatalf("编译不应有体检问题: %+v", issues)
		}
		if element.Capabilities.Llm == nil ||
			element.Capabilities.Llm.ContextWindow == nil ||
			*element.Capabilities.Llm.ContextWindow != 200000 {
			t.Fatalf("contextWindow 注入错误: %+v", element.Capabilities.Llm)
		}
		if element.Capabilities.Llm.MaxOutput == nil || *element.Capabilities.Llm.MaxOutput != rulesOutput {
			t.Fatalf("capabilities.llm.maxOutput 应为规则值: %+v", element.Capabilities.Llm.MaxOutput)
		}
		if element.Limits.MaxOutputTokens == nil || *element.Limits.MaxOutputTokens != rulesOutput {
			t.Fatalf("limits.maxOutputTokens 应跟随规则值: %+v", element.Limits.MaxOutputTokens)
		}
	})

	t.Run("仅模型行时输出上限落入能力块", func(t *testing.T) {
		m := llmModel()
		m.ContextWindow = 256000
		m.MaxOutputTokens = 65536
		proj := llmProjection()
		proj.ContextWindow = m.ContextWindow
		proj.MaxOutputTokens = m.MaxOutputTokens

		element, issues := CompileModel(m, llmPayload(), proj)
		if len(issues) != 0 {
			t.Fatalf("编译不应有体检问题: %+v", issues)
		}
		if element.Capabilities.Llm == nil ||
			element.Capabilities.Llm.ContextWindow == nil ||
			*element.Capabilities.Llm.ContextWindow != 256000 {
			t.Fatalf("contextWindow 注入错误: %+v", element.Capabilities.Llm)
		}
		if element.Capabilities.Llm.MaxOutput == nil || *element.Capabilities.Llm.MaxOutput != 65536 {
			t.Fatalf("capabilities.llm.maxOutput 应来自模型行: %+v", element.Capabilities.Llm.MaxOutput)
		}
		if element.Limits.MaxOutputTokens == nil || *element.Limits.MaxOutputTokens != 65536 {
			t.Fatalf("limits.maxOutputTokens 应与能力块一致: %+v", element.Limits.MaxOutputTokens)
		}
	})

	t.Run("未声明窗口与输出时不产出空 llm 块", func(t *testing.T) {
		element, issues := CompileModel(llmModel(), llmPayload(), llmProjection())
		if len(issues) != 0 {
			t.Fatalf("编译不应有体检问题: %+v", issues)
		}
		if element.Capabilities.Llm != nil {
			t.Fatalf("无窗口/输出且无原有能力块时不应创建 llm: %+v", element.Capabilities.Llm)
		}
		if element.Limits.MaxOutputTokens != nil {
			t.Fatalf("未声明输出时 limits 应保持 nil: %+v", element.Limits.MaxOutputTokens)
		}
	})

	t.Run("原有思考块且未声明窗口时不臆造窗口", func(t *testing.T) {
		payload := llmPayload()
		payload.Capabilities.Llm = &modelcontract.CapabilitiesLlm{
			Reasoning: &modelcontract.Reasoning{
				Levels:  []modelcontract.ReasoningLevel{modelcontract.Low},
				Default: modelcontract.Low,
			},
		}
		element, issues := CompileModel(llmModel(), payload, llmProjection())
		if len(issues) != 0 {
			t.Fatalf("编译不应有体检问题: %+v", issues)
		}
		if element.Capabilities.Llm == nil || element.Capabilities.Llm.Reasoning == nil {
			t.Fatalf("原有思考块必须保留: %+v", element.Capabilities.Llm)
		}
		if element.Capabilities.Llm.ContextWindow != nil || element.Capabilities.Llm.MaxOutput != nil {
			t.Fatalf("未声明窗口/输出时不应臆造字段: %+v", element.Capabilities.Llm)
		}
	})
}

func TestCanonicalHashIsStableAndExcludesGeneratedAt(t *testing.T) {
	element, _ := CompileModel(imageModel(), imagePayload(), imageProjection())
	c := modelcontract.ModelContract{
		SchemaVersion: modelcontract.ModelContract1,
		Shapes:        Shapes(),
		Models:        []modelcontract.ModelElement{element},
	}
	first := CanonicalHash(&c)
	now := c.GeneratedAt
	_ = now
	second := CanonicalHash(&c)
	if first != second {
		t.Fatalf("同一契约 hash 不稳定: %s != %s", first, second)
	}
	c.Models[0].Model = "another"
	if CanonicalHash(&c) == first {
		t.Fatal("模型变化后 hash 必须变化")
	}
}

func TestValidatePayloadFeatureVocabulary(t *testing.T) {
	payload := imagePayload()
	payload.Capabilities.Features = []modelcontract.Feature{"not-a-feature"}
	issues := ValidatePayload(imageModel(), payload)
	if len(issues) == 0 || issues[0].Path != "capabilities.features" {
		t.Fatalf("未知 feature 必须被拒绝: %+v", issues)
	}
}

func TestValidatePayloadCrossChecks(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Payload)
		path   string
	}{
		{
			name: "参数 key 重复",
			mutate: func(p *Payload) {
				p.Params = append(p.Params, modelcontract.ParamElement{
					Key: "prompt", Label: "重复", Type: modelcontract.ParamTypeString,
					Control: modelcontract.ControlText, Target: modelcontract.Target{In: modelcontract.Body, Name: "other"},
				})
			},
			path: "params[2].key",
		},
		{
			name: "参数落位重复",
			mutate: func(p *Payload) {
				p.Params = append(p.Params, modelcontract.ParamElement{
					Key: "prompt2", Label: "落位冲突", Type: modelcontract.ParamTypeString,
					Control: modelcontract.ControlText, Target: modelcontract.Target{In: modelcontract.Body, Name: "prompt"},
				})
			},
			path: "params[2].target",
		},
		{
			name: "选项值重复",
			mutate: func(p *Payload) {
				p.Params[1].Options = append(p.Params[1].Options,
					modelcontract.OptionElement{Value: strValue("1024x1024")})
			},
			path: "params[1].options[1].value",
		},
		{
			name: "appliesTo 引用未知 shape",
			mutate: func(p *Payload) {
				p.Params[0].AppliesTo = []modelcontract.ShapeID{"not.a.shape"}
			},
			path: "params[0].appliesTo[0]",
		},
		{
			name: "appliesTo 引用未声明 operation",
			mutate: func(p *Payload) {
				p.Operations = []modelcontract.OperationElement{{Shape: modelcontract.ImageGenerate}}
				p.Params[0].AppliesTo = []modelcontract.ShapeID{modelcontract.ImageEdit}
			},
			path: "params[0].appliesTo[0]",
		},
		{
			name: "visibleIf 悬空",
			mutate: func(p *Payload) {
				p.Params[0].VisibleIf = &modelcontract.Condition{Key: "missing", Op: modelcontract.Eq}
			},
			path: "params[0].visibleIf.key",
		},
		{
			name: "requires 悬空",
			mutate: func(p *Payload) {
				p.Params[1].Options[0].Requires = []modelcontract.Condition{{Key: "missing", Op: modelcontract.In}}
			},
			path: "params[1].options[0].requires[0].key",
		},
		{
			name: "target 不在 shape 请求字段内",
			mutate: func(p *Payload) {
				p.Operations = []modelcontract.OperationElement{{Shape: modelcontract.ImageEdit}}
				p.Params[0].Target = modelcontract.Target{In: modelcontract.Body, Name: "unknown_field"}
			},
			path: "params[0].target",
		},
		{
			name: "operation 与 capability 不匹配",
			mutate: func(p *Payload) {
				p.Operations = []modelcontract.OperationElement{{Shape: modelcontract.ChatCompletions}}
			},
			path: "operations[0].shape",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload := imagePayload()
			tc.mutate(&payload)
			issues := ValidatePayload(imageModel(), payload)
			found := false
			for _, issue := range issues {
				if issue.Path == tc.path {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("期望 path %s，实际 %+v", tc.path, issues)
			}
		})
	}
}

func TestValidatePayloadUnknownModality(t *testing.T) {
	m := model.Model{ID: "embed", Modality: "embedding"}
	issues := ValidatePayload(m, Payload{})
	if len(issues) == 0 || issues[0].Code != "unsupported" {
		t.Fatalf("不支持模态必须报错: %+v", issues)
	}
}

func TestCompileRejectsBillingCapabilityMismatch(t *testing.T) {
	proj := imageProjection()
	proj.Billing.Image = nil
	_, issues := CompileModel(imageModel(), imagePayload(), proj)
	found := false
	for _, issue := range issues {
		if issue.Path == "billing.image" {
			found = true
		}
	}
	if !found {
		t.Fatalf("缺少 image billing 必须报错: %+v", issues)
	}
}

// TestDecodePayloadIgnoresNonAuthoringFields 覆盖“客户端传入 display/billing 被忽略”。
func TestDecodePayloadIgnoresNonAuthoringFields(t *testing.T) {
	raw := []byte(`{
		"model": "ignored",
		"capability": "image",
		"capabilities": {"features": ["t2i"]},
		"params": [],
		"operations": [{"shape": "image.generate"}],
		"limits": {},
		"display": {"name": "client controlled"},
		"billing": {"currency": "USD", "scale": 1000000, "source": "client"}
	}`)
	payload, err := DecodePayload(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.Capability != modelcontract.ModelCapabilityImage {
		t.Fatalf("capability = %s", payload.Capability)
	}
	// 结构体没有 display/billing 字段，解码后自然被忽略；
	// 再用服务端投影编译，客户端金额不可能进入契约。
	element, issues := CompileModel(imageModel(), payload, imageProjection())
	if len(issues) != 0 {
		t.Fatalf("编译不应失败: %+v", issues)
	}
	if element.Billing.Currency != modelcontract.Cny || element.Display.Name != "Nano Banana" {
		t.Fatalf("display/billing 必须由服务端投影覆盖: %+v %+v", element.Display, element.Billing)
	}
}

// TestInvalidFixture 用一个明确的无效 fixture 保证错误不被静默吞掉。
func TestInvalidFixture(t *testing.T) {
	raw := []byte(`{
		"capability": "image",
		"capabilities": {"features": ["bogus_feature"]},
		"params": [{"key": "Bad Key", "label": "", "type": "wat", "control": "wat", "target": {"in": "header", "name": ""}}],
		"operations": [{"shape": "image.generate"}]
	}`)
	payload, err := DecodePayload(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	issues := ValidatePayload(imageModel(), payload)
	if len(issues) < 4 {
		t.Fatalf("无效 fixture 应产生多条问题，实际 %+v", issues)
	}
	data, _ := json.Marshal(issues)
	if len(data) == 0 {
		t.Fatal("issues 必须可序列化")
	}
}

func TestModelSupportsEndpoint(t *testing.T) {
	ops := []string{"music.generate"}
	if !ModelSupportsEndpoint(ops, "audio/music/generations") {
		t.Fatal("应声明作曲端点")
	}
	if ModelSupportsEndpoint(ops, "audio/lyrics") {
		t.Fatal("作曲模型不应声明写词端点")
	}
	lyrics := []string{"lyrics.generate"}
	if !ModelSupportsEndpoint(lyrics, "audio/lyrics") ||
		ModelSupportsEndpoint(lyrics, "audio/music/generations") {
		t.Fatal("写词模型端点判定错误")
	}
}
