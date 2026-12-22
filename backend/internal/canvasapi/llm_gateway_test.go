package canvasapi

import (
	"encoding/json"
	"testing"
)

func TestRewriteModelPreservesRawFields(t *testing.T) {
	raw := []byte(`{"model":"cloud:old","temperature":0.7,"max_tokens":9007199254740993,"tools":[{"type":"function"}]}`)
	out, err := rewriteModel(raw, "deepseek-v4.1-flash")
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	if string(body["model"]) != `"deepseek-v4.1-flash"` {
		t.Fatalf("model 未替换：%s", body["model"])
	}
	if string(body["max_tokens"]) != "9007199254740993" {
		t.Fatalf("大整数被改写：%s", body["max_tokens"])
	}
	if string(body["tools"]) == "" {
		t.Fatal("tools 字段丢失")
	}
}

func TestUnsupportedGatewayInputUsesModelConfig(t *testing.T) {
	raw := []byte(`{"model":"x","messages":[{"role":"user","content":[{"type":"text","text":"看"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA=="}},{"type":"input_audio","input_audio":{"data":"AA==","format":"wav"}},{"type":"video_url","video_url":{"url":"data:video/mp4;base64,AA=="}}]}]}`)

	if input, bad := unsupportedGatewayInput(raw, ChatInputCaps{Image: true, Audio: false, Video: false}); !bad || input != "音频" {
		t.Fatalf("应识别音频不支持，实际 input=%q bad=%v", input, bad)
	}
	if input, bad := unsupportedGatewayInput(raw, ChatInputCaps{Image: true, Audio: true, Video: true}); bad {
		t.Fatalf("模型配置允许时不应拦截，实际 input=%q", input)
	}
}

func TestGatewayBodyLimitHasRoomForMultimodalHistory(t *testing.T) {
	if llmGatewayMaxBody <= 8<<20 {
		t.Fatalf("网关请求上限 %d 不应低于旧值 8MiB", llmGatewayMaxBody)
	}
}