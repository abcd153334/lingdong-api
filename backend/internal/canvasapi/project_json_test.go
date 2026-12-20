package canvasapi

import (
	"encoding/json"
	"testing"
	"time"

	"lingdong-api/internal/model"
)

// project.json 是**物化投影**：桌面云缓存与画布都按它读，字段集合必须稳定。
// 这里锁字段名与恒定值，防止投影被悄悄改名/删字段导致对端读不到。
func TestMaterializeProjectJSONFields(t *testing.T) {
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	raw, err := model.NewJSON(map[string]any{"aspectRatio": "16:9", "styleName": "国风"})
	if err != nil {
		t.Fatalf("构造 settings 失败：%v", err)
	}
	p := &projectRow{ID: "01ABC", Name: "画布", Settings: raw, CreatedAt: now, UpdatedAt: now}

	body, err := materializeProjectJSON(p)
	if err != nil {
		t.Fatalf("materializeProjectJSON 失败：%v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("project.json 不是合法 JSON：%v", err)
	}
	for _, key := range []string{
		"id", "name", "mode", "origin", "cloud_id", "episode_count",
		"aspect_ratio", "style_name", "settings", "created_at", "updated_at",
	} {
		if _, ok := got[key]; !ok {
			t.Fatalf("project.json 缺少字段 %q：%s", key, body)
		}
	}
	if got["mode"] != "canvas" || got["origin"] != "cloud" || got["cloud_id"] != "01ABC" {
		t.Fatalf("mode/origin/cloud_id 必须恒定：%v", got)
	}
	if got["aspect_ratio"] != "16:9" || got["style_name"] != "国风" {
		t.Fatalf("settings 投影错误：%v", got)
	}
}
