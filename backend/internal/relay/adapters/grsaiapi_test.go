package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"lingdong-api/internal/relay"
)

// 本文件是 Grsai 适配器的**模拟请求测试**：httptest 扮演上游，内置模型逐个走真实的
// SubmitTask / PollTaskDetailed / Forward，断言出站报文的每一个字段。
//
// 为什么必须逐字段断言而不是"打一次看有没有报错"：本适配器的全部价值就在于
// 「把平台字段翻译成上游字段」。翻译错了不会报错 —— 上游照收，只是按默认值出片，
// 而账单按用户写的档位收钱。那种缺陷只有逐字段比对才抓得到。

// ---------------------------------------------------------------- 脚手架

// grsaiRec 记录一次上游请求的观测值。
type grsaiRec struct {
	method string
	path   string
	query  url.Values
	auth   string
	ct     string
	body   map[string]any
	raw    string
	hits   *atomic.Int32
}

// startGrsai 起一个假上游；reply 决定状态码与响应体。
func startGrsai(t *testing.T, reply func(w http.ResponseWriter, r *http.Request)) (*httptest.Server, *grsaiRec) {
	t.Helper()
	var hits atomic.Int32
	rec := &grsaiRec{hits: &hits}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		rec.method = r.Method
		rec.path = r.URL.Path
		rec.query = r.URL.Query()
		rec.auth = r.Header.Get("Authorization")
		rec.ct = r.Header.Get("Content-Type")
		buf, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		rec.raw = string(buf)
		rec.body = nil
		_ = json.Unmarshal(buf, &rec.body)
		reply(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

// grsaiJSON 写一段 JSON 响应。
func grsaiJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

// grsaiCfg 构造一份渠道配置（密钥固定，便于断言鉴权头）。
func grsaiCfg(base string, opts []byte) *relay.ChannelConfig {
	return &relay.ChannelConfig{BaseURL: base, APIKey: "sk-test", Timeout: 5 * time.Second, Options: opts}
}

// grsaiSubmitOK 是提交成功的标准响应。
const grsaiSubmitOK = `{"id":"14-5f3cf761-a4bb-486a-8016-77f490998f80","status":"running"}`

// submitGrsai 提交（视频端点）并返回 (taskID, req)，req 用于断言回写的 SubKind。
func submitGrsai(t *testing.T, cfg *relay.ChannelConfig, modelID, body string, seconds int64, omit bool) (string, *relay.TaskSubmitRequest, error) {
	t.Helper()
	return submitGrsaiAt(t, cfg, modelID, body, seconds, omit, "video/generations")
}

// submitGrsaiAt 指定入站端点：提交闸门按端点判定承接能力，图像与视频必须各走各的。
func submitGrsaiAt(t *testing.T, cfg *relay.ChannelConfig, modelID, body string,
	seconds int64, omit bool, endpoint string) (string, *relay.TaskSubmitRequest, error) {
	t.Helper()
	return submitGrsaiAtMaskField(t, cfg, modelID, body, seconds, omit, endpoint, "")
}

// submitGrsaiAtMaskField 与 submitGrsaiAt 相同，但模拟网关按模型配置注入蒙版字段。
func submitGrsaiAtMaskField(t *testing.T, cfg *relay.ChannelConfig, modelID, body string,
	seconds int64, omit bool, endpoint, maskField string) (string, *relay.TaskSubmitRequest, error) {
	t.Helper()
	clean, maskURL, xerr := relay.ExtractMask([]byte(body), maskField)
	if xerr != nil {
		return "", nil, xerr
	}
	req := &relay.TaskSubmitRequest{
		ModelID: modelID, UpstreamModel: modelID, Body: clean,
		Seconds: seconds, OmitDuration: omit, EndpointKey: endpoint,
		MaskURL: maskURL, MaskField: maskField,
	}
	id, err := Grsai{}.SubmitTask(context.Background(), cfg, req)
	return id, req, err
}

// grsaiWantField 断言出站报文的某个键等于期望值（按 JSON 语义比较，避免 int/float 噪声）。
func grsaiWantField(t *testing.T, body map[string]any, key string, want any) {
	t.Helper()
	got, ok := body[key]
	if !ok {
		t.Fatalf("出站报文缺少 %q（报文：%s）", key, grsaiMarshal(body))
	}
	b, _ := json.Marshal(want)
	var norm any
	_ = json.Unmarshal(b, &norm)
	if !reflect.DeepEqual(got, norm) {
		t.Fatalf("%q 的出站值是 %#v，期望 %#v（报文：%s）", key, got, norm, grsaiMarshal(body))
	}
}

// grsaiWantAbsent 断言出站报文里没有这些键。
func grsaiWantAbsent(t *testing.T, body map[string]any, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if v, ok := body[k]; ok {
			t.Fatalf("出站报文不该出现 %q（值 %#v）：平台字段必须翻译后下发，不能两套写法并存", k, v)
		}
	}
}

func grsaiMarshal(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// wantGrsaiCaller 断言是调用方参数错误（400，不记渠道健康度）。
func wantGrsaiCaller(t *testing.T, err error, contains string) {
	t.Helper()
	if err == nil {
		t.Fatalf("期望参数错误，实际成功")
	}
	if !errors.Is(err, relay.ErrCallerParam) {
		t.Fatalf("期望 ErrCallerParam（调用方的问题），实际 %T：%v", err, err)
	}
	if contains != "" && !strings.Contains(err.Error(), contains) {
		t.Fatalf("文案应包含 %q，实际 %q", contains, err.Error())
	}
}

// ---------------------------------------------------------------- 契约

func TestGrsaiContracts(t *testing.T) {
	var a relay.Adapter = Grsai{}
	var _ relay.TaskAdapter = Grsai{}
	var _ relay.DetailedTaskPoller = Grsai{}
	var _ relay.EndpointSupporter = Grsai{}
	var _ relay.OptionsSupporter = Grsai{}
	var _ relay.ModelPreflighter = Grsai{}
	var _ relay.AsyncEndpointSupplier = Grsai{}
	var _ relay.MultipartURLSupporter = Grsai{}
	var _ relay.DeclarativeSupporter = Grsai{}

	if a.Name() != "grsai" {
		t.Fatalf("名称不对：%s", a.Name())
	}
	caps := a.Caps()
	for _, banned := range []string{"tts", "asr", "embedding", "music", "passthrough"} {
		for _, c := range caps {
			if c == banned {
				t.Fatalf("不能声明 %s（会让同步网关把该端点的请求派过来）：%v", banned, caps)
			}
		}
	}
	es := a.(relay.EndpointSupporter)
	// 图像两个同步端点是唯一放开的：上游只有异步，标准客户端只调同步，由适配器内部桥接。
	for _, k := range []relay.EndpointKind{relay.KindImagesGenerations, relay.KindImagesEdits} {
		if !es.SupportsEndpoint(k) {
			t.Fatalf("图像同步端点 %v 必须声明支持，否则标准客户端无法出图", k)
		}
	}
	for _, k := range []relay.EndpointKind{
		relay.KindChat, relay.KindCompletions, relay.KindEmbeddings,
		relay.KindImagesVariations, relay.KindAudioSpeech,
		relay.KindAudioTranscriptions, relay.KindAudioTranslations,
		relay.KindModerations, relay.KindRerank, relay.KindResponses,
	} {
		if es.SupportsEndpoint(k) {
			t.Fatalf("端点 %v 不该声明支持：本适配器没有对应实现，放行会在 Forward 里抛协议错并把健康渠道熔断", k)
		}
	}
	// edits 才需要把 multipart 文件转直链；generations 是纯 JSON。
	if !(Grsai{}).NeedsPublicURL(relay.KindImagesEdits) {
		t.Fatal("edits 端点必须要求公网直链（否则 multipart 文件会被原样发给 JSON 接口）")
	}
	if (Grsai{}).NeedsPublicURL(relay.KindImagesGenerations) {
		t.Fatal("generations 是纯 JSON，不该触发文件上传")
	}
}

// ---------------------------------------------------------------- 内置模型的提交

// TestGrsaiBuiltinModelsSubmit 是主用例：内置默认档案逐个走真实提交，
// 断言出站报文的每个字段（新增模型自动纳入；模型清单不是白名单）。
func TestGrsaiBuiltinModelsSubmit(t *testing.T) {
	cases := []struct {
		name        string
		modelID     string
		body        string
		seconds     int64
		omit        bool
		wantSubKind string
		// endpoint 是入站端点（空 = 视频）：提交闸门按它判承接能力。
		endpoint string
		want     map[string]any
		forbid   []string
	}{
		// ── 视频：wan-3.0 ──
		{
			name: "wan-3.0 文生视频", modelID: "wan-3.0",
			body:    `{"model":"wan-3.0","prompt":"清晨的渔港","seconds":10,"resolution":"720p","aspect_ratio":"16:9"}`,
			seconds: 10, wantSubKind: grsaiProtoVideoWan,
			want: map[string]any{
				"model": "wan-3.0", "prompt": "清晨的渔港", "duration": 10,
				"resolution": "720p", "aspectRatio": "16:9", "replyType": "async",
			},
			forbid: []string{"seconds", "aspect_ratio", "input_reference"},
		},
		{
			name: "wan-3.0 首尾帧", modelID: "wan-3.0",
			// 平台入口把 first_frame / last_frame 折进了 input_reference 并删了顶层键。
			// 首尾帧与参考图 / 参考音频互斥，所以这一条里没有 images / audios。
			body: `{"model":"wan-3.0","prompt":"从清晨过渡到正午","seconds":6,"resolution":"480p",
			        "input_reference":[
			          {"type":"first_frame","image_url":"https://cdn.example.com/a.png"},
			          {"type":"last_frame","image_url":"https://cdn.example.com/b.png"}]}`,
			seconds: 6, wantSubKind: grsaiProtoVideoWan,
			want: map[string]any{
				"model": "wan-3.0", "duration": 6, "resolution": "480p",
				"firstFrame": "https://cdn.example.com/a.png",
				"lastFrame":  "https://cdn.example.com/b.png",
			},
			forbid: []string{"images", "audios", "videos", "input_reference", "first_frame", "last_frame"},
		},
		{
			name: "wan-3.0 多图 + 配音", modelID: "wan-3.0",
			body: `{"model":"wan-3.0","prompt":"让主角按参考图走过码头","seconds":8,"resolution":"720p",
			        "input_reference":[
			          {"type":"image","image_url":"https://cdn.example.com/hero.png"},
			          {"type":"image","image_url":"https://cdn.example.com/boat.png"},
			          {"type":"audio","audio_url":"https://cdn.example.com/bgm.mp3"}]}`,
			seconds: 8, wantSubKind: grsaiProtoVideoWan,
			want: map[string]any{
				"images": []any{"https://cdn.example.com/hero.png", "https://cdn.example.com/boat.png"},
				"audios": []any{"https://cdn.example.com/bgm.mp3"},
			},
			forbid: []string{"firstFrame", "lastFrame", "input_reference"},
		},
		{
			name: "wan-3.0 参考视频", modelID: "wan-3.0",
			body: `{"model":"wan-3.0","prompt":"沿用运镜","seconds":5,"resolution":"1080p","seed":1234567890123,
			        "input_reference":[
			          {"type":"image","image_url":"https://cdn.example.com/ref.png"},
			          {"type":"video","video_url":"https://cdn.example.com/ref.mp4"}]}`,
			seconds: 5, wantSubKind: grsaiProtoVideoWan,
			want: map[string]any{
				"images": []any{"https://cdn.example.com/ref.png"},
				// wan 的 videos[] 元素**只有** url：多给键会被上游当未知字段拒绝。
				"videos": []any{map[string]any{"url": "https://cdn.example.com/ref.mp4"}},
				// 大整数种子必须原样下发，不能被 float64 改写。
				"seed": float64(1234567890123),
			},
		},
		{
			name: "happywan adaptive + generate_audio", modelID: "happywan",
			body: `{"model":"happywan","prompt":"雨夜街头","seconds":45,"resolution":"1080p","aspect_ratio":"adaptive",
			        "generate_audio":false,"referenceTaskType":"auto","seed":1234567890123,
			        "input_reference":[{"type":"image","image_url":"https://cdn.example.com/a.png"}]}`,
			seconds: 45, wantSubKind: grsaiProtoVideoWan,
			want: map[string]any{
				"model": "happywan", "duration": 45, "resolution": "1080p",
				"aspectRatio": "adaptive", "audio": false, "referenceTaskType": "auto",
				"images": []any{"https://cdn.example.com/a.png"},
				"seed":   float64(1234567890123),
			},
			// generate_audio 必须翻译成上游 audio，不能再以平台键原样透传。
			forbid: []string{"generate_audio", "aspect_ratio", "input_reference"},
		},

		// ── 视频：agnes-video-2.5 ──
		{
			name: "agnes 文生视频 2k", modelID: "agnes-video-2.5",
			body:    `{"model":"agnes-video-2.5","prompt":"雨夜的旧码头","seconds":8,"resolution":"2k","aspect_ratio":"9:16"}`,
			seconds: 8, wantSubKind: grsaiProtoVideoAgnes,
			want: map[string]any{
				"model": "agnes-video-2.5", "duration": 8, "resolution": "2k", "aspectRatio": "9:16",
			},
		},
		{
			name: "agnes 参考视频 must-have-audio", modelID: "agnes-video-2.5",
			body: `{"model":"agnes-video-2.5","prompt":"沿用节奏","seconds":6,"resolution":"720p",
			        "requireAudio":"true",
			        "input_reference":[{"type":"video","video_url":"https://cdn.example.com/ref.mp4"}]}`,
			seconds: 6, wantSubKind: grsaiProtoVideoAgnes,
			want: map[string]any{
				// requireAudio 是**必填字符串**，不是布尔：写 true 会被判参数错。
				"videos": []any{map[string]any{
					"url": "https://cdn.example.com/ref.mp4", "requireAudio": "true",
				}},
			},
			forbid: []string{"requireAudio_x", "input_reference"},
		},

		// ── 视频：minimax-h3 ──
		{
			name: "minimax 默认 720p→768p、竖屏", modelID: "minimax-h3",
			body: `{"model":"minimax-h3","prompt":"渔港","seconds":10,"resolution":"720p","aspect_ratio":"9:16",
			        "input_reference":[
			          {"type":"first_frame","image_url":"https://cdn.example.com/s.png"},
			          {"type":"last_frame","image_url":"https://cdn.example.com/e.png"}]}`,
			seconds: 10, wantSubKind: grsaiProtoVideoMinimax,
			want: map[string]any{
				"model": "minimax-h3", "duration": 10,
				// 平台档 720p，上游只认 768p：没有这层映射就是「同一档位在这里 400」。
				"resolution": "768p",
				// 画幅只有朝向词：9:16 → portrait。
				"aspectRatio": "portrait",
				"firstFrame":  "https://cdn.example.com/s.png",
				"lastFrame":   "https://cdn.example.com/e.png",
			},
			forbid: []string{"videos", "aspect_ratio"},
		},
		{
			name: "minimax 21:9→landscape", modelID: "minimax-h3",
			body:    `{"model":"minimax-h3","prompt":"宽银幕","seconds":5,"resolution":"1080p","aspect_ratio":"21:9"}`,
			seconds: 5, wantSubKind: grsaiProtoVideoMinimax,
			want: map[string]any{
				"resolution": "1080p", "aspectRatio": "landscape",
			},
		},

		// ── 图像：六个 gpt-image 型号 ──
		{
			name: "gpt-image-2.5 1K 16:9", endpoint: "images/generations", modelID: "gpt-image-2.5",
			body:        `{"model":"gpt-image-2.5","prompt":"一只边牧在直播","size":"1K","aspect_ratio":"16:9","n":1}`,
			wantSubKind: grsaiProtoImage,
			want: map[string]any{
				// 档位 + 画幅 → 像素（与对外文档那张表同源）。
				"model": "gpt-image-2.5", "aspectRatio": "1280x720", "replyType": "async",
			},
			// n 不下发：标准客户端默认带 n=1，透传给不认该键的上游会让全部出图 400。
			forbid: []string{"n", "size", "aspect_ratio", "image_size", "response_format"},
		},
		{
			name: "gpt-image-2.5-flare 2K 方图", endpoint: "images/generations", modelID: "gpt-image-2.5-flare",
			body:        `{"model":"gpt-image-2.5-flare","prompt":"方图","size":"2K"}`,
			wantSubKind: grsaiProtoImage,
			want: map[string]any{
				"aspectRatio": "2048x2048",
			},
		},
		{
			name: "gpt-image-2.5-sunburst 4K 方图", endpoint: "images/generations", modelID: "gpt-image-2.5-sunburst",
			body:        `{"model":"gpt-image-2.5-sunburst","prompt":"4K 方图","size":"4K","background":"transparent"}`,
			wantSubKind: grsaiProtoImage,
			want: map[string]any{
				"aspectRatio": "2880x2880",
				// 原生业务键原样透传（收不收由上游回答）。
				"background": "transparent",
			},
		},
		{
			name: "gpt-image-2.6 1K 缺省方图", endpoint: "images/generations", modelID: "gpt-image-2.6",
			body:        `{"model":"gpt-image-2.6","prompt":"默认方图","size":"1K","outputFormat":"png"}`,
			wantSubKind: grsaiProtoImage,
			want: map[string]any{
				"aspectRatio":  "1024x1024",
				"outputFormat": "png",
			},
		},
		{
			name: "gpt-image-2.6-flare 2K 竖图", endpoint: "images/generations", modelID: "gpt-image-2.6-flare",
			body:        `{"model":"gpt-image-2.6-flare","prompt":"竖图","size":"2K","aspect_ratio":"9:16"}`,
			wantSubKind: grsaiProtoImage,
			want: map[string]any{
				"aspectRatio": "1152x2048",
			},
		},
		{
			name: "gpt-image-2.6-sunburst 4K 21:9", endpoint: "images/generations", modelID: "gpt-image-2.6-sunburst",
			body:        `{"model":"gpt-image-2.6-sunburst","prompt":"超宽","size":"4K","aspect_ratio":"21:9"}`,
			wantSubKind: grsaiProtoImage,
			want: map[string]any{
				"aspectRatio": "3840x1648",
			},
		},
		{
			name: "nano-banana-3 2K 16:9 带参考图", endpoint: "images/generations", modelID: "nano-banana-3",
			body: `{"model":"nano-banana-3","prompt":"海报","size":"2K","aspect_ratio":"16:9",
			        "image":"https://cdn.example.com/ref.png","n":1}`,
			wantSubKind: grsaiProtoImageNano,
			want: map[string]any{
				"model": "nano-banana-3", "imageSize": "2K", "aspectRatio": "16:9",
				"images": []any{"https://cdn.example.com/ref.png"}, "replyType": "async",
			},
			forbid: []string{"n", "size", "image_size", "aspect_ratio", "image", "response_format"},
		},
		{
			name: "nano-banana-3 4K 1:8", endpoint: "images/generations", modelID: "nano-banana-3",
			body:        `{"model":"nano-banana-3","prompt":"竖长图","size":"4K","aspect_ratio":"1:8"}`,
			wantSubKind: grsaiProtoImageNano,
			want: map[string]any{
				"imageSize": "4K", "aspectRatio": "1:8",
			},
		},
		{
			name: "nano-banana-3 像素写法原样透传", endpoint: "images/generations", modelID: "nano-banana-3",
			body:        `{"model":"nano-banana-3","prompt":"像素","size":"2048x1152"}`,
			wantSubKind: grsaiProtoImageNano,
			want: map[string]any{
				"imageSize": "2048x1152", "aspectRatio": "16:9",
			},
		},
		{
			name: "nano-banana-3 显式 auto 画幅", endpoint: "images/generations", modelID: "nano-banana-3",
			body:        `{"model":"nano-banana-3","prompt":"自适应","aspect_ratio":"auto"}`,
			wantSubKind: grsaiProtoImageNano,
			want: map[string]any{
				"aspectRatio": "auto",
			},
			forbid: []string{"imageSize"},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, rec := startGrsai(t, func(w http.ResponseWriter, _ *http.Request) {
				grsaiJSON(w, 200, grsaiSubmitOK)
			})
			endpoint := c.endpoint
			if endpoint == "" {
				endpoint = "video/generations"
			}
			id, req, err := submitGrsaiAt(t, grsaiCfg(srv.URL, nil), c.modelID, c.body,
				c.seconds, c.omit, endpoint)
			if err != nil {
				t.Fatalf("提交应成功：%v", err)
			}
			if id != "14-5f3cf761-a4bb-486a-8016-77f490998f80" {
				t.Fatalf("任务号解析错误：%q", id)
			}
			// ① 请求行与鉴权
			if rec.method != http.MethodPost || rec.path != grsaiSubmitPath {
				t.Fatalf("提交应打 POST %s，实际 %s %s", grsaiSubmitPath, rec.method, rec.path)
			}
			if rec.auth != "Bearer sk-test" {
				t.Fatalf("鉴权头应为 Bearer + 密钥，实际 %q", rec.auth)
			}
			if !strings.HasPrefix(rec.ct, "application/json") {
				t.Fatalf("提交必须带 JSON Content-Type，实际 %q", rec.ct)
			}
			// ② 子协议回写（轮询与日志归因都靠它）
			if req.SubKind != c.wantSubKind {
				t.Fatalf("SubKind 应为 %q，实际 %q", c.wantSubKind, req.SubKind)
			}
			// ③ 逐字段比对
			for k, want := range c.want {
				grsaiWantField(t, rec.body, k, want)
			}
			grsaiWantAbsent(t, rec.body, c.forbid...)
			// ④ 所有模型都必须显式要求异步轮询：json 是阻塞到出结果（单张实测 540s）。
			if c.want["replyType"] == nil {
				grsaiWantField(t, rec.body, "replyType", "async")
			}
		})
	}
}

// TestGrsaiImageRefAndMask 守住图像的素材与蒙版映射（入站两种写法归一，出站按上游字段名 mask）。
func TestGrsaiImageRefAndMask(t *testing.T) {
	srv, rec := startGrsai(t, func(w http.ResponseWriter, _ *http.Request) {
		grsaiJSON(w, 200, grsaiSubmitOK)
	})
	body := `{"model":"gpt-image-2.6","prompt":"改图","size":"1K",
	          "image":"https://cdn.example.com/ref.png",
	          "mask":"https://cdn.example.com/mask.png",
	          "quality":"high"}`
	if _, _, err := submitGrsaiAtMaskField(t, grsaiCfg(srv.URL, nil), "gpt-image-2.6", body,
		0, false, "video/generations", "mask"); err != nil {
		t.Fatalf("提交应成功：%v", err)
	}
	grsaiWantField(t, rec.body, "images", []any{"https://cdn.example.com/ref.png"})
	// 模型配置 maskField=mask：入站 mask/mask_url 归一抽取后，按配置字段 mask 出站。
	grsaiWantField(t, rec.body, "mask", "https://cdn.example.com/mask.png")
	grsaiWantAbsent(t, rec.body, "mask_url", "image")
	grsaiWantField(t, rec.body, "quality", "high")
}

// ---------------------------------------------------------------- 参数错：零出站

// TestGrsaiRejectsBadParamsBeforeEgress 守住「参数错必须在本地返回、一次都不出站」。
//
// 出站了才报错的代价：多一次上游 400、拉低渠道健康度，而且用户拿到的是上游原话
// （「unsupported aspect ratio」），看不出该改哪个字段。
func TestGrsaiRejectsBadParamsBeforeEgress(t *testing.T) {
	cases := []struct {
		name  string
		model string
		body  string
		sec   int64
		omit  bool
		want  string
	}{
		{
			name: "content[] 原生报文", model: "wan-3.0",
			body: `{"model":"wan-3.0","prompt":"x","seconds":5,"resolution":"480p","content":[{"type":"text","text":"x"}]}`,
			sec:  5, want: "content",
		},
		{
			name: "首尾帧与参考图互斥", model: "wan-3.0",
			body: `{"model":"wan-3.0","prompt":"x","seconds":5,"resolution":"480p","input_reference":[
			        {"type":"first_frame","image_url":"https://cdn.example.com/a.png"},
			        {"type":"image","image_url":"https://cdn.example.com/b.png"}]}`,
			sec: 5, want: "互斥",
		},
		{
			name: "首尾帧与参考音频互斥", model: "agnes-video-2.5",
			body: `{"model":"agnes-video-2.5","prompt":"x","seconds":5,"resolution":"720p","input_reference":[
			        {"type":"last_frame","image_url":"https://cdn.example.com/a.png"},
			        {"type":"audio","audio_url":"https://cdn.example.com/a.mp3"}]}`,
			sec: 5, want: "互斥",
		},
		{
			name: "minimax 首尾帧不成对", model: "minimax-h3",
			body: `{"model":"minimax-h3","prompt":"x","seconds":5,"resolution":"480p","input_reference":[
			        {"type":"first_frame","image_url":"https://cdn.example.com/a.png"}]}`,
			sec: 5, want: "成对",
		},
		{
			name: "minimax 无参考视频", model: "minimax-h3",
			body: `{"model":"minimax-h3","prompt":"x","seconds":5,"resolution":"480p","input_reference":[
			        {"type":"video","video_url":"https://cdn.example.com/a.mp4"}]}`,
			sec: 5, want: "不支持参考视频",
		},
		{
			name: "minimax 方形画幅", model: "minimax-h3",
			body: `{"model":"minimax-h3","prompt":"x","seconds":5,"resolution":"480p","aspect_ratio":"1:1"}`,
			sec:  5, want: "方形",
		},
		{
			name: "minimax 缺清晰度", model: "minimax-h3",
			body: `{"model":"minimax-h3","prompt":"x","seconds":5}`, sec: 5, want: "resolution",
		},
		{
			name: "wan 缺时长（平台要求自动时长）", model: "wan-3.0",
			body: `{"model":"wan-3.0","prompt":"x","resolution":"480p"}`, omit: true, want: "seconds",
		},
		{
			name: "wan 不支持 2k 档", model: "wan-3.0",
			body: `{"model":"wan-3.0","prompt":"x","seconds":5,"resolution":"2k"}`, sec: 5, want: "可用",
		},
		{
			name: "agnes 不支持 adaptive", model: "agnes-video-2.5",
			body: `{"model":"agnes-video-2.5","prompt":"x","seconds":5,"resolution":"720p","aspect_ratio":"adaptive"}`,
			sec:  5, want: "adaptive",
		},
		{
			name: "generate_audio 只对 wan-video 有效", model: "agnes-video-2.5",
			body: `{"model":"agnes-video-2.5","prompt":"x","seconds":5,"resolution":"720p","generate_audio":false}`,
			sec:  5, want: "generate_audio",
		},
		{
			name: "generate_audio 非布尔值", model: "happywan",
			body: `{"model":"happywan","prompt":"x","seconds":5,"resolution":"480p","generate_audio":"yes"}`,
			sec:  5, want: "generate_audio",
		},
		{
			name: "nano-banana-3 不支持蒙版", model: "nano-banana-3",
			body: `{"model":"nano-banana-3","prompt":"x","mask_url":"https://cdn.example.com/m.png"}`,
			want: "蒙版",
		},
		{
			name: "视频里直写 images", model: "wan-3.0",
			body: `{"model":"wan-3.0","prompt":"x","seconds":5,"resolution":"480p","images":["https://cdn.example.com/a.png"]}`,
			sec:  5, want: "image",
		},
		{
			name: "参考图 data: 内联", model: "agnes-video-2.5",
			body: `{"model":"agnes-video-2.5","prompt":"x","seconds":5,"resolution":"720p","input_reference":[
			        {"type":"image","image_url":"data:image/png;base64,AAAA"}]}`,
			sec: 5, want: "data:",
		},
		{
			name: "agnes 没有参考视频却写 requireAudio", model: "agnes-video-2.5",
			body: `{"model":"agnes-video-2.5","prompt":"x","seconds":5,"resolution":"720p","requireAudio":"true"}`,
			sec:  5, want: "requireAudio",
		},
		{
			name: "agnes requireAudio 不是布尔字符串", model: "agnes-video-2.5",
			body: `{"model":"agnes-video-2.5","prompt":"x","seconds":5,"resolution":"720p","requireAudio":"yes",
			        "input_reference":[{"type":"video","video_url":"https://cdn.example.com/a.mp4"}]}`,
			sec: 5, want: "requireAudio",
		},
		{
			name: "wan 上写 requireAudio（只对 agnes 有效）", model: "wan-3.0",
			body: `{"model":"wan-3.0","prompt":"x","seconds":5,"resolution":"480p","requireAudio":"true",
			        "input_reference":[{"type":"video","video_url":"https://cdn.example.com/a.mp4"}]}`,
			sec: 5, want: "agnes-video-2.5",
		},
		{
			name: "缺 prompt", model: "gpt-image-2.6", body: `{"model":"gpt-image-2.6","size":"1K"}`, want: "prompt",
		},
		{
			name: "图像 image 是相对路径", model: "gpt-image-2.6",
			body: `{"model":"gpt-image-2.6","prompt":"x","image":"/f/a.png"}`, want: "公网直链",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, rec := startGrsai(t, func(w http.ResponseWriter, _ *http.Request) {
				grsaiJSON(w, 200, grsaiSubmitOK)
			})
			_, _, err := submitGrsai(t, grsaiCfg(srv.URL, nil), c.model, c.body, c.sec, c.omit)
			wantGrsaiCaller(t, err, c.want)
			// **零出站**：参数错在本地拦下，一次都不该打上游。
			if n := rec.hits.Load(); n != 0 {
				t.Fatalf("参数错必须零出站，实际请求了 %d 次", n)
			}
		})
	}
}

