// Package contract 编译与发布模型对外契约。
//
// 真相源只有两处：models 行（身份 / 价格 / 模态 / 上下架）与 model_contracts.payload
// （features / params / operations / limits）。编译器把两者合成 Schema 定义的
// 单个模型对象；display / billing 永远由服务端从 models 投影后覆盖。
//
// 契约不包含厂商协议、上游路径、状态映射等 L2 实现细节。
package contract

import (
	"encoding/json"
	"fmt"
	"strings"

	"lingdong-api/internal/modelcontract"
)

// Issue 是一条机器可读的校验问题。
type Issue struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (i Issue) Error() string { return i.Path + ": " + i.Message }

// ValidationError 携带保存期体检问题，管理端按列表返回。
type ValidationError struct {
	Issues []Issue
}

func (e *ValidationError) Error() string {
	parts := make([]string, 0, len(e.Issues))
	for _, issue := range e.Issues {
		parts = append(parts, issue.Path+": "+issue.Message)
	}
	return "model contract 校验失败: " + strings.Join(parts, "; ")
}

// ErrVersionConflict 表示管理面并发覆盖；调用方应提示刷新后重试。
type ErrVersionConflict struct{ Current uint64 }

func (e *ErrVersionConflict) Error() string {
	return "model contract 已被他人修改，请刷新后重试"
}

// Payload 是 model_contracts.payload 的 authoring 形状。
//
// 只接受 capability / capabilities / params / operations / limits；
// 客户端即使传入 model / display / billing 也会在解码时被忽略（结构体不含这些字段）。
type Payload struct {
	Capability   modelcontract.ModelCapability    `json:"capability"`
	Capabilities modelcontract.Capabilities       `json:"capabilities"`
	Params       []modelcontract.ParamElement     `json:"params"`
	Operations   []modelcontract.OperationElement `json:"operations"`
	Limits       modelcontract.Limits             `json:"limits"`
}

// DecodePayload 宽松解码 authoring 对象：未知字段（display/billing/model）直接忽略。
func DecodePayload(raw []byte) (Payload, error) {
	if len(strings.TrimSpace(string(raw))) == 0 || string(strings.TrimSpace(string(raw))) == "null" {
		return Payload{}, fmt.Errorf("contract 不能为空")
	}
	var p Payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return Payload{}, fmt.Errorf("contract 结构非法: %w", err)
	}
	return p, nil
}

// Marshal 返回规范化后的 authoring JSON（用于落库）。
func (p Payload) Marshal() ([]byte, error) { return json.Marshal(p) }
