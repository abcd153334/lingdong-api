package relay

import (
	"bytes"
	"encoding/json"
	"strings"

	"lingdong-api/internal/modelcap"
)

// ExtractMask 从请求体中抽取蒙版地址，并剥离全部蒙版入参键。
//
// 入参兼容三种键：模型配置的 maskField（优先，留空默认 mask）、兼容名 mask_url、兼容别名 mask。
// 多个键同时给出不同值时返回 CallerParamError，不静默择一。
// 非 JSON 对象或没有蒙版键时原样返回 body。
func ExtractMask(body []byte, maskField string) (clean []byte, maskURL string, err error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return body, "", nil
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(trimmed, &obj) != nil {
		return body, "", nil
	}
	field := modelcap.NormalizeImageMaskField(maskField)
	keys := []string{field}
	for _, alias := range []string{"mask_url", "mask"} {
		if alias != field {
			keys = append(keys, alias)
		}
	}
	changed := false
	values := make(map[string]string, len(keys))
	for _, key := range keys {
		raw, ok := obj[key]
		if !ok {
			continue
		}
		delete(obj, key)
		changed = true
		var value string
		if json.Unmarshal(raw, &value) != nil {
			// null / 非字符串：仅剥离，不产出蒙版值。
			continue
		}
		if v := strings.TrimSpace(value); v != "" {
			values[key] = v
		}
	}
	if !changed {
		return body, "", nil
	}
	chosen := ""
	for _, key := range keys {
		if v, ok := values[key]; ok {
			chosen = v
			break
		}
	}
	for _, key := range keys {
		if v, ok := values[key]; ok && v != chosen {
			return nil, "", &CallerParamError{Msg: "蒙版字段冲突：同时提供了不同的蒙版地址，请只保留一个蒙版字段"}
		}
	}
	encoded, merr := json.Marshal(obj)
	if merr != nil {
		return body, "", nil
	}
	return encoded, chosen, nil
}