// TestGrsaiUnknownModelNeedsOverride 守住「不认识的模型要给出可粘贴的配置片段」。
func TestGrsaiUnknownModelNeedsOverride(t *testing.T) {
	_, _, err := submitGrsai(t, grsaiCfg("http://127.0.0.1:1", nil), "sora-9",
		`{"model":"sora-9","prompt":"x","seconds":5,"resolution":"480p"}`, 5, false)
	var ce *relay.ConfigError
	if !errors.As(err, &ce) {
		t.Fatalf("应为配置错误（运营侧问题，不该记渠道健康），实际 %T：%v", err, err)
	}
	if !strings.Contains(ce.Msg, "model_overrides") {
		t.Fatalf("文案应指引写 model_overrides，实际 %q", ce.Msg)
	}
}

// TestGrsaiFamilyInference 守住「厂商升级型号零配置可用」。
func TestGrsaiFamilyInference(t *testing.T) {
	for _, c := range []struct{ id, protocol string }{
		{"wan-3.1", grsaiProtoVideoWan},
		{"happywan", grsaiProtoVideoWan},
		{"happywan-2", grsaiProtoVideoWan},
		{"agnes-video-3", grsaiProtoVideoAgnes},
		{"minimax-h4", grsaiProtoVideoMinimax},
		{"gpt-image-2.7", grsaiProtoImage},
		{"gpt-image-2.7-sunburst", grsaiProtoImage},
		{"nano-banana-3", grsaiProtoImageNano},
		{"nano-banana-pro", grsaiProtoImageNano},
		{"nano-banana-2-4k-cl", grsaiProtoImageNano},
	} {
		p, id, err := grsaiResolveProfile(mustGrsaiOptions(t, nil), c.id, "")
		if err != nil {
			t.Fatalf("%s 应按族前缀推断成功：%v", c.id, err)
		}
		if id != c.id || p.Protocol != c.protocol {
			t.Fatalf("%s 推断为 %s/%s，期望 %s", c.id, id, p.Protocol, c.protocol)
		}
	}
	// 边界：`swan-2` 不是通义万相（子串匹配会误伤）。
	if _, _, err := grsaiResolveProfile(mustGrsaiOptions(t, nil), "swan-2", ""); err == nil {
		t.Fatal("swan-2 不该被当成 wan 族：前缀必须有边界")
	}
}

