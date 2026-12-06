package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"lingdong-api/internal/model"
	"lingdong-api/internal/relay"
	specdsl "lingdong-api/internal/relay/spec"
	specsvc "lingdong-api/internal/service/spec"
)

// 适配器矩阵：不同模型类型 + 常见非标接口形态。
//
// 这里不跑真实 LLM，而是把助手最终必须产出的「规格 + 提案」形状固定下来，
// 用与 validate_draft 相同的 DecodePlan/ValidateStructure 和 spec.Validate
// 做纯结构校验；DB 全链路（apply + 落库）见 TestAdapterSpecMatrixApply。
//
// 覆盖：
//   - chat：passthrough + 自定义鉴权头
//   - image：同步 + 字段改名/信封
//   - image：异步 bridge（提交 + 轮询 + 结果 URL）
//   - video：async task（提交 + 轮询 + status_map）
//   - music：async task（提交 + 轮询 + 结果 URL）
//   - audio：bridge（IndexTTS 二进制回传）
type adapterMatrixCase struct {
	name     string
	slug     string
	spec     string
	modality string
	billing  string
	prices   string
}

func adapterMatrixCases() []adapterMatrixCase {
	return []adapterMatrixCase{
		{
			name:     "chat-passthrough",
			slug:     "chat-passthrough",
			modality: "chat",
			billing:  "tokens",
			prices:   `"input_price":500000,"output_price":1500000`,
			spec: `{
			  "slug":"chat-passthrough",
			  "label":"Matrix Chat","vendor":"relayco",
			  "endpoints":{
			    "chat/completions":{
			      "method":"POST","path":"/v1/chat/completions",
			      "auth":{"in":"header","name":"x-api-key","prefix":""},
			      "passthrough":true
			    }
			  }
			}`,
		},
		{
			name:     "image-sync-renamed",
			slug:     "image-sync-renamed",
			modality: "image",
			billing:  "spec",
			prices:   `"spec_prices":{"kind":"per_image","tier_price":{"1K":100000},"max_n":1,"resolution_fixed":"1K"}`,
			spec: `{
			  "slug":"image-sync-renamed",
			  "label":"Matrix Image","vendor":"relayco",
			  "endpoints":{
			    "images/generations":{
			      "method":"POST","path":"/v1/images/generate",
			      "auth":{"in":"header","name":"authorization","prefix":"Bearer "},
			      "body":{"copy":{"prompt":"$req.prompt","size":"$req.size"}},
			      "extract":{"result_urls":{"path":"$.data[*].url"}}
			    }
			  }
			}`,
		},
		{
			name:     "image-async-bridge",
			slug:     "image-async-bridge",
			modality: "image",
			billing:  "spec",
			prices:   `"spec_prices":{"kind":"per_image","tier_price":{"1K":100000},"max_n":1,"resolution_fixed":"1K"}`,
			spec: `{
			  "slug":"image-async-bridge",
			  "label":"Matrix Image Async","vendor":"relayco",
			  "endpoints":{
			    "images/generations":{
			      "method":"POST","path":"/v1/images/submit",
			      "auth":{"in":"header","name":"authorization","prefix":"Bearer "},
			      "body":{"copy":{"prompt":"$req.prompt"}},
			      "extract":{"task_id":"$.task_id"},
			      "async":{"mode":"bridge","poll":"images/generations@poll","timeout_secs":30,"interval_ms":200}
			    },
			    "images/generations@poll":{
			      "method":"GET","path":"/v1/images/result/{task_id}",
			      "extract":{"status":"$.status","result_urls":{"path":"$.images[*].url"}},
			      "status_map":{"succeeded":["DONE"],"failed":["FAILED"],"running":["RUNNING"]}
			    }
			  }
			}`,
		},
		{
			name:     "video-task",
			slug:     "video-task",
			modality: "video",
			billing:  "spec",
			prices:   `"spec_prices":{"kind":"per_video","second_price":{"720p":10000},"max_seconds":10}`,
			spec: `{
			  "slug":"video-task",
			  "label":"Matrix Video","vendor":"relayco",
			  "endpoints":{
			    "video/generations":{
			      "method":"POST","path":"/v1/video/submit",
			      "auth":{"in":"header","name":"authorization","prefix":"Bearer "},
			      "body":{"copy":{"prompt":"$req.prompt","seconds":"$req.seconds"}},
			      "extract":{"task_id":"$.task_id"},
			      "async":{"mode":"task","poll":"video/generations@poll"}
			    },
			    "video/generations@poll":{
			      "method":"GET","path":"/v1/video/result/{task_id}",
			      "extract":{"status":"$.status","result_urls":{"path":"$.videos[*].url"}},
			      "status_map":{"succeeded":["DONE"],"failed":["FAILED"],"running":["RUNNING"]}
			    }
			  }
			}`,
		},
		{
			name:     "music-task",
			slug:     "music-task",
			modality: "music",
			billing:  "spec",
			prices:   `"spec_prices":{"kind":"per_clip","max_n":2,"per_clip_price":50000}`,
			spec: `{
			  "slug":"music-task",
			  "label":"Matrix Music","vendor":"relayco",
			  "endpoints":{
			    "audio/music/generations":{
			      "method":"POST","path":"/v1/music/submit",
			      "auth":{"in":"header","name":"authorization","prefix":"Bearer "},
			      "body":{"copy":{"prompt":"$req.prompt"}},
			      "extract":{"task_id":"$.task_id"},
			      "async":{"mode":"task","poll":"audio/music/generations@poll"}
			    },
			    "audio/music/generations@poll":{
			      "method":"GET","path":"/v1/music/result/{task_id}",
			      "extract":{"status":"$.status","result_urls":{"path":"$.clips[*].audio_url"}},
			      "status_map":{"succeeded":["DONE"],"failed":["FAILED"],"running":["RUNNING"]}
			    }
			  }
			}`,
		},
		{
			name:     "audio-bridge",
			slug:     "autodl-indextts",
			modality: "audio",
			billing:  "spec",
			prices:   `"spec_prices":{"kind":"per_second","per_second_price":1000,"min_price":10000,"max_seconds":60}`,
			spec:     indexttsSpec,
		},
	}
}

