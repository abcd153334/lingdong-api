package task

import (
	"testing"

	"lingdong-api/internal/model"
	"lingdong-api/internal/relay"
	_ "lingdong-api/internal/relay/adapters" // 注册内置适配器，用于按真实能力断言
)

// TestEndpointCandidatesSupportedSyncVsAsync 锁死「同步执行按同步能力判定」：
// 火山方舟（Seedream）图片只有同步能力，画布图片走同步执行必须放行；
// 异步任务预检仍按异步端点能力，不能被同步能力误放行。
func TestEndpointCandidatesSupportedSyncVsAsync(t *testing.T) {
	candidates := func(adapterID string) []relay.Candidate {
		return []relay.Candidate{{
			AdapterID: adapterID,
			Channel:   &model.Channel{ID: 1, AdapterID: adapterID},
		}}
	}

	// 火山方舟：支持同步图片生成，但没有图片异步任务端点。
	ark := candidates("volcengine-ark")
	if !endpointCandidatesSupported(ark, "images/generations", true) {
		t.Fatal("volcengine-ark 应支持同步图片端点（画布图片发起前预检应放行）")
	}
	if endpointCandidatesSupported(ark, "images/generations", false) {
		t.Fatal("volcengine-ark 不支持图片异步端点，异步预检应拒绝")
	}
	if !endpointCandidatesSupported(ark, "video/generations", false) {
		t.Fatal("volcengine-ark 支持视频异步端点，异步预检应放行")
	}

	// grsai：同步与异步图片端点都支持。
	grsai := candidates("grsai")
	if !endpointCandidatesSupported(grsai, "images/generations", true) {
		t.Fatal("grsai 应支持同步图片端点")
	}
	if !endpointCandidatesSupported(grsai, "images/generations", false) {
		t.Fatal("grsai 应支持图片异步端点")
	}

	// 边界：空端点键不预检；空候选/无渠道不通过；未知端点不通过。
	if !endpointCandidatesSupported(ark, "", true) || !endpointCandidatesSupported(ark, "", false) {
		t.Fatal("空端点键应跳过端点预检")
	}
	if endpointCandidatesSupported(nil, "images/generations", true) {
		t.Fatal("空候选不应通过预检")
	}
	if endpointCandidatesSupported([]relay.Candidate{{AdapterID: "grsai"}}, "images/generations", true) {
		t.Fatal("Channel 为空的候选不参与预检")
	}
	if endpointCandidatesSupported(ark, "not-a-real-endpoint", true) {
		t.Fatal("未知同步端点不应通过预检")
	}
}
