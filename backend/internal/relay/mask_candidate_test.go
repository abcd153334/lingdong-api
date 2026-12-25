package relay

import (
	"bytes"
	"encoding/json"
	"testing"

	"lingdong-api/internal/modelcap"
)

func TestExtractAndReinjectMaskSingleField(t *testing.T) {
	original := []byte(`{"model":"gpt-image-2.5","prompt":"x","mask_url":"https://cdn.example.com/m.png"}`)
	explicit := modelcap.NormalizeImageMaskField("") // 管理员未显式配置 → 默认 mask

	clean, maskURL, err := ExtractMask(original, explicit)
	if err != nil {
		t.Fatalf("ExtractMask 失败: %v", err)
	}
	if maskURL != "https://cdn.example.com/m.png" {
		t.Fatalf("应抽到别名 mask_url 的值，实际 %q", maskURL)
	}
	for _, rawKey := range []string{"mask", "mask_url"} {
		if bytes.Contains(clean, []byte(`"`+rawKey+`"`)) {
			t.Fatalf("干净 body 不应残留别名 %s: %s", rawKey, clean)
		}
	}

	reinject := func(maskField string) map[string]any {
		obj := map[string]any{}
		if err := json.Unmarshal(clean, &obj); err != nil {
			t.Fatalf("unmarshal clean: %v", err)
		}
		field := modelcap.NormalizeImageMaskField(maskField)
		obj[field] = maskURL
		return obj
	}
	if v := reinject(""); v["mask"] != maskURL {
		t.Fatalf("留空配置应写入默认 mask 键: %v", v)
	}
	if v := reinject("mask_url"); v["mask_url"] != maskURL || v["mask"] != nil {
		t.Fatalf("显式配置 mask_url 应写入 mask_url 且不残留 mask: %v", v)
	}
}

func TestExtractMaskCandidateConflictRejected(t *testing.T) {
	_, _, err := ExtractMask([]byte(`{"mask":"https://a/1.png","mask_url":"https://a/2.png"}`), "")
	if err == nil {
		t.Fatal("mask 与 mask_url 值冲突必须报错")
	}
}
