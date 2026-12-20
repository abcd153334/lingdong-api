package usermodel

import (
	"lingdong-api/internal/db"
	"lingdong-api/internal/service/contract"
)

// CloudModels 返回平台契约里的全部云端条目（按契约顺序）。
//
// 与执行期解析共用同一个转换点（`cloudEntryOf`）：再写一份映射就是第二个真相源，
// 新增字段时必然漂移。契约不可用时返回空列表（与「没有云端模型」同义）。
func CloudModels() ([]ModelEntry, error) {
	snap, err := contract.Public(db.DB)
	if err != nil {
		return nil, err
	}
	if snap == nil {
		return nil, nil
	}
	out := make([]ModelEntry, 0, len(snap.Contract.Models))
	for _, element := range snap.Contract.Models {
		out = append(out, cloudEntryOf(element))
	}
	return out, nil
}

// CloudLLMModels 只返回能力为 llm 的云端条目。
func CloudLLMModels() ([]ModelEntry, error) {
	all, err := CloudModels()
	if err != nil {
		return nil, err
	}
	out := make([]ModelEntry, 0, len(all))
	for _, entry := range all {
		if entry.Capability == "llm" {
			out = append(out, entry)
		}
	}
	return out, nil
}
