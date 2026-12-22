package presets

import (
	"encoding/json"
	"testing"

	"lingdong-api/internal/modelcontract"
)

func TestMergeExtraParams(t *testing.T) {
	existing := []byte(`[{"key":"watermark","label":"水印","type":"boolean","control":"switch","target":{"in":"body","name":"watermark"}}]`)
	preset := []modelcontract.ParamElement{
		{Key: "generate_audio", Label: "生成有声视频", Type: modelcontract.ParamTypeBoolean, Control: modelcontract.Switch, Target: modelcontract.Target{In: modelcontract.Body, Name: "generate_audio"}},
	}
	raw := mergeExtraParams(existing, preset)
	if jsonSame(raw, existing) {
		t.Fatal("缺失键应被补齐")
	}
	var got []modelcontract.ParamElement
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("解析合并结果失败：%v", err)
	}
	if len(got) != 2 || got[1].Key != "generate_audio" {
		t.Fatalf("合并结果应保留既有键并追加缺失键：%+v", got)
	}
	// 再次合并等价：不重复追加，且不改写既有内容。
	if again := mergeExtraParams(raw, preset); !jsonSame(again, raw) {
		t.Fatal("重复合并应幂等")
	}
}
