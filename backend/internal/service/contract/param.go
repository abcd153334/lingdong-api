package contract

import (
	"encoding/json"
	"errors"
	"strings"

	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
)

// ExplicitImageMaskField 直读 model_capabilities.rules 中管理员显式配置的 image.maskField。
// 空值返回 ""，供出站按候选 cand.AdapterID 逐个解析；不可与契约编译后的 MaskField 混用。
func ExplicitImageMaskField(db *gorm.DB, modelID string) string {
	if db == nil || strings.TrimSpace(modelID) == "" {
		return ""
	}
	var row model.ModelCapabilityConfig
	if err := db.Select("rules").First(&row, "model_id = ?", modelID).Error; err != nil {
		return ""
	}
	if len(row.Rules) == 0 {
		return ""
	}
	var parsed struct {
		Image *struct {
			MaskField string `json:"maskField"`
		} `json:"image"`
	}
	if err := json.Unmarshal(row.Rules, &parsed); err != nil || parsed.Image == nil {
		return ""
	}
	return strings.TrimSpace(parsed.Image.MaskField)
}

// ParamOf 返回模型契约中指定 key 的参数；没有契约或没有该参数返回 nil。
//
// 只读 authoring 数据，不新增缓存层：调用方（如 TTS 入参归一化）只在需要判断
// 某个扩展字段是否被模型声明时使用，与 CapsForModel 的直接 DB 读取方式一致。
func ParamOf(db *gorm.DB, modelID, key string) (*modelcontract.ParamElement, error) {
	row, err := Get(db, modelID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	payload, err := DecodePayload(row.Payload)
	if err != nil {
		return nil, err
	}
	for i := range payload.Params {
		if payload.Params[i].Key == key {
			return &payload.Params[i], nil
		}
	}
	return nil, nil
}
