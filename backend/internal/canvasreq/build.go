// Package canvasreq 是画布语义入参到**平台 endpoint body** 的唯一翻译层。
//
// 两条铁律（改之前先读）：
//  1. 只做契约驱动的字段落位（`params[].target`），不实现厂商协议 —— 厂商差异由
//     relay 适配器/声明式规格处理。这里产出的是平台 `/v1/**` 的形状。
//  2. 校验与构体必须同源：`Validate` 与 `BuildBody` 用同一份 `ModelElement`，
//     否则会出现「校验通过但字段没发出去」的静默丢参。
package canvasreq

import (
	"fmt"
	"reflect"
	"strings"
	"sync"

	"go.uber.org/zap"

	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/pkg/logger"
)

// Issue 是一条运行期参数问题。
type Issue struct {
	Field   string `json:"field"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// 错误码：与前端 model-projection 的口径对齐，前端按 code 分支而不是猜文案。
const (
	CodeMissingRequired   = "missing_required"
	CodeOutOfRange        = "out_of_range"
	CodeUnsupportedOption = "unsupported_option"
)

// Validate 校验**契约已声明参数**的必填、枚举与范围。
//
// values 的键是 `param.key`（与桌面 `buildContractBody` 一致），不是 target.name。
//
// 调用方给了但契约没声明的键**不算错误**：桌面 `buildContractBody` 只下发声明键、
// 未声明键仅开发态告警（`warnDroppedValues`），这里同口径 —— 由 `BuildBody` 丢弃，
// 并记一条告警，避免「校验通过但字段没发出去」的静默丢参。
func Validate(model modelcontract.ModelElement, shape modelcontract.ShapeID, values map[string]any) []Issue {
	issues := make([]Issue, 0, 4)
	if dropped := UnsupportedKeys(model, shape, values); len(dropped) > 0 {
		warnDropped(model.Model, shape, dropped)
	}
	for _, param := range model.Params {
		if param.AppliesTo != nil && !containsShape(param.AppliesTo, shape) {
			continue
		}
		value, present := values[param.Key]
		if !present || value == nil {
			if param.Required != nil && *param.Required {
				issues = append(issues, Issue{
					Field: param.Key, Code: CodeMissingRequired,
					Message: fmt.Sprintf("缺少必填参数：%s", param.Label),
				})
			}
			continue
		}
		if len(param.Options) > 0 && !optionAllowed(param, value) {
			issues = append(issues, Issue{
				Field: param.Key, Code: CodeUnsupportedOption,
				Message: fmt.Sprintf("%s 不支持取值 %v", param.Label, value),
			})
			continue
		}
		if n, ok := numberValue(value); ok {
			if (param.Min != nil && n < *param.Min) || (param.Max != nil && n > *param.Max) {
				issues = append(issues, Issue{
					Field: param.Key, Code: CodeOutOfRange,
					Message: fmt.Sprintf("%s 超出允许范围", param.Label),
				})
			}
		}
	}
	return issues
}

// BuildBody 按 `params[].target` 把值落到 body/query，并写入 model。
//
// 返回的 query 目前只用于契约声明了 `in=query` 的端点；媒体生成均为 POST JSON，
// 保留它是为了与 TS 侧 `buildContractBody` 同形，避免以后加端点时再分叉一套。
func BuildBody(model modelcontract.ModelElement, shape modelcontract.ShapeID, values map[string]any) (body map[string]any, query map[string]string, err error) {
	if !supportsShape(model, shape) {
		return nil, nil, fmt.Errorf("模型 %s 不支持操作 %s", model.Model, shape)
	}
	if shape == modelcontract.VideoSubmit {
		declaredForShape := make(map[string]struct{}, len(model.Params))
		for _, param := range model.Params {
			if param.AppliesTo != nil && !containsShape(param.AppliesTo, shape) {
				continue
			}
			declaredForShape[param.Key] = struct{}{}
		}
		for _, key := range guardedVideoKeys {
			if _, ok := declaredForShape[key]; ok {
				continue
			}
			if !nonEmptyContractValue(values[key]) {
				continue
			}
			return nil, nil, fmt.Errorf("模型 %s 的契约未声明参数「%s」，无法下发该参考素材；请更新契约或移除该输入", model.Model, key)
		}
	}
	body = make(map[string]any, len(model.Params)+1)
	query = make(map[string]string, 2)

	for _, param := range model.Params {
		if param.AppliesTo != nil && !containsShape(param.AppliesTo, shape) {
			continue
		}
		value, present := values[param.Key]
		if !present || value == nil {
			continue
		}
		if param.Target.In == modelcontract.Query {
			placeQuery(query, param, value)
			continue
		}
		placed, ok := placeBody(param, value)
		if ok {
			body[param.Target.Name] = placed
		}
	}
	/* 图片蒙版字段由模型能力配置动态决定（唯一真相源），与 TS buildContractBody 直通口径一致。 */
	if shape == modelcontract.ImageGenerate {
		maskField := imageMaskFieldOf(model)
		if value, present := values[maskField]; present && value != nil {
			if text, ok := value.(string); !ok || strings.TrimSpace(text) != "" {
				body[maskField] = value
			}
		}
	}
	body["model"] = model.Model
	return body, query, nil
}

// guardedVideoKeys 是非空时必须由契约声明、不得静默丢弃的视频参考素材字段（与 TS buildContractBody 同口径）。
var guardedVideoKeys = []string{
	"reference_audios",
	"reference_videos",
	"reference_images",
	"first_frame",
	"last_frame",
	"generate_audio",
}

func nonEmptyContractValue(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(v) != ""
	case bool:
		return v
	}
	rv := reflect.ValueOf(value)
	if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
		return rv.Len() > 0
	}
	return true
}

// imageMaskFieldOf 读取模型能力配置的蒙版字段（缺省回唯一默认值）。
func imageMaskFieldOf(model modelcontract.ModelElement) string {
	if model.Capabilities.Image != nil {
		return modelcap.NormalizeImageMaskField(model.Capabilities.Image.MaskField)
	}
	return modelcap.DefaultImageMaskField
}

func hasDeclared(declared map[string]struct{}, key string) bool {
	_, ok := declared[key]
	return ok
}

// UnsupportedKeys 返回调用方给了但契约没声明的键（用于日志，不阻断）。
func UnsupportedKeys(model modelcontract.ModelElement, shape modelcontract.ShapeID, values map[string]any) []string {
	declared := make(map[string]struct{}, len(model.Params))
	for _, param := range model.Params {
		declared[param.Key] = struct{}{}
	}
	out := make([]string, 0, 2)
	for key := range values {
		if key == "model" {
			continue
		}
		if shape == modelcontract.ImageGenerate && key == imageMaskFieldOf(model) {
			continue
		}
		if _, ok := declared[key]; !ok {
			// 与桌面 buildContractBody 的 warnDroppedValues 同口径：format/response_format 互为别名。
			if key == "response_format" && hasDeclared(declared, "format") {
				continue
			}
			if key == "format" && hasDeclared(declared, "response_format") {
				continue
			}
			out = append(out, key)
		}
	}
	return out
}

// droppedWarned 与桌面 `warnDroppedValues` 的 `droppedWarned` 同口径：
// 同一「模型 + shape + 键」只告警一次，避免每次生成都刷日志。
var droppedWarned sync.Map

func warnDropped(model string, shape modelcontract.ShapeID, keys []string) {
	for _, key := range keys {
		id := model + ":" + string(shape) + ":" + key
		if _, loaded := droppedWarned.LoadOrStore(id, struct{}{}); loaded {
			continue
		}
		logger.L().Warn("契约未声明参数，该值不会下发",
			zap.String("model", model),
			zap.String("shape", string(shape)),
			zap.String("key", key))
	}
}

/* --------------------------------------------------------------- 内部 */

func containsShape(list []modelcontract.ShapeID, shape modelcontract.ShapeID) bool {
	for _, item := range list {
		if item == shape {
			return true
		}
	}
	return false
}

func supportsShape(model modelcontract.ModelElement, shape modelcontract.ShapeID) bool {
	for _, op := range model.Operations {
		if op.Shape == shape {
			return true
		}
	}
	return false
}

// placeBody 处理 body 落位：array 去空；string 收到数组时取第一个（与 TS 一致）。
func placeBody(param modelcontract.ParamElement, value any) (any, bool) {
	if param.Type == modelcontract.Array {
		list := normalizeArray(value)
		if len(list) == 0 {
			return nil, false
		}
		return list, true
	}
	if param.Type == modelcontract.ParamTypeString {
		// 与 TS `contractBodyValue` 对齐：string 收到数组时取第一个非 nil 元素。
		// 只断言 []any 会漏掉 []string（参考图/音频列表），导致数组被当成单值下发。
		if list, ok := asAnySlice(value); ok {
			for _, item := range list {
				if item != nil {
					return item, true
				}
			}
			return nil, false
		}
	}
	return value, true
}

func placeQuery(query map[string]string, param modelcontract.ParamElement, value any) {
	if param.Type == modelcontract.Array {
		list := normalizeArray(value)
		if len(list) == 0 {
			return
		}
		parts := make([]string, 0, len(list))
		for _, item := range list {
			parts = append(parts, fmt.Sprint(item))
		}
		query[param.Target.Name] = strings.Join(parts, ",")
		return
	}
	query[param.Target.Name] = fmt.Sprint(value)
}

func normalizeArray(value any) []any {
	if list, ok := asAnySlice(value); ok {
		return list
	}
	if value == nil {
		return nil
	}
	return []any{value}
}

// asAnySlice 把任意切片/数组归一成 []any（去 nil）。
//
// 参考素材在 canvasmedia 里是 `[]string`，而历史实现只断言 `[]any`，
// 于是 `[]string{"a","b"}` 被整体当成一个元素，落成 `[["a","b"]]`，
// 上游适配器 unmarshal 成 []string 失败，报「必须是字符串或字符串数组」。
// 反射在这里是唯一正确的归一方式：类型由调用方的语义结构决定。
func asAnySlice(value any) ([]any, bool) {
	if value == nil {
		return nil, false
	}
	rv := reflect.ValueOf(value)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil, false
	}
	out := make([]any, 0, rv.Len())
	for i := 0; i < rv.Len(); i++ {
		item := rv.Index(i)
		if !item.IsValid() {
			continue
		}
		next := item.Interface()
		if next == nil {
			continue
		}
		out = append(out, next)
	}
	return out, true
}

func optionAllowed(param modelcontract.ParamElement, value any) bool {
	want := fmt.Sprint(value)
	for _, option := range param.Options {
		if option.Value == nil {
			continue
		}
		if option.Enabled != nil && !*option.Enabled {
			continue
		}
		if valueText(option.Value) == want {
			return true
		}
	}
	return false
}

// valueText 把契约联合值转成可比较文本（与前端 String(value) 的口径一致）。
func valueText(v *modelcontract.Value) string {
	if v == nil {
		return ""
	}
	if v.String != nil {
		return *v.String
	}
	if v.Double != nil {
		return fmt.Sprint(*v.Double)
	}
	if v.Bool != nil {
		return fmt.Sprint(*v.Bool)
	}
	return ""
}

func numberValue(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	default:
		return 0, false
	}
}
