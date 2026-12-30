package contract

import (
	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
)

// CapabilityOf 把 models.modality 映射为契约 capability。
func CapabilityOf(modality string) (modelcontract.ModelCapability, bool) {
	switch apidoc.NormalizeModality(modality) {
	case "chat":
		return modelcontract.ModelCapabilityLlm, true
	case "image":
		return modelcontract.ModelCapabilityImage, true
	case "video":
		return modelcontract.ModelCapabilityVideo, true
	case "audio", "tts":
		return modelcontract.ModelCapabilityTTS, true
	case "asr":
		return modelcontract.ModelCapabilityASR, true
	case "audioCaption":
		return modelcontract.ModelCapabilityAudioCaption, true
	case "music":
		return modelcontract.ModelCapabilityMusic, true
	}
	return "", false
}

// Input 是编译一个模型所需的全部输入。
type Input struct {
	Model      model.Model
	Payload    Payload
	Projection Projection
}

// Compile 把多个模型编译成完整的 ModelContract envelope（含全局 shapes）。
//
// 有体检问题的模型会被跳过，并以 “<model>.<path>” 形式返回 issues；
// 调用方不能把 issues 当成空（必须显式记录或拒绝保存）。
func Compile(inputs []Input) (*modelcontract.ModelContract, []Issue) {
	result := modelcontract.ModelContract{
		SchemaVersion: modelcontract.ModelContract1,
		Shapes:        Shapes(),
		Models:        []modelcontract.ModelElement{},
	}
	var issues []Issue
	for _, in := range inputs {
		element, modelIssues := CompileModel(in.Model, in.Payload, in.Projection)
		if len(modelIssues) > 0 {
			for _, issue := range modelIssues {
				issues = append(issues, Issue{
					Path:    in.Model.ID + "." + issue.Path,
					Code:    issue.Code,
					Message: issue.Message,
				})
			}
			continue
		}
		result.Models = append(result.Models, element)
	}
	finalize(&result)
	return &result, issues
}

// CompileModel 把 models 行 + authoring payload + 投影编译成单个模型对象。
//
// 返回的 issues 非空表示该模型不可发布；调用方决定跳过（公开目录）或拒绝保存（管理端）。
// 即使 issues 非空也会返回尽力构造的对象，便于管理台回显。
func CompileModel(m model.Model, p Payload, proj Projection) (modelcontract.ModelElement, []Issue) {
	issues := ValidatePayload(m, p)
	capability, ok := CapabilityOf(m.Modality)
	if !ok {
		// ValidatePayload 已报错；这里给一个占位对象便于调用方回显。
		capability = modelcontract.ModelCapabilityLlm
	}
	issues = append(issues, validateBilling(capability, proj.Billing, ok)...)
	return modelElement(m, capability, p, proj), issues
}

func modelElement(m model.Model, capability modelcontract.ModelCapability, p Payload, proj Projection) modelcontract.ModelElement {
	params := p.Params
	if params == nil {
		params = []modelcontract.ParamElement{}
	}
	operations := p.Operations
	if operations == nil {
		operations = []modelcontract.OperationElement{}
	}
	features := p.Capabilities.Features
	if features == nil {
		features = []modelcontract.Feature{}
	}
	caps := p.Capabilities
	caps.Features = features

	display := proj.Display
	if display.Name == "" {
		display.Name = m.ID
	}
	limits := p.Limits
	if limits.MaxOutputTokens == nil && proj.MaxOutputTokens > 0 {
		v := int64(proj.MaxOutputTokens)
		limits.MaxOutputTokens = &v
	}
	// LLM 能力块补齐模型事实：窗口只认 models.context_window（>0），输出上限统一为
	// rules.LLM.MaxOutput ?? limits.MaxOutputTokens（缺失则两者都保持未声明）。
	if capability == modelcontract.ModelCapabilityLlm {
		var eff *int64
		if p.Capabilities.Llm != nil && p.Capabilities.Llm.MaxOutput != nil {
			eff = p.Capabilities.Llm.MaxOutput
		} else if limits.MaxOutputTokens != nil {
			eff = limits.MaxOutputTokens
		}
		if proj.ContextWindow > 0 || eff != nil || p.Capabilities.Llm != nil {
			var llm modelcontract.CapabilitiesLlm
			if p.Capabilities.Llm != nil {
				llm = *p.Capabilities.Llm
			}
			if proj.ContextWindow > 0 {
				cw := int64(proj.ContextWindow)
				llm.ContextWindow = &cw
			}
			if eff != nil {
				v := *eff
				llm.MaxOutput = &v
				limits.MaxOutputTokens = &v
			}
			caps.Llm = &llm
		}
	}

	return modelcontract.ModelElement{
		Model:        m.ID,
		Capability:   capability,
		Capabilities: caps,
		Params:       params,
		Operations:   operations,
		Limits:       limits,
		Billing:      proj.Billing,
		Display:      display,
	}
}

func validateBilling(capability modelcontract.ModelCapability, b modelcontract.Billing, capabilityKnown bool) []Issue {
	if !capabilityKnown {
		return nil
	}
	var issues []Issue
	add := func(path, code, msg string) {
		issues = append(issues, Issue{Path: path, Code: code, Message: msg})
	}
	if b.Currency != modelcontract.Cny && b.Currency != modelcontract.Usd {
		add("billing.currency", "invalid", "currency 只能是 CNY/USD")
	}
	if b.Scale != 1000000 {
		add("billing.scale", "invalid", "scale 必须为 1000000")
	}
	switch capability {
	case modelcontract.ModelCapabilityLlm:
		if b.Llm == nil {
			add("billing.llm", "billing_missing", "llm 模型缺少 billing.llm 价格块")
		}
	case modelcontract.ModelCapabilityImage:
		if b.Image == nil {
			add("billing.image", "billing_missing", "image 模型缺少 billing.image 价格块")
		}
	case modelcontract.ModelCapabilityVideo:
		if b.Video == nil {
			add("billing.video", "billing_missing", "video 模型缺少 billing.video 价格块")
		}
	case modelcontract.ModelCapabilityTTS, modelcontract.ModelCapabilityASR, modelcontract.ModelCapabilityAudioCaption:
		if b.Audio == nil {
			add("billing.audio", "billing_missing", "tts/asr/audioCaption 模型缺少 billing.audio 价格块")
		}
	case modelcontract.ModelCapabilityMusic:
		if b.Music == nil {
			add("billing.music", "billing_missing", "music 模型缺少 billing.music 价格块")
		}
	}
	return issues
}