func mustGrsaiOptions(t *testing.T, raw []byte) *grsaiOptions {
	t.Helper()
	o, err := parseGrsaiOptions(raw)
	if err != nil {
		t.Fatalf("配置解析失败：%v", err)
	}
	return o
}

// ---------------------------------------------------------------- 轮询

// TestGrsaiPollStatuses 守住状态归一与产物顺序。
func TestGrsaiPollStatuses(t *testing.T) {
	cases := []struct {
		name     string
		reply    string
		status   string
		wantURL  []string
		wantErr  string
		matched  bool
		progress int
	}{
		{
			name:   "running",
			reply:  `{"id":"t-1","status":"running","results":[],"progress":40}`,
			status: "running", matched: true, progress: 40,
		},
		{
			name: "succeeded 多产物",
			reply: `{"id":"t-1","status":"succeeded","progress":100,
			         "results":[{"url":"https://cdn.example.com/a.png"},{"url":"https://cdn.example.com/b.png"}],
			         "usage":{"duration":8,"resolution":"720p","input_video_duration":3,"input_image_count":2,"credits":62400}}`,
			status: "succeeded", matched: true, progress: 100,
			wantURL: []string{"https://cdn.example.com/a.png", "https://cdn.example.com/b.png"},
		},
		{
			name:   "failed 带上游原因",
			reply:  `{"id":"t-1","status":"failed","error":"generate failed"}`,
			status: "failed", matched: true, wantErr: "generate failed",
		},
		{
			name:   "violation 是终态且带审核归因",
			reply:  `{"id":"t-1","status":"violation","error":"content policy"}`,
			status: "failed", matched: true, wantErr: "内容审核未通过（violation）：content policy",
		},
		{
			name:   "未知状态按运行中但保留原文",
			reply:  `{"id":"t-1","status":"queued_v2"}`,
			status: "running", matched: false,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, rec := startGrsai(t, func(w http.ResponseWriter, _ *http.Request) {
				grsaiJSON(w, 200, c.reply)
			})
			st, err := (Grsai{}).PollTaskDetailed(context.Background(), grsaiCfg(srv.URL, nil),
				&relay.TaskPollRequest{UpstreamTaskID: "14-abc", SubKind: grsaiProtoImage})
			if err != nil {
				t.Fatalf("轮询应成功：%v", err)
			}
			// 任务号必须是**查询参数**：拼成路径段会 404，然后被当成「上游已不认这个任务号」。
			if rec.path != grsaiResultPath {
				t.Fatalf("查询路径应为 %s，实际 %s", grsaiResultPath, rec.path)
			}
			if got := rec.query.Get("id"); got != "14-abc" {
				t.Fatalf("任务号应放在 ?id= 上，实际 %q（query=%v）", got, rec.query)
			}
			if st.Status != c.status {
				t.Fatalf("状态应为 %q，实际 %q", c.status, st.Status)
			}
			if st.StatusMatched != c.matched {
				t.Fatalf("StatusMatched 应为 %v，实际 %v（RawStatus=%q）", c.matched, st.StatusMatched, st.RawStatus)
			}
			if !c.matched && st.RawStatus != "queued_v2" {
				t.Fatalf("未识别状态必须保留原文，实际 %q", st.RawStatus)
			}
			if len(c.wantURL) > 0 && !reflect.DeepEqual(st.ResultURLs, c.wantURL) {
				t.Fatalf("产物顺序/内容不对：%#v", st.ResultURLs)
			}
			if c.wantErr != "" && st.Error != c.wantErr {
				t.Fatalf("失败原因应为 %q，实际 %q", c.wantErr, st.Error)
			}
			if c.progress != 0 && st.Progress != c.progress {
				t.Fatalf("进度应为 %d，实际 %d", c.progress, st.Progress)
			}
		})
	}
}