func TestAdapterSpecMatrix(t *testing.T) {
	for _, c := range adapterMatrixCases() {
		t.Run(c.name, func(t *testing.T) {
			sp, err := specdsl.Decode([]byte(c.spec))
			if err != nil {
				t.Fatalf("规格解析失败: %v", err)
			}
			if err := sp.Validate(); err != nil {
				t.Fatalf("规格校验失败: %v", err)
			}
			plan, err := DecodePlan([]byte(adapterMatrixPlan(c.slug, c.name, c.modality, c.billing, c.prices, c.spec)))
			if err != nil {
				t.Fatalf("提案解析失败: %v", err)
			}
			if err := plan.ValidateStructure(ProposalKindChange); err != nil {
				t.Fatalf("提案结构校验失败: %v", err)
			}
		})
	}
}

// TestAdapterSpecMatrixApply 是全链路导入门禁：每种形态都必须能 apply 落库。
// 每个子用例独立 schema，避免 vendor/slug 冲突；未设置 LD_TEST_DSN 时跳过。
func TestAdapterSpecMatrixApply(t *testing.T) {
	for _, c := range adapterMatrixCases() {
		t.Run(c.name, func(t *testing.T) {
			gdb := withAgentDB(t)
			prop := createProposal(t, adapterMatrixPlan(c.slug, c.name, c.modality, c.billing, c.prices, c.spec))
			res, err := Apply(context.Background(), prop.ID, prop.PlanHash, 7)
			if err != nil {
				t.Fatalf("apply 失败: %v", err)
			}
			if res.Ops != 5 {
				t.Fatalf("应执行 5 个操作，实际 %d", res.Ops)
			}
			var spec model.AdapterSpec
			if err := gdb.Where("slug = ?", c.slug).First(&spec).Error; err != nil {
				t.Fatalf("规格未落库: %v", err)
			}
			var ch model.Channel
			if err := gdb.Where("adapter_id = ?", "spec:"+c.slug).First(&ch).Error; err != nil {
				t.Fatalf("渠道未落库: %v", err)
			}
			var m model.Model
			if err := gdb.Where("id = ?", "m-"+c.name).First(&m).Error; err != nil {
				t.Fatalf("模型未落库: %v", err)
			}
			var bindings []model.ModelBinding
			if err := gdb.Where("model_id = ?", m.ID).Find(&bindings).Error; err != nil {
				t.Fatalf("查询绑定失败: %v", err)
			}
			if len(bindings) != 1 || bindings[0].ChannelID != ch.ID {
				t.Fatalf("绑定不正确: %+v", bindings)
			}
		})
	}
}

