package contract

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
)

// TestSchemaFixturesPassGoValidation 守住“Schema 能过、Go 校验也能过”。
//
// 单测里的 payload 是手写的，容易和 docs fixtures 漂移；这里直接读契约门禁使用的
// 同一份 fixtures，确保 Go 端不是另一套规则。
func TestSchemaFixturesPassGoValidation(t *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "..", "docs", "impl", "model-contract", "fixtures", "all.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		// 公开仓不携带 docs/（见 .gitignore 的公开仓白名单），纯 clone/CI 下 fixtures 必然缺失。
		// 与 apicontract/reference_doc_test.go 同口径：目录不存在就跳过，存在但读不到才算失败。
		if errors.Is(err, os.ErrNotExist) {
			t.Skip("未找到 docs fixtures（公开仓不携带 docs/），跳过")
		}
		t.Fatalf("读取 fixtures 失败: %v", err)
	}
	var contract modelcontract.ModelContract
	if err := json.Unmarshal(raw, &contract); err != nil {
		t.Fatalf("解析 fixtures 失败: %v", err)
	}
	if len(contract.Models) == 0 {
		t.Fatal("fixtures 没有模型")
	}
	for _, element := range contract.Models {
		payload := Payload{
			Capability:   element.Capability,
			Capabilities: element.Capabilities,
			Params:       element.Params,
			Operations:   element.Operations,
			Limits:       element.Limits,
		}
		m := model.Model{ID: element.Model, Modality: modalityOfContract(element.Capability)}
		if issues := ValidatePayload(m, payload); len(issues) > 0 {
			t.Errorf("%s 未通过 Go 校验: %+v", element.Model, issues)
		}
	}
}

func modalityOfContract(capability modelcontract.ModelCapability) string {
	switch capability {
	case modelcontract.ModelCapabilityLlm:
		return "chat"
	case modelcontract.ModelCapabilityImage:
		return "image"
	case modelcontract.ModelCapabilityVideo:
		return "video"
	case modelcontract.ModelCapabilityTTS:
		return "audio"
	case modelcontract.ModelCapabilityASR:
		return "asr"
	case modelcontract.ModelCapabilityMusic:
		return "music"
	default:
		return ""
	}
}