// TestGrsaiPollUsageIsCaptured 守住「上游自报用量要落成计费输入 + 原文留证」。
func TestGrsaiPollUsageIsCaptured(t *testing.T) {
	srv, _ := startGrsai(t, func(w http.ResponseWriter, _ *http.Request) {
		grsaiJSON(w, 200, `{"id":"t-1","status":"succeeded","results":[{"url":"https://cdn.example.com/a.mp4"}],
		  "usage":{"duration":10,"resolution":"720p","input_video_duration":6,"input_image_count":1,"credits":62400}}`)
	})
	st, err := (Grsai{}).PollTaskDetailed(context.Background(), grsaiCfg(srv.URL, nil),
		&relay.TaskPollRequest{UpstreamTaskID: "14-abc"})
	if err != nil {
		t.Fatalf("轮询应成功：%v", err)
	}
	if st.Usage.OutputSeconds != 10 || st.Usage.InputSeconds != 6 || st.Usage.ImageCount != 1 {
		t.Fatalf("用量映射不对：%+v", st.Usage)
	}
	if len(st.Usage.Raw) == 0 {
		t.Fatal("usage 原文必须留证（对账时唯一能查的凭据）")
	}
}

// TestGrsaiPollRejectsBadTaskID 守住「任务号字符集」：它同时是注入防线与 URL 拼接前提。
func TestGrsaiPollRejectsBadTaskID(t *testing.T) {
	for _, id := range []string{"", "../etc/passwd", "a b", strings.Repeat("x", 200)} {
		_, err := (Grsai{}).PollTaskDetailed(context.Background(), grsaiCfg("http://127.0.0.1:1", nil),
			&relay.TaskPollRequest{UpstreamTaskID: id})
		if err == nil {
			t.Fatalf("任务号 %q 应被拒绝", id)
		}
	}
}

