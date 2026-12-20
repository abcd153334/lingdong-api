package canvasapi

import (
	"encoding/json"
	"testing"
)

// 能力谓词与原因枚举同源：同一个谓词同时给出「能不能」与「为什么不能」。
func TestWorkerCapabilitiesPredicate(t *testing.T) {
	cases := []struct {
		name       string
		probe      workerCapabilities
		capability string
		online     bool
		reason     string
	}{
		{
			name:       "全部满足",
			probe:      workerCapabilities{enabled: true, active: 2, caps: map[string]bool{"previz": true}},
			capability: "previz",
			online:     true,
			reason:     "",
		},
		{
			name:       "全局开关关闭",
			probe:      workerCapabilities{enabled: false, active: 2, caps: map[string]bool{"previz": true}},
			capability: "previz",
			online:     false,
			reason:     capabilityReasonWorkerDisabled,
		},
		{
			name:       "无在线节点",
			probe:      workerCapabilities{enabled: true, active: 0, caps: map[string]bool{}},
			capability: "previz",
			online:     false,
			reason:     capabilityReasonNoOnlineWorker,
		},
		{
			name:       "节点未上报该能力",
			probe:      workerCapabilities{enabled: true, active: 1, caps: map[string]bool{"agent": true}},
			capability: "previz",
			online:     false,
			reason:     capabilityReasonCapNotReported,
		},
	}
	for _, tc := range cases {
		if got := tc.probe.online(tc.capability); got != tc.online {
			t.Fatalf("%s：online=%v want %v", tc.name, got, tc.online)
		}
		if got := tc.probe.reason(tc.capability); got != tc.reason {
			t.Fatalf("%s：reason=%q want %q", tc.name, got, tc.reason)
		}
	}
}

// host-capabilities 的 JSON 形状：`capabilities` 布尔映射不动，顶层新增 `capabilityReasons`（枚举）。
func TestHostCapabilitiesJSONShape(t *testing.T) {
	var out hostCapabilitiesResp
	out.Capabilities.Media = true
	out.Capabilities.Previz = true
	out.Workers.Active = 1
	out.Workers.Version = "1.2.3"
	out.CapabilityReasons = map[string]string{"kiln": capabilityReasonCapNotReported}

	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	var view map[string]any
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	caps, ok := view["capabilities"].(map[string]any)
	if !ok {
		t.Fatalf("capabilities 必须仍是布尔映射：%s", raw)
	}
	for _, key := range []string{"media", "ffmpeg", "agent", "previz", "kiln"} {
		if _, isBool := caps[key].(bool); !isBool {
			t.Fatalf("capabilities.%s 必须是布尔：%s", key, raw)
		}
	}
	workers, ok := view["workers"].(map[string]any)
	if !ok || workers["active"] != float64(1) || workers["version"] != "1.2.3" {
		t.Fatalf("workers.active/version 必须保留：%s", raw)
	}
	reasons, ok := view["capabilityReasons"].(map[string]any)
	if !ok {
		t.Fatalf("capabilityReasons 必须是顶层对象：%s", raw)
	}
	if reasons["kiln"] != capabilityReasonCapNotReported {
		t.Fatalf("原因必须是枚举：%s", raw)
	}
	if _, exists := reasons["previz"]; exists {
		t.Fatalf("可用能力不应带原因：%s", raw)
	}
}

// 原因枚举只有三个取值：客户端按枚举翻译文案，服务端不出中文。
func TestCapabilityReasonEnumValues(t *testing.T) {
	want := map[string]string{
		"worker_disabled":  capabilityReasonWorkerDisabled,
		"no_online_worker": capabilityReasonNoOnlineWorker,
		"cap_not_reported": capabilityReasonCapNotReported,
	}
	for value, constant := range want {
		if value != constant {
			t.Fatalf("枚举值漂移：%q != %q", value, constant)
		}
	}
}
