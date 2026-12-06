// Package spec 是 L2 数据驱动适配器：把一份受限 JSON（adapter_specs.spec）编译成
// 实现 relay.Adapter / EndpointSupporter / TaskAdapter 的运行时对象。
//
// 设计边界（不可放宽，放宽即等于允许在数据库里写代码）：
//   - 没有循环、条件、函数、算术；只有「复制字段 / 塞常量 / 数组映射 / 删字段」四种动作；
//   - URL 只能是 `base_url + path`，path 不允许 `://`、`..`、控制字符；
//   - 请求头只能是固定白名单里的鉴权头，值只能是「前缀 + 密钥」；
//   - 响应只能按 `$.a.b` / `$.a[0].b` / `$.a[*].b` 三种路径取值，深度 ≤ 6。
package spec

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Decode 严格解析规格 JSON：未知键、类型不符都返回错误。
func Decode(raw []byte) (*Spec, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errors.New("规格内容为空")
	}
	if len(raw) > MaxSpecBytes {
		return nil, fmt.Errorf("规格超过 %d KB 上限", MaxSpecBytes/1024)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var s Spec
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("规格不是合法的 JSON 结构：%v", err)
	}
	return &s, nil
}

// PollKey 返回某端点对应的轮询端点键。
func PollKey(endpointKey string) string { return endpointKey + PollKeySuffix }

// BaseKey 把 poll 键还原成 submit 键；非 poll 键原样返回。
func BaseKey(key string) string { return strings.TrimSuffix(key, PollKeySuffix) }

// IsPollKey 判断键是否轮询端点。
func IsPollKey(key string) bool { return strings.HasSuffix(key, PollKeySuffix) }

// FieldError 是带字段定位的校验错误（管理台可直接高亮对应输入）。
type FieldError struct {
	Field   string
	Message string
}

func (e *FieldError) Error() string { return e.Field + "：" + e.Message }

func fieldErr(field, msg string) error { return &FieldError{Field: field, Message: msg} }

// AsFieldError 把任意错误转成字段错误（非字段错误时 field 为空）。
func AsFieldError(err error) (field, msg string) {
	var fe *FieldError
	if errors.As(err, &fe) {
		return fe.Field, fe.Message
	}
	return "", err.Error()
}
