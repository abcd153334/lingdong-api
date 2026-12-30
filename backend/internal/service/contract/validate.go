package contract

import (
	"fmt"
	"regexp"
	"strings"

	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
)

var paramKeyRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// ModeAllowed 是 capability × mode 矩阵。返回 false 表示该组合非法。
func ModeAllowed(capability modelcontract.ShapeCapability, mode modelcontract.Mode) bool {
	switch capability {
	case modelcontract.ShapeCapabilityLlm:
		return mode == modelcontract.Sync
	case modelcontract.ShapeCapabilityImage:
		return mode == modelcontract.Sync || mode == modelcontract.Both
	case modelcontract.ShapeCapabilityVideo:
		return mode == modelcontract.SubmitPoll
	case modelcontract.ShapeCapabilityTTS:
		return mode == modelcontract.Sync
	case modelcontract.ShapeCapabilityASR:
		return mode == modelcontract.Sync
	case modelcontract.ShapeCapabilityAudioCaption:
		return mode == modelcontract.SubmitPoll
	case modelcontract.ShapeCapabilityMusic:
		return mode == modelcontract.SubmitPoll
	case modelcontract.ShapeCapabilityFile:
		return mode == modelcontract.Sync
	}
	return false
}

// ValidateShapes 校验全局 shape 目录的 mode 矩阵与必填字段。
func ValidateShapes(shapes []modelcontract.ShapeElement) []Issue {
	var issues []Issue
	add := func(path, code, msg string) {
		issues = append(issues, Issue{Path: path, Code: code, Message: msg})
	}
	seen := map[modelcontract.ShapeID]bool{}
	for i, s := range shapes {
		path := fmt.Sprintf("shapes[%d]", i)
		if s.ID == "" {
			add(path+".id", "required", "shape.id 不能为空")
			continue
		}
		if seen[s.ID] {
			add(path+".id", "duplicate", "shape.id 重复")
		}
		seen[s.ID] = true
		if !ModeAllowed(s.Capability, s.Mode) {
			add(path+".mode", "mode_conflict",
				fmt.Sprintf("capability %s 不允许 mode %s", s.Capability, s.Mode))
		}
		if len(s.Request.Required) == 0 {
			add(path+".request.required", "required", "shape 必须声明必填请求字段")
		}
	}
	return issues
}