// ---------------------------------------------------------------- 错误分档

// TestGrsaiHTTPErrorClasses 守住「谁的问题记到谁头上」。
func TestGrsaiHTTPErrorClasses(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		check  func(t *testing.T, err error)
	}{
		{
			name: "400 是调用方参数错", status: 400, body: `{"id":"x","status":"failed","error":"bad ratio"}`,
			check: func(t *testing.T, err error) {
				if !errors.Is(err, relay.ErrCallerParam) {
					t.Fatalf("400 应归为调用方参数错，实际 %T：%v", err, err)
				}
				if !strings.Contains(err.Error(), "bad ratio") {
					t.Fatalf("应带上游原话，实际 %q", err.Error())
				}
			},
		},
		{
			name: "401 是渠道鉴权错", status: 401, body: `{"error":"invalid key"}`,
			check: func(t *testing.T, err error) {
				var he *relay.HTTPStatusError
				if !errors.As(err, &he) || he.Code != 401 {
					t.Fatalf("401 必须是 HTTPStatusError(401)（坏 key 才会被冷却），实际 %T：%v", err, err)
				}
			},
		},
		{
			name: "429 是上游限流", status: 429, body: `{"error":"rate limited"}`,
			check: func(t *testing.T, err error) {
				var he *relay.HTTPStatusError
				if !errors.As(err, &he) || he.Code != 429 {
					t.Fatalf("429 必须是 HTTPStatusError(429)，实际 %T：%v", err, err)
				}
			},
		},
		{
			name: "500 是上游故障", status: 500, body: `boom`,
			check: func(t *testing.T, err error) {
				var he *relay.HTTPStatusError
				if !errors.As(err, &he) || he.Code != 500 {
					t.Fatalf("5xx 必须是 HTTPStatusError，实际 %T：%v", err, err)
				}
			},
		},
		{
			name: "402 欠费记渠道", status: 402, body: `{"error":"insufficient balance"}`,
			check: func(t *testing.T, err error) {
				var he *relay.HTTPStatusError
				if errors.As(err, &he) {
					t.Fatal("402 刻意不用 HTTPStatusError：欠费要让渠道被熔断下线，而不是只冷却一枚 key")
				}
				if !strings.Contains(err.Error(), "余额不足") {
					t.Fatalf("文案应点名欠费，实际 %q", err.Error())
				}
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, _ := startGrsai(t, func(w http.ResponseWriter, _ *http.Request) {
				grsaiJSON(w, c.status, c.body)
			})
			_, _, err := submitGrsai(t, grsaiCfg(srv.URL, nil), "wan-3.0",
				`{"model":"wan-3.0","prompt":"x","seconds":5,"resolution":"480p"}`, 5, false)
			if err == nil {
				t.Fatal("应返回错误")
			}
			c.check(t, err)
		})
	}
}

