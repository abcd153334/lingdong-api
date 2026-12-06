package contract

import (
	"errors"

	"gorm.io/gorm"

	"lingdong-api/internal/modelcontract"
)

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
