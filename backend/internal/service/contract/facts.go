package contract

import (
	"errors"

	"gorm.io/gorm"

	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
)

// Facts 是供 relay / 文档 / 任务队列读取的契约事实（features / operations / limits）。
//
// 它是 models.capabilities / models.endpoints 的替代读取口；过渡期调用方
// 应「优先读 Facts，读不到再回落旧列」。
type Facts struct {
	Model      string               `json:"model"`
	Capability string               `json:"capability"`
	Features   []string             `json:"features"`
	Operations []string             `json:"operations"`
	Limits     modelcontract.Limits `json:"limits"`
}

// FactsFromPayload 从 authoring 数据派生事实（纯函数）。
func FactsFromPayload(modelID string, p Payload) Facts {
	f := Facts{
		Model:      modelID,
		Capability: string(p.Capability),
		Features:   make([]string, 0, len(p.Capabilities.Features)),
		Operations: make([]string, 0, len(p.Operations)),
		Limits:     p.Limits,
	}
	for _, feature := range p.Capabilities.Features {
		f.Features = append(f.Features, string(feature))
	}
	for _, op := range p.Operations {
		f.Operations = append(f.Operations, string(op.Shape))
	}
	return f
}

// FactsOf 读取某个模型当前生效的契约事实。
//
// 没有契约行时返回 gorm.ErrRecordNotFound；调用方可用 errors.Is 判断。
func FactsOf(db *gorm.DB, modelID string) (Facts, error) {
	var row model.ModelContract
	if err := db.First(&row, "model_id = ?", modelID).Error; err != nil {
		return Facts{}, err
	}
	payload, err := DecodePayload(row.Payload)
	if err != nil {
		return Facts{}, err
	}
	facts := FactsFromPayload(modelID, payload)
	var m model.Model
	if err := db.First(&m, "id = ?", modelID).Error; err == nil {
		if capability, ok := CapabilityOf(m.Modality); ok {
			facts.Capability = string(capability)
		}
	}
	return facts, nil
}

// FactsByModels 批量读取契约事实（一次查询），键为 model id。
func FactsByModels(db *gorm.DB, ids []string) (map[string]Facts, error) {
	out := make(map[string]Facts, len(ids))
	if db == nil || len(ids) == 0 {
		return out, nil
	}
	var rows []model.ModelContract
	if err := db.Where("model_id IN ?", ids).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		payload, err := DecodePayload(row.Payload)
		if err != nil {
			continue
		}
		out[row.ModelID] = FactsFromPayload(row.ModelID, payload)
	}
	return out, nil
}

// FeatureCaps 把契约 features 转成 apidoc 能力词。
func FeatureCaps(features []modelcontract.Feature) []apidoc.Cap {
	out := make([]apidoc.Cap, 0, len(features))
	for _, f := range features {
		out = append(out, apidoc.Cap(f))
	}
	return out
}

// EndpointForShape 把操作 shape 映射为平台端点键（不含 /v1 前缀）。
func EndpointForShape(shape modelcontract.ShapeID) string {
	switch shape {
	case modelcontract.ChatCompletions:
		return "chat/completions"
	case modelcontract.ImageGenerate:
		return "images/generations"
	case modelcontract.ImageEdit:
		return "images/edits"
	case modelcontract.ImageVariation:
		return "images/variations"
	case modelcontract.VideoSubmit:
		return "video/generations"
	case modelcontract.AudioSpeech:
		return "audio/speech"
	case modelcontract.AudioTranscriptions:
		return "audio/transcriptions"
	case modelcontract.AudioTranslations:
		return "audio/translations"
	case modelcontract.AudioCaptions:
		return "audio/captions"
	case modelcontract.MusicGenerate:
		return "audio/music/generations"
	case modelcontract.LyricsGenerate:
		return "audio/lyrics"
	case modelcontract.FilesUpload:
		return "files"
	}
	return ""
}

// OperationEndpoints 返回 operations 对应的端点键（去重、保序）。
func OperationEndpoints(ops []modelcontract.OperationElement) []string {
	out := make([]string, 0, len(ops))
	seen := make(map[string]struct{}, len(ops))
	for _, op := range ops {
		key := EndpointForShape(op.Shape)
		if key == "" {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, key)
	}
	return out
}

// ModelFacts 用契约上的能力与端点构造文档事实。
func ModelFacts(m model.Model, f Facts) apidoc.ModelFacts {
	caps := make([]apidoc.Cap, 0, len(f.Features))
	for _, feature := range f.Features {
		caps = append(caps, apidoc.Cap(feature))
	}
	return apidoc.FactsOf(&m, caps, OperationEndpointsFromStrings(f.Operations))
}

// ModelSupportsEndpoint 判断模型契约 operations 是否声明了某个端点键。
//
// 端点是模型级事实：不能只按 modality 判断，否则拿作曲模型调用写词端点会被受理。
func ModelSupportsEndpoint(ops []string, endpointKey string) bool {
	for _, endpoint := range OperationEndpointsFromStrings(ops) {
		if endpoint == endpointKey {
			return true
		}
	}
	return false
}

// OperationEndpointsFromStrings 是 OperationEndpoints 的字符串版本（供 Facts 复用）。
func OperationEndpointsFromStrings(ops []string) []string {
	out := make([]string, 0, len(ops))
	seen := make(map[string]struct{}, len(ops))
	for _, op := range ops {
		key := EndpointForShape(modelcontract.ShapeID(op))
		if key == "" {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, key)
	}
	return out
}

// FactsOfModel 是「优先读契约」的单模型读取口。
//
// 返回 found=false 表示没有契约行，调用方应回落到 apidoc.FactsOf(models 行)。
func FactsOfModel(db *gorm.DB, m *model.Model) (apidoc.ModelFacts, bool, error) {
	if db == nil || m == nil {
		return apidoc.ModelFacts{}, false, nil
	}
	facts, err := FactsOf(db, m.ID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return apidoc.ModelFacts{}, false, nil
		}
		return apidoc.ModelFacts{}, false, err
	}
	return ModelFacts(*m, facts), true, nil
}

// CapsForModel 读取单个模型的契约 features（apidoc 能力词）。
//
// found=false 表示没有契约行或数据不可解码，调用方应回落旧列。
func CapsForModel(db *gorm.DB, modelID string) ([]apidoc.Cap, bool) {
	if db == nil {
		return nil, false
	}
	var row model.ModelContract
	if err := db.First(&row, "model_id = ?", modelID).Error; err != nil {
		return nil, false
	}
	payload, err := DecodePayload(row.Payload)
	if err != nil {
		return nil, false
	}
	return FeatureCaps(payload.Capabilities.Features), true
}