// TestGrsaiSubmitWithoutTaskIDFails 守住「没有任务号就是提交失败」。
//
// 放过它会让平台落一条永远查不到的任务（轮询必然失败→超时退费），
// 而上游其实已经建单并按分钟计费。
func TestGrsaiSubmitWithoutTaskIDFails(t *testing.T) {
	srv, _ := startGrsai(t, func(w http.ResponseWriter, _ *http.Request) {
		grsaiJSON(w, 200, `{"status":"running"}`)
	})
	_, _, err := submitGrsai(t, grsaiCfg(srv.URL, nil), "wan-3.0",
		`{"model":"wan-3.0","prompt":"x","seconds":5,"resolution":"480p"}`, 5, false)
	if err == nil || !strings.Contains(err.Error(), "任务号") {
		t.Fatalf("缺任务号必须判提交失败，实际 %v", err)
	}
}

// ---------------------------------------------------------------- 探活

// TestGrsaiProbe 守住「路径与鉴权都对才算健康」。
func TestGrsaiProbe(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		wantOK bool
	}{
		{"401 鉴权失败", 401, `{"error":"invalid key"}`, false},
		{"404 且是信封（任务不存在 = 路径对）", 404, `{"id":"x","status":"failed","error":"not found"}`, true},
		{"404 但不是信封（Base URL 写错）", 404, `<html>404 Not Found</html>`, false},
		{"400 且是信封（参数不对 = 通了）", 400, `{"id":"","status":"failed","error":"bad id"}`, true},
		{"200 直接健康", 200, `{"id":"x","status":"failed"}`, true},
		{"500 上游故障", 500, `{"error":"boom"}`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, rec := startGrsai(t, func(w http.ResponseWriter, _ *http.Request) {
				grsaiJSON(w, c.status, c.body)
			})
			err := (Grsai{}).Test(context.Background(), grsaiCfg(srv.URL, nil))
			if c.wantOK && err != nil {
				t.Fatalf("应判健康：%v", err)
			}
			if !c.wantOK && err == nil {
				t.Fatal("应判不健康")
			}
			if rec.path != grsaiResultPath {
				t.Fatalf("探活应查 %s，实际 %s", grsaiResultPath, rec.path)
			}
			if rec.auth != "Bearer sk-test" {
				t.Fatalf("探活也要带鉴权（否则 401 永远测不出来），实际 %q", rec.auth)
			}
		})
	}
}

// ---------------------------------------------------------------- 渠道配置