// ValidatePayload 对 authoring 数据做结构 + 语义校验。
//
// 校验范围：features 词表 / operation shape 存在且 capability 匹配 /
// params key 与落位唯一 / options 值唯一 / appliesTo、visibleIf、requires 引用存在 /
// target 落在 shape.request 或 allowExtras 内 / mode 矩阵。
func ValidatePayload(m model.Model, p Payload) []Issue {
	var issues []Issue
	add := func(path, code, msg string) {
		issues = append(issues, Issue{Path: path, Code: code, Message: msg})
	}

	capability, ok := CapabilityOf(m.Modality)
	if !ok {
		add("capability", "unsupported", fmt.Sprintf("模型模态 %q 没有对应的契约 capability", m.Modality))
		return issues
	}
	if p.Capability != "" && p.Capability != capability {
		add("capability", "conflict",
			fmt.Sprintf("capability 与模型模态不匹配，应为 %s", capability))
	}

	// features 复用 apidoc 的封闭词表（同时校验模态匹配与重复）。
	featureKeys := make([]string, 0, len(p.Capabilities.Features))
	for _, f := range p.Capabilities.Features {
		featureKeys = append(featureKeys, string(f))
	}
	if err := apidoc.ValidateCapabilityKeys(m.Modality, featureKeys); err != nil {
		add("capabilities.features", "invalid", err.Error())
	}

	shapes := ShapeIndex()
	opShapes := make(map[modelcontract.ShapeID]bool, len(p.Operations))
	if len(p.Operations) == 0 {
		add("operations", "required", "至少需要一个 operation")
	}
	for i, op := range p.Operations {
		path := fmt.Sprintf("operations[%d].shape", i)
		if op.Shape == "" {
			add(path, "required", "operation.shape 不能为空")
			continue
		}
		s, found := shapes[op.Shape]
		if !found {
			add(path, "unknown", "未知操作 shape: "+string(op.Shape))
			continue
		}
		if s.Capability != modelcontract.ShapeCapability(capability) {
			add(path, "capability_mismatch",
				fmt.Sprintf("shape %s 属于 %s，与模型 capability %s 不匹配", s.ID, s.Capability, capability))
		}
		if opShapes[op.Shape] {
			add(path, "duplicate", "operation shape 重复")
		}
		opShapes[op.Shape] = true
	}

	paramKeys := make(map[string]bool, len(p.Params))
	targets := make(map[string]bool, len(p.Params))
	for i := range p.Params {
		param := &p.Params[i]
		path := fmt.Sprintf("params[%d]", i)
		if strings.TrimSpace(param.Key) == "" {
			add(path+".key", "required", "key 不能为空")
		} else if !paramKeyRe.MatchString(param.Key) {
			add(path+".key", "invalid", "key 必须匹配 ^[a-z][a-z0-9_]{0,63}$")
		} else if paramKeys[param.Key] {
			add(path+".key", "duplicate", "参数 key 重复: "+param.Key)
		} else {
			paramKeys[param.Key] = true
		}
		if strings.TrimSpace(param.Label) == "" {
			add(path+".label", "required", "label 不能为空")
		}
		if !validParamType(param.Type) {
			add(path+".type", "invalid", "未知参数类型: "+string(param.Type))
		}
		if !validControl(param.Control) {
			add(path+".control", "invalid", "未知控件: "+string(param.Control))
		}
		if !validIn(param.Target.In) {
			add(path+".target.in", "invalid", "target.in 只能是 body/query/form")
		}
		if strings.TrimSpace(param.Target.Name) == "" {
			add(path+".target.name", "required", "target.name 不能为空")
		} else if validIn(param.Target.In) {
			key := string(param.Target.In) + ":" + param.Target.Name
			if targets[key] {
				add(path+".target", "duplicate", "参数落位重复: "+key)
			} else {
				targets[key] = true
			}
		}
		if param.Format != nil && !validFormat(*param.Format) {
			add(path+".format", "invalid", "未知 format: "+string(*param.Format))
		}
		if param.Items != nil {
			if param.Items.Type != nil && !validItemsType(*param.Items.Type) {
				add(path+".items.type", "invalid", "未知 items.type: "+string(*param.Items.Type))
			}
			if param.Items.Format != nil && !validFormat(*param.Items.Format) {
				add(path+".items.format", "invalid", "未知 items.format: "+string(*param.Items.Format))
			}
		}
		values := make(map[string]bool, len(param.Options))
		for j := range param.Options {
			option := &param.Options[j]
			opath := fmt.Sprintf("%s.options[%d]", path, j)
			key, valid := optionValueKey(option.Value)
			if !valid {
				add(opath+".value", "required", "option.value 不能为空")
			} else if values[key] {
				add(opath+".value", "duplicate", "选项值重复: "+key)
			} else {
				values[key] = true
			}
		}
		for j, shape := range param.AppliesTo {
			apath := fmt.Sprintf("%s.appliesTo[%d]", path, j)
			if _, found := shapes[shape]; !found {
				add(apath, "unknown", "未知 shape: "+string(shape))
				continue
			}
			if !opShapes[shape] {
				add(apath, "dangling", "appliesTo 引用了模型未声明的 operation")
			}
		}
	}

	// 第二遍：条件引用与 target 落位（需要完整参数表）。
	for i := range p.Params {
		param := &p.Params[i]
		path := fmt.Sprintf("params[%d]", i)
		if param.VisibleIf != nil {
			validateCondition(param.VisibleIf, paramKeys, path+".visibleIf", add)
		}
		for j := range param.Options {
			for k := range param.Options[j].Requires {
				cpath := fmt.Sprintf("%s.options[%d].requires[%d]", path, j, k)
				validateCondition(&param.Options[j].Requires[k], paramKeys, cpath, add)
			}
		}
		applies := param.AppliesTo
		if len(applies) == 0 {
			applies = make([]modelcontract.ShapeID, 0, len(opShapes))
			for shape := range opShapes {
				applies = append(applies, shape)
			}
		}
		for _, shape := range applies {
			s, found := shapes[shape]
			if !found {
				continue
			}
			if !targetAllowed(param.Target, s.Request) {
				add(path+".target", "shape_mismatch",
					fmt.Sprintf("参数 %s 的落位 %s 不在 shape %s 的请求字段内", param.Key, param.Target.Name, shape))
			}
		}
	}

	return issues
}