// TestSpecSupportMatrix 固定「非标接口判级」的边界：
//   - 改名/信封/状态映射/异步 = L2（声明式规格可承载）；
//   - 签名/多步/WebSocket/回调/上传 = L3（必须写内置适配器，不能硬套规格）。
//
// 这条用例防止历史回退：曾把 transform/envelope/status 判成 L3，导致助手提前放弃。
func TestSpecSupportMatrix(t *testing.T) {
	cases := []struct {
		name     string
		features []string
		want     string
	}{
		{"renamed-envelope-async", []string{"field rename", "envelope", "async", "status map"}, "L2"},
		{"openai-compatible", []string{"openai compatible"}, "L1"},
		{"hmac-signature", []string{"HMAC signature"}, "L3"},
		{"multi-step", []string{"multi-step token exchange"}, "L3"},
		{"websocket", []string{"WebSocket"}, "L3"},
		{"callback", []string{"callback"}, "L3"},
		{"upload", []string{"upload"}, "L3"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			args, _ := json.Marshal(map[string]any{"features": c.features})
			got, err := toolSpecSupportCheck(nil, args)
			if err != nil {
				t.Fatalf("判级失败: %v", err)
			}
			m, ok := got.(map[string]any)
			if !ok {
				t.Fatalf("判级返回形状不对: %#v", got)
			}
			if m["level"] != c.want {
				t.Fatalf("期望 %s，实际 %v（reasons=%v）", c.want, m["level"], m["reasons"])
			}
		})
	}
}

func adapterMatrixPlan(slug, name, modality, billing, prices, spec string) string {
	return `{
	  "summary":"矩阵用例 ` + name + `",
	  "operations":[
	    {"op":"create","entity":"vendor","key":"relayco","data":{"name":"Matrix Vendor"}},
	    {"op":"create","entity":"adapter_spec","key":"` + slug + `","data":{"label":"Matrix","vendor":"relayco","spec":` + spec + `}},
	    {"op":"create","entity":"channel","key":"ch-` + name + `","data":{
	      "name":"Matrix Channel","adapter_id":"spec:` + slug + `",
	      "base_url":"https://api.example.com","keys":["sk-test"],"groups":["default"]}},
	    {"op":"create","entity":"model","key":"m-` + name + `","data":{
	      "display_name":"Matrix ` + modality + `","vendor":"relayco","modality":"` + modality + `",
	      "billing_mode":"` + billing + `","enabled":true,` + prices + `}},
	    {"op":"replace","entity":"model_bindings","key":"m-` + name + `","data":{
	      "bindings":[{"channel_key":"ch-` + name + `","upstream_model":"m-` + name + `"}]}}
	  ]
	}`
}

// TestAdapterMatrixChatForward 验证「chat 直通 + 自定义鉴权头」真正能打通调用。
// 与 TestIndexTTSEndToEnd 一起覆盖两条代表性调用链：
//   - chat：passthrough，响应原样回传；
//   - audio：bridge，提交 → 轮询 → 下载。
func TestAdapterMatrixChatForward(t *testing.T) {
	t.Setenv("LD_UPSTREAM_ALLOW_PRIVATE", "1")
	withAgentDB(t)
	var gotKey, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey, gotPath = r.Header.Get("x-api-key"), r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"pong"}}]}`))
	}))
	defer srv.Close()

	plan := strings.ReplaceAll(
		adapterMatrixPlan("chat-passthrough", "chat-passthrough", "chat", "tokens", `"input_price":500000,"output_price":1500000`, adapterMatrixCases()[0].spec),
		"https://api.example.com", srv.URL,
	)
	prop := createProposal(t, plan)
	if _, err := Apply(context.Background(), prop.ID, prop.PlanHash, 1); err != nil {
		t.Fatalf("apply 失败: %v", err)
	}

	sp, err := specsvc.ResolveBySlug("chat-passthrough")
	if err != nil {
		t.Fatalf("规格未注册: %v", err)
	}
	adapter := specdsl.New(sp)
	raw, err := adapter.Forward(context.Background(), &relay.ChannelConfig{BaseURL: srv.URL, APIKey: "sk-test"}, &relay.RelayRequest{
		Model: "m-chat-passthrough", ModelID: "m-chat-passthrough",
		Body: json.RawMessage(`{"model":"m-chat-passthrough","messages":[{"role":"user","content":"ping"}]}`),
	}, "/v1/chat/completions")
	if err != nil {
		t.Fatalf("调用失败: %v", err)
	}
	if !strings.Contains(string(raw.Body), "pong") {
		t.Fatalf("响应未透传: %s", raw.Body)
	}
	if gotPath != "/v1/chat/completions" {
		t.Fatalf("上游路径不对: %s", gotPath)
	}
	if gotKey != "sk-test" {
		t.Fatalf("鉴权头未按规格注入: %q", gotKey)
	}
}