// TestGrsaiOptionsValidation 守住配置的自洽性（保存期就能拦住运营误配）。
func TestGrsaiOptionsValidation(t *testing.T) {
	ok := []string{
		``,
		`{}`,
		`{"auth_prefix":"-","paths":{"submit":"/v1/api/generate"},"model_overrides":{"my-wan":{"protocol":"video.wan","upstream_model":"wan-3.0"}}}`,
		`{"resolution_map":{"video.minimax":{"720p":"768p","2k":""}}}`,
	}
	for _, raw := range ok {
		if _, err := parseGrsaiOptions([]byte(raw)); err != nil {
			t.Fatalf("合法配置被拒：%s → %v", raw, err)
		}
	}
	bad := []struct {
		raw  string
		want string
	}{
		{`{"path":{"submit":"/x"}}`, "未知字段"},
		{`{"model_overrides":{"m":{"protocol":"video.kling"}}}`, "协议"},
		{`{"model_overrides":{"wan-3.0":{"protocol":"image"}}}`, "不能改成"},
		{`{"paths":{"muse":"/x"}}`, "未知的路径键"},
		{`{"paths":{"submit":"v1/api/generate"}}`, "以 / 开头"},
		{`{"paths":{"result":"/v1/api/result?id="}}`, "查询串"},
		{`{"resolution_map":{"image":{"1K":"1K"}}}`, "视频子协议"},
		{`{"resolution_map":{"image.nano-banana":{"1K":"1K"}}}`, "视频子协议"},
		{`{"resolution_map":{"video.wan":{"8k":"8k"}}}`, "未知的平台档位"},
		{`{"resolution_map":{"video.wan":{"720p":"768P"}}}`, "上游字面量"},
	}
	for _, c := range bad {
		_, err := parseGrsaiOptions([]byte(c.raw))
		if err == nil {
			t.Fatalf("非法配置应被拒：%s", c.raw)
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s 的报错应含 %q，实际 %q", c.raw, c.want, err.Error())
		}
	}
}

// TestGrsaiPreflightModel 守住「保存绑定时就能看到能不能承接」。
func TestGrsaiPreflightModel(t *testing.T) {
	if p := (Grsai{}).PreflightModel("wan-3.0", nil); !p.OK || p.Family != grsaiProtoVideoWan {
		t.Fatalf("wan-3.0 应可承接：%+v", p)
	}
	if p := (Grsai{}).PreflightModel("gpt-image-2.6-flare", nil); !p.OK || p.Family != grsaiProtoImage {
		t.Fatalf("gpt-image-2.6-flare 应可承接：%+v", p)
	}
	if p := (Grsai{}).PreflightModel("happywan", nil); !p.OK || p.Family != grsaiProtoVideoWan {
		t.Fatalf("happywan 应可承接：%+v", p)
	}
	if p := (Grsai{}).PreflightModel("nano-banana-3", nil); !p.OK || p.Family != grsaiProtoImageNano {
		t.Fatalf("nano-banana-3 应可承接：%+v", p)
	}
	if p := (Grsai{}).PreflightModel("my-video", []byte(`{"model_overrides":{"my-video":{"protocol":"video.wan"}}}`)); !p.OK {
		t.Fatalf("未知模型配 model_overrides 应预检通过：%+v", p)
	}
	if p := (Grsai{}).PreflightModel("sora-9", nil); p.OK || p.Reason == "" {
		t.Fatalf("未知模型应给出原因：%+v", p)
	}
	if p := (Grsai{}).PreflightModel("wan-3.0", []byte(`{"bogus":1}`)); p.OK {
		t.Fatal("配置非法时预检必须失败（否则运营以为保存的就是生效的）")
	}
}

// ---------------------------------------------------------------- 同步图像桥

// TestGrsaiSyncImageBridge 守住「同步端点 → 提交 → 轮询 → OpenAI 响应」这条链路。
func TestGrsaiSyncImageBridge(t *testing.T) {
	var submit map[string]any
	var srvURL string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			buf, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			_ = json.Unmarshal(buf, &submit)
			grsaiJSON(w, 200, grsaiSubmitOK)
		case r.URL.Path == "/artifact.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("PNG-BYTES"))
		case r.URL.Path == grsaiResultPath:
			grsaiJSON(w, 200, `{"id":"14-abc","status":"succeeded","results":[{"url":"`+srvURL+`/artifact.png"}]}`)
		default:
			grsaiJSON(w, 404, `{"error":"not found"}`)
		}
	}))
	t.Cleanup(ts.Close)
	srvURL = ts.URL

	const refURL = "https://cdn.example.com/ref.png"
	const maskURL = "https://cdn.example.com/mask.png"
	body := `{"model":"gpt-image-2.6-flare","prompt":"改图","image":"` + refURL + `",
	          "mask_url":"` + maskURL + `","size":"2K","aspect_ratio":"16:9",
	          "response_format":"b64_json","outputFormat":"png","n":3}`

	// 模拟网关：按模型配置字段 mask 抽取蒙版并注入 RelayRequest。
	clean, extractedMask, xerr := relay.ExtractMask([]byte(body), "mask")
	if xerr != nil {
		t.Fatalf("蒙版抽取失败：%v", xerr)
	}
	resp, err := (Grsai{}).Forward(context.Background(), grsaiCfg(ts.URL, nil),
		&relay.RelayRequest{Model: "gpt-image-2.6-flare", ModelID: "gpt-image-2.6-flare",
			Body: clean, MaskURL: extractedMask, MaskField: "mask"},
		"/v1/images/generations")
	if err != nil {
		t.Fatalf("同步桥应成功：%v", err)
	}

	// ① 出站：素材 / 蒙版 / 尺寸都按平台口径翻译
	grsaiWantField(t, submit, "images", []any{refURL})
	grsaiWantField(t, submit, "mask", maskURL)
	grsaiWantField(t, submit, "aspectRatio", "2048x1152")
	grsaiWantField(t, submit, "outputFormat", "png")
	// ② 平台本地消费的键不下发（n 尤其危险：上游不认它）
	grsaiWantAbsent(t, submit, "n", "response_format", "size", "aspect_ratio", "mask_url", "image")

	// ③ 响应：OpenAI 形状 + b64（response_format 真生效）
	var out struct {
		Data []struct {
			B64 string `json:"b64_json"`
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		t.Fatalf("响应不是合法 JSON：%s", resp.Body)
	}
	if len(out.Data) != 1 || out.Data[0].B64 == "" || out.Data[0].URL != "" {
		t.Fatalf("b64_json 应返回 base64 而不是链接，实际 %s", resp.Body)
	}
	if resp.ContentType != "application/json" {
		t.Fatalf("Content-Type 应为 application/json，实际 %q", resp.ContentType)
	}
}

// TestGrsaiSyncImageEditsRequiresRef 守住「edits 没有参考图不能悄悄退化成文生图」。
func TestGrsaiSyncImageEditsRequiresRef(t *testing.T) {
	_, err := (Grsai{}).Forward(context.Background(), grsaiCfg("http://127.0.0.1:1", nil),
		&relay.RelayRequest{Model: "gpt-image-2.6", ModelID: "gpt-image-2.6",
			Body: []byte(`{"model":"gpt-image-2.6","prompt":"改图"}`)},
		"/v1/images/edits")
	wantGrsaiCaller(t, err, "参考图")
}