func validateCondition(c *modelcontract.Condition, paramKeys map[string]bool, path string, add func(string, string, string)) {
	if strings.TrimSpace(c.Key) == "" {
		add(path+".key", "required", "条件 key 不能为空")
	} else if !paramKeys[c.Key] {
		add(path+".key", "dangling", "条件引用了不存在的参数: "+c.Key)
	}
	if !validOp(c.Op) {
		add(path+".op", "invalid", "未知条件运算符: "+string(c.Op))
	}
}

func targetAllowed(target modelcontract.Target, request modelcontract.Request) bool {
	if request.AllowExtras != nil && *request.AllowExtras {
		return true
	}
	for _, name := range request.Required {
		if name == target.Name {
			return true
		}
	}
	for _, name := range request.Optional {
		if name == target.Name {
			return true
		}
	}
	return false
}

func optionValueKey(v *modelcontract.Value) (string, bool) {
	if v == nil {
		return "", false
	}
	if v.String != nil {
		return "s:" + *v.String, true
	}
	if v.Double != nil {
		return fmt.Sprintf("n:%v", *v.Double), true
	}
	if v.Bool != nil {
		return fmt.Sprintf("b:%v", *v.Bool), true
	}
	return "", false
}

func validParamType(t modelcontract.ParamType) bool {
	switch t {
	case modelcontract.Array, modelcontract.ParamTypeBoolean, modelcontract.ParamTypeFile,
		modelcontract.ParamTypeInteger, modelcontract.ParamTypeNumber, modelcontract.ParamTypeString,
		modelcontract.Object:
		return true
	}
	return false
}

func validControl(c modelcontract.Control) bool {
	switch c {
	case modelcontract.Chips, modelcontract.ControlFile, modelcontract.ControlJSON,
		modelcontract.ControlNumber, modelcontract.ControlText, modelcontract.DurationGroups,
		modelcontract.PixelMatrix, modelcontract.RefImages, modelcontract.Select,
		modelcontract.Slider, modelcontract.Switch, modelcontract.Textarea:
		return true
	}
	return false
}

func validFormat(f modelcontract.Format) bool {
	switch f {
	case modelcontract.AudioURL, modelcontract.FormatFile, modelcontract.FormatText,
		modelcontract.ImageURL, modelcontract.VideoURL:
		return true
	}
	return false
}

func validItemsType(t modelcontract.ItemsType) bool {
	switch t {
	case modelcontract.ItemsTypeBoolean, modelcontract.ItemsTypeFile, modelcontract.ItemsTypeInteger,
		modelcontract.ItemsTypeNumber, modelcontract.ItemsTypeString:
		return true
	}
	return false
}

func validIn(in modelcontract.InEnum) bool {
	switch in {
	case modelcontract.Body, modelcontract.Form, modelcontract.Query:
		return true
	}
	return false
}

func validOp(op modelcontract.Op) bool {
	switch op {
	case modelcontract.Eq, modelcontract.Neq, modelcontract.In, modelcontract.Truthy:
		return true
	}
	return false
}
