package contractderive

import (
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/modelfield"
)

// baseParams 把类型模板投影成契约参数（选项与默认值留到 options 阶段解析）。
func baseParams(template modelfield.ModelTemplate) []modelcontract.ParamElement {
	out := make([]modelcontract.ParamElement, 0, len(template.Params))
	for _, tp := range template.Params {
		param, ok := paramOf(tp)
		if !ok {
			continue
		}
		out = append(out, param)
	}
	return out
}

func paramOf(tp modelfield.TemplateParam) (modelcontract.ParamElement, bool) {
	if tp.Target == nil || tp.Target.Name == "" {
		return modelcontract.ParamElement{}, false
	}
	param := modelcontract.ParamElement{
		Key:     tp.Key,
		Label:   tp.Label,
		Type:    modelcontract.ParamType(tp.Type),
		Control: modelcontract.Control(tp.Control),
		Default: tp.Default,
		Target: modelcontract.Target{
			In:   modelcontract.InEnum(tp.Target.In),
			Name: tp.Target.Name,
		},
	}
	if tp.Target.Encoding != "" {
		enc := modelcontract.Encoding(tp.Target.Encoding)
		param.Target.Encoding = &enc
	}
	if tp.Format != "" {
		f := modelcontract.Format(tp.Format)
		param.Format = &f
	}
	if tp.Items != nil {
		items := &modelcontract.Items{}
		if tp.Items.Type != "" {
			t := modelcontract.ItemsType(tp.Items.Type)
			items.Type = &t
		}
		if tp.Items.Format != "" {
			f := modelcontract.Format(tp.Items.Format)
			items.Format = &f
		}
		param.Items = items
	}
	if tp.Advanced {
		v := true
		param.Advanced = &v
	}
	if tp.Required {
		v := true
		param.Required = &v
	}
	if tp.Min != nil {
		param.Min = tp.Min
	}
	if tp.Max != nil {
		param.Max = tp.Max
	}
	if tp.Step != nil {
		param.Step = tp.Step
	}
	if tp.Order != nil {
		param.Order = tp.Order
	}
	if tp.Help != "" {
		help := tp.Help
		param.Help = &help
	}
	if len(tp.AppliesTo) > 0 {
		applies := make([]modelcontract.ShapeID, 0, len(tp.AppliesTo))
		for _, shape := range tp.AppliesTo {
			applies = append(applies, modelcontract.ShapeID(shape))
		}
		param.AppliesTo = applies
	}
	return param, true
}

func baseOperations(template modelfield.ModelTemplate) []modelcontract.OperationElement {
	out := make([]modelcontract.OperationElement, 0, len(template.Operations))
	for _, shape := range template.Operations {
		out = append(out, modelcontract.OperationElement{Shape: modelcontract.ShapeID(shape)})
	}
	return out
}

func baseFeatures(template modelfield.ModelTemplate) []modelcontract.Feature {
	out := make([]modelcontract.Feature, 0, len(template.Features))
	for _, feature := range template.Features {
		out = append(out, modelcontract.Feature(feature))
	}
	return out
}