// TestGrsaiRefLimitsUseWidestModel 守住素材上限取最宽模型（happywan 50/10/10），
// 本地只拦必然超量，不按模型判能力。
func TestGrsaiRefLimitsUseWidestModel(t *testing.T) {
	makeRefs := func(typ, key string, n int) string {
		parts := make([]string, 0, n)
		for i := 0; i < n; i++ {
			parts = append(parts, fmt.Sprintf(`{"type":%q,%q:"https://cdn.example.com/%d.bin"}`, typ, key, i))
		}
		return "[" + strings.Join(parts, ",") + "]"
	}
	body := func(refs string) string {
		return fmt.Sprintf(`{"model":"happywan","prompt":"x","seconds":5,"resolution":"480p","input_reference":%s}`, refs)
	}
	cases := []struct {
		name string
		refs string
		ok   bool
		want string
	}{
		{"50 图通过", makeRefs("image", "image_url", 50), true, ""},
		{"51 图拒绝", makeRefs("image", "image_url", 51), false, "参考图最多 50"},
		{"10 音频通过", makeRefs("audio", "audio_url", 10), true, ""},
		{"11 音频拒绝", makeRefs("audio", "audio_url", 11), false, "参考音频最多 10"},
		{"10 视频通过", makeRefs("video", "video_url", 10), true, ""},
		{"11 视频拒绝", makeRefs("video", "video_url", 11), false, "参考视频最多 10"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, rec := startGrsai(t, func(w http.ResponseWriter, _ *http.Request) {
				grsaiJSON(w, 200, grsaiSubmitOK)
			})
			_, _, err := submitGrsai(t, grsaiCfg(srv.URL, nil), "happywan", body(c.refs), 5, false)
			if c.ok {
				if err != nil {
					t.Fatalf("应通过：%v", err)
				}
				return
			}
			wantGrsaiCaller(t, err, c.want)
			if n := rec.hits.Load(); n != 0 {
				t.Fatalf("超限必须零出站，实际请求 %d 次", n)
			}
		})
	}
}

// TestGrsaiNanoSyncImageBridge 守住 Nano Banana 的同步桥出站字段与 OpenAI 响应。
func TestGrsaiNanoSyncImageBridge(t *testing.T) {
	var submit map[string]any
	var srvURL string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			buf, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			_ = json.Unmarshal(buf, &submit)
			grsaiJSON(w, 200, grsaiSubmitOK)
		case r.URL.Path == "/artifact.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("PNG-BYTES"))
		case r.URL.Path == grsaiResultPath:
			grsaiJSON(w, 200, `{"id":"14-abc","status":"succeeded","results":[{"url":"`+srvURL+`/artifact.png"}]}`)
		default:
			grsaiJSON(w, 404, `{"error":"not found"}`)
		}
	}))
	t.Cleanup(ts.Close)
	srvURL = ts.URL

	body := `{"model":"nano-banana-3","prompt":"改图","image":"https://cdn.example.com/ref.png",
	          "size":"2K","aspect_ratio":"16:9","response_format":"b64_json","n":1}`
	resp, err := (Grsai{}).Forward(context.Background(), grsaiCfg(ts.URL, nil),
		&relay.RelayRequest{Model: "nano-banana-3", ModelID: "nano-banana-3", Body: []byte(body)},
		"/v1/images/generations")
	if err != nil {
		t.Fatalf("Nano 同步桥应成功：%v", err)
	}
	grsaiWantField(t, submit, "imageSize", "2K")
	grsaiWantField(t, submit, "aspectRatio", "16:9")
	grsaiWantField(t, submit, "images", []any{"https://cdn.example.com/ref.png"})
	grsaiWantField(t, submit, "replyType", "async")
	grsaiWantAbsent(t, submit, "n", "size", "aspect_ratio", "image_size", "image", "response_format")

	var out struct {
		Data []struct {
			B64 string `json:"b64_json"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil || len(out.Data) != 1 || out.Data[0].B64 == "" {
		t.Fatalf("应返回 b64_json：%s（err=%v）", resp.Body, err)
	}
}

// TestGrsaiSyncImageRejectsVideoModel 守住「视频模型不能走图像端点」。
func TestGrsaiSyncImageRejectsVideoModel(t *testing.T) {
	_, err := (Grsai{}).Forward(context.Background(), grsaiCfg("http://127.0.0.1:1", nil),
		&relay.RelayRequest{Model: "wan-3.0", ModelID: "wan-3.0",
			Body: []byte(`{"model":"wan-3.0","prompt":"x"}`)},
		"/v1/images/generations")
	wantGrsaiCaller(t, err, "不是图像模型")
}

// TestGrsaiSyncImageWaitBudget 守住等待上限与入口代理的关系。
func TestGrsaiSyncImageWaitBudget(t *testing.T) {
	const proxyReadTimeout = 960 * time.Second
	if grsaiSyncImageMaxWait >= proxyReadTimeout {
		t.Fatalf("等待上限 %v 必须小于入口代理的 %v：代理先断的话应用这边算出来也写不出去",
			grsaiSyncImageMaxWait, proxyReadTimeout)
	}
	if grsaiSyncImageDefaultWait < 600*time.Second {
		t.Fatalf("默认等待上限 %v 覆盖不了单张 540s 的实测耗时", grsaiSyncImageDefaultWait)
	}
	// 环境变量只夹上限：写成一天不能原样生效（会把连接与冻结额度占满）。
	t.Setenv("LD_GRSAI_SYNC_IMAGE_WAIT_SEC", "86400")
	if got := grsaiSyncImageWait(); got != grsaiSyncImageMaxWait {
		t.Fatalf("超出上限应夹到 %v，实际 %v", grsaiSyncImageMaxWait, got)
	}
	t.Setenv("LD_GRSAI_SYNC_IMAGE_WAIT_SEC", "0")
	if got := grsaiSyncImageWait(); got != grsaiSyncImageDefaultWait {
		t.Fatalf("非法值应回落默认，实际 %v", got)
	}
}

// TestGrsaiResolutionNormalization 守住分辨率归一的三种写法。
func TestGrsaiResolutionNormalization(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"720p", "720p"},
		{"768p", "720p"}, // 上游写法反吸附，否则映射表永远命不中
		{"1280x720", "720p"},
		{"1920×1080", "1080p"},
		{"3840x2160", "4k"},
		{"1080P", "1080p"},
	}
	for _, c := range cases {
		got, err := grsaiNormalizeTier(c.in)
		if err != nil {
			t.Fatalf("%s 应能归一：%v", c.in, err)
		}
		if got != c.want {
			t.Fatalf("%s 归一为 %q，期望 %q", c.in, got, c.want)
		}
	}
	for _, bad := range []string{"", "8k", "big"} {
		if _, err := grsaiNormalizeTier(bad); err == nil {
			t.Fatalf("%q 应被拒绝", bad)
		}
	}
}

// TestGrsaiResolutionMapOverride 守住 resolution_map 的渠道覆盖（改价改档不发版）。
func TestGrsaiResolutionMapOverride(t *testing.T) {
	srv, rec := startGrsai(t, func(w http.ResponseWriter, _ *http.Request) {
		grsaiJSON(w, 200, grsaiSubmitOK)
	})
	opts := []byte(`{"resolution_map":{"video.minimax":{"720p":"720p"}}}`)
	if _, _, err := submitGrsai(t, grsaiCfg(srv.URL, opts), "minimax-h3",
		`{"model":"minimax-h3","prompt":"x","seconds":5,"resolution":"720p"}`, 5, false); err != nil {
		t.Fatalf("提交应成功：%v", err)
	}
	grsaiWantField(t, rec.body, "resolution", "720p")
	// 另一个子协议不受影响：覆盖是按子协议分组的。
	if got := mustGrsaiOptions(t, opts).resolution[grsaiProtoVideoWan]["720p"]; got != "720p" {
		t.Fatalf("wan 的 720p 映射被误改：%q", got)
	}
}
