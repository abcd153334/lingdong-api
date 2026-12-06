package spec

import (
	"encoding/json"
	"errors"
	"fmt"
	"lingdong-api/internal/apidoc"
	"net/url"
	"strings"
)

// validateRequestFields 校验「本接入扩展字段」的声明。
//
// 这里有一条容易漏但很关键的规则：**声明了就必须被消费**。否则会出现
// 「文档里写了 reference_audio、用户也填了，但规格根本没把它发给上游」——
// 请求成功、结果全错，而且没有任何报错指向配置。
func validateRequestFields(prefix, key string, ep Endpoint) error {
	base := prefix + ".request_fields"
	if len(ep.RequestFields) > MaxRequestFields {
		return fieldErr(base, fmt.Sprintf("扩展字段最多 %d 个", MaxRequestFields))
	}
	contract := contractFieldNames(key)
	seen := map[string]bool{}
	for i, f := range ep.RequestFields {
		at := fmt.Sprintf("%s[%d]", base, i)
		name := strings.TrimSpace(f.Name)
		if !strings.HasPrefix(name, f.Name) || name == "" {
			return fieldErr(at+".name", "字段名不能为空")
		}
		if !fieldNameRe.MatchString(name) {
			return fieldErr(at+".name", "字段名需小写字母开头，只含小写字母/数字/下划线（2–32 位）")
		}
		if seen[name] {
			return fieldErr(at+".name", fmt.Sprintf("字段 %q 重复声明", name))
		}
		seen[name] = true
		if name == "upstream_model" {
			return fieldErr(at+".name", "upstream_model 是保留占位符，不能作为扩展字段")
		}
		if contract[name] || reservedRequestKeys[name] {
			return fieldErr(at+".name", fmt.Sprintf("%s 与平台契约字段同名", name))
		}
		if !containsStr(RequestFieldTypes, f.Type) {
			return fieldErr(at+".type", "type 只能是 string / number / integer / boolean / url")
		}
		if len([]rune(f.Desc)) > MaxFieldDescLen {
			return fieldErr(at+".desc", fmt.Sprintf("说明不超过 %d 字", MaxFieldDescLen))
		}
		if leaksUpstreamHint(f.Desc) {
			return fieldErr(at+".desc", "说明里不要写上上游地址或密钥前缀（它会进公网文档）")
		}
		if f.Type == "url" && strings.TrimSpace(f.Desc) == "" {
			return fieldErr(at+".desc", "url 类型必须写清用途（用户要知道该填什么地址）")
		}
		if len(f.Enum) > 0 {
			if f.Type != "string" {
				return fieldErr(at+".enum", "只有 string 类型可以声明 enum")
			}
			if len(f.Enum) > MaxRequestFieldEnum {
				return fieldErr(at+".enum", fmt.Sprintf("枚举取值最多 %d 个", MaxRequestFieldEnum))
			}
			es := map[string]bool{}
			for _, v := range f.Enum {
				if strings.TrimSpace(v) == "" {
					return fieldErr(at+".enum", "枚举取值不能为空")
				}
				if es[v] {
					return fieldErr(at+".enum", fmt.Sprintf("枚举取值 %q 重复", v))
				}
				es[v] = true
			}
		}
		if f.Default != nil {
			if f.Required {
				return fieldErr(at+".default", "必填字段不能有默认值（否则必填永不触发）")
			}
			if err := checkFieldValueType(f, f.Default); err != nil {
				return fieldErr(at+".default", err.Error())
			}
		}
		if f.MaxLen < 0 {
			return fieldErr(at+".max_len", "max_len 不能为负数")
		}
		if !requestFieldConsumed(ep, name) {
			return fieldErr(at, fmt.Sprintf("字段 %q 声明了但不会发给上游（需出现在 body.copy/arrays 或 path 占位符里）", name))
		}
		if ep.Body != nil {
			if _, ok := ep.Body.Const[name]; ok {
				return fieldErr(at+".name", fmt.Sprintf("%s 与 body.const 同名，常量会覆盖它", name))
			}
		}
	}
	return nil
}

// contractFieldNames 返回某端点的平台契约字段名（唯一来源：apidoc 端点文档）。
func contractFieldNames(key string) map[string]bool {
	out := map[string]bool{}
	fact, ok := apidoc.SpecEndpointByKey(key)
	if !ok {
		return out
	}
	doc, ok := apidoc.EndpointDocOf(fact.Kind)
	if !ok {
		return out
	}
	for _, f := range doc.Fields {
		out[f.Name] = true
	}
	return out
}

// reservedRequestKeys 是无契约字段的端点上也要挡住的平台保留字段。
//
// 只在契约表没有该名字时兜底：有契约时以契约为准（单一来源），
// 这里只是为了不让规格凭空造出一个和平台语义冲突的字段。
var reservedRequestKeys = map[string]bool{
	"model": true, "stream": true, "user": true, "n": true,
	"size": true, "input": true, "prompt": true, "response_format": true,
}

// requestFieldConsumed 判断扩展字段是否真的会出现在上游请求里。
func requestFieldConsumed(ep Endpoint, name string) bool {
	if ep.Body != nil {
		for _, sources := range ep.Body.Copy {
			for _, s := range sources {
				if strings.TrimSuffix(s, "."+name) != s || strings.TrimPrefix(s, "$req.") == name {
					return true
				}
			}
		}
		for _, arr := range ep.Body.Arrays {
			if strings.TrimPrefix(arr.From, "$req.") == name {
				return true
			}
		}
	}
	for _, v := range pathPlaceholders(ep.Path) {
		if v == name {
			return true
		}
	}
	return false
}

// checkFieldValueType 校验扩展字段的取值与声明类型一致。
//
// 只在**平台侧**做类型判定（不做隐式转换）：把 "true" 当布尔、把 "3" 当数字
// 会让上游收到字符串，而严格校验的上游会 400——那时用户看到的是上游原话，
// 定位成本远高于在这里直接告诉他类型不对。
func checkFieldValueType(f RequestField, v any) error {
	switch f.Type {
	case "string", "url":
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("需要 %s，实际收到 %s", f.Type, jsonTypeName(v))
		}
		if f.Type == "url" {
			if len(s) > 2048 {
				return errors.New("url 过长（上限 2048 字符）")
			}
			u, err := url.Parse(s)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return errors.New("需要 http/https 地址")
			}
		}
		if f.MaxLen > 0 && len([]rune(s)) > f.MaxLen {
			return fmt.Errorf("长度超过 %d 字", f.MaxLen)
		}
		if len(f.Enum) > 0 && !containsStr(f.Enum, s) {
			return fmt.Errorf("只能是「%s」，收到「%s」", strings.Join(f.Enum, " / "), s)
		}
	case "number":
		if _, ok := toFloat(v); !ok {
			return fmt.Errorf("需要 number，实际收到 %s", jsonTypeName(v))
		}
	case "integer":
		fl, ok := toFloat(v)
		if !ok || fl != float64(int64(fl)) {
			return fmt.Errorf("需要整数，实际收到 %s", jsonTypeName(v))
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("需要 boolean，实际收到 %s", jsonTypeName(v))
		}
	}
	return nil
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	}
	return 0, false
}

func jsonTypeName(v any) string {
	switch v.(type) {
	case string:
		return "string"
	case float64, json.Number:
		return "number"
	case bool:
		return "boolean"
	case nil:
		return "null"
	default:
		return "object"
	}
}

// reservedConstKeys 是**不允许**由 const 写入的计费维度字段。
//
// 与 relay 的 request_patch 保留键同名单（declarative.go）：这些字段直接决定收多少钱，
// 若能由规格常量写死，同一个模型的不同渠道就会按不同秒数/张数计费，而账单看不出来。
// ReservedConstKeys 返回保留键清单（供 schema 目录下发，避免前端/AI 反复试错）。
func ReservedConstKeys() []string {
	out := make([]string, 0, len(reservedConstKeys))
	for k := range reservedConstKeys {
		out = append(out, k)
	}
	return out
}

// AuthHeaders 返回允许承载密钥的头名清单（小写，供 schema 目录下发）。
func AuthHeaders() []string {
	out := make([]string, 0, len(allowedAuthHeaders))
	for k := range allowedAuthHeaders {
		out = append(out, k)
	}
	return out
}

var reservedConstKeys = map[string]bool{
	"n": true, "seconds": true, "duration": true, "size": true,
	"resolution": true, "quality": true, "num_frames": true, "fps": true,
	"prompt_tokens": true, "max_tokens": true,
}

func validateConstValue(key string, v any) error {
	if reservedConstKeys[strings.ToLower(key)] {
		return fmt.Errorf("字段 %q 属于计费维度，不能由规格常量写死（请用 $req 复制调用方传值）", key)
	}
	switch v.(type) {
	case string, float64, bool, nil:
		return nil
	default:
		return errors.New("常量值只能是字符串、数字、布尔或 null")
	}
}
