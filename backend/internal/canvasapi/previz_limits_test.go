package canvasapi

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// 本文件是 Go 侧入参校验与 TS zod 的**跨语言 golden 用例**。
//
// 真相源是 TS：`packages/shared/src/canvas/previz-agent.ts`（`previzAgentRunInputSchema`）
// 与 `packages/shared/src/canvas/previz-refs.ts`（`PREVIZ_REF_PATH_PATTERN`）。
// 下面每一组样本串在两侧必须得到**同一组结论**（通过 / 拒绝）；TS 侧改动后请同步本表，
// 否则两端会在同一个入参上给出不同答案，而症状是「桌面能跑、Web 被 400」这类难查的分叉。

const goldenSha256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestPrevizRefPathGolden(t *testing.T) {
	ok := []string{
		"assets/node-1/previz-refs/" + goldenSha256 + ".png",
		"assets/node.1_2/previz-refs/" + goldenSha256 + ".jpg",
		"assets/" + strings.Repeat("n", 128) + "/previz-refs/" + goldenSha256 + ".webp",
	}
	for _, value := range ok {
		if !previzRefPathRE.MatchString(value) {
			t.Fatalf("%q 应当通过", value)
		}
	}
	bad := []string{
		"",
		"previz-refs/" + goldenSha256 + ".png",
		"assets/node-1/" + goldenSha256 + ".png",
		"assets/node-1/previz-refs/" + strings.ToUpper(goldenSha256) + ".png",
		"assets/node-1/previz-refs/" + goldenSha256,
		"assets/node-1/previz-refs/" + goldenSha256 + ".png.bak",
		"assets/node-1/previz-refs/" + goldenSha256 + "." + strings.Repeat("p", 11),
		"assets/../node-1/previz-refs/" + goldenSha256 + ".png",
		"assets/node/1/previz-refs/" + goldenSha256 + ".png",
		"assets/" + strings.Repeat("n", 129) + "/previz-refs/" + goldenSha256 + ".png",
	}
	for _, value := range bad {
		if previzRefPathRE.MatchString(value) {
			t.Fatalf("%q 应当被拒绝", value)
		}
	}
}

func TestPrevizSha256Golden(t *testing.T) {
	if !previzSha256RE.MatchString(goldenSha256) {
		t.Fatal("64 位小写十六进制应当通过")
	}
	bad := []string{
		"",
		goldenSha256[:63],
		goldenSha256 + "0",
		strings.ToUpper(goldenSha256),
		strings.Repeat("g", 64),
	}
	for _, value := range bad {
		if previzSha256RE.MatchString(value) {
			t.Fatalf("%q 应当被拒绝", value)
		}
	}
}

func TestPrevizToolNameGolden(t *testing.T) {
	ok := []string{"a", "Tool_1", "createScene", "a" + strings.Repeat("b", 63)}
	for _, value := range ok {
		if !previzToolNameRE.MatchString(value) {
			t.Fatalf("%q 应当通过", value)
		}
	}
	bad := []string{
		"",
		"1tool",
		"_tool",
		"tool-name",
		"tool.name",
		"工具",
		"a" + strings.Repeat("b", 64),
	}
	for _, value := range bad {
		if previzToolNameRE.MatchString(value) {
			t.Fatalf("%q 应当被拒绝", value)
		}
	}
}

func TestPrevizImageURLGolden(t *testing.T) {
	ok := []string{
		"data:image/png;base64,AAAA",
		"data:image/jpeg;base64,AAAA==",
		"data:image/webp;base64," + strings.Repeat("A", 1000) + "=",
		"data:image/gif;base64,A+/=",
	}
	for _, value := range ok {
		if !previzImageURLRE.MatchString(value) {
			t.Fatalf("%q 应当通过", value)
		}
	}
	bad := []string{
		"",
		"data:image/svg+xml;base64,AAAA",
		"data:image/png;base64,",
		"data:image/png;base64,AA AA",
		"data:image/png,AAAA",
		"https://example.com/a.png",
		"data:image/png;base64,AAAA===",
	}
	for _, value := range bad {
		if previzImageURLRE.MatchString(value) {
			t.Fatalf("%q 应当被拒绝", value)
		}
	}
}

// 入参级 golden：字段范围、工具名唯一、引用路径/大小、dataUrl 与 ref 二选一。
func TestPrevizRunInputValidateGolden(t *testing.T) {
	tool := func(name string) previzTool {
		return previzTool{Name: name, Description: "创建场景", Parameters: json.RawMessage(`{"type":"object"}`)}
	}
	base := func() previzRunInput {
		return previzRunInput{
			NodeID: "node-1", ProviderID: "vendor-a", ModelID: "model-a",
			SystemPrompt: "系统提示", Prompt: "画一个太阳",
			Tools: []previzTool{tool("createScene")},
		}
	}
	with := func(mutate func(in *previzRunInput)) previzRunInput {
		in := base()
		mutate(&in)
		return in
	}
	refImage := func(bytes int64) previzImage {
		return previzImage{
			Name: "参考图",
			Ref: &previzRef{
				Path:     "assets/node-1/previz-refs/" + goldenSha256 + ".png",
				MimeType: "image/png",
				Bytes:    bytes,
				Sha256:   goldenSha256,
			},
		}
	}
	inlineImage := func(payloadChars int) previzImage {
		return previzImage{Name: "参考图", DataURL: "data:image/png;base64," + strings.Repeat("A", payloadChars)}
	}

	cases := []struct {
		name string
		in   previzRunInput
		want bool
	}{
		{name: "最小可用", in: base(), want: true},
		{name: "带引用图", in: with(func(in *previzRunInput) { in.Images = []previzImage{refImage(1024)} }), want: true},
		{name: "带内联图", in: with(func(in *previzRunInput) { in.Images = []previzImage{inlineImage(1024)} }), want: true},
		{name: "带思考档位", in: with(func(in *previzRunInput) { in.ThinkingLevel = "high" }), want: true},
		{name: "带宿主工具", in: with(func(in *previzRunInput) { in.HostTools = []string{"ffmpeg"} }), want: true},
		{name: "节点标识为空", in: with(func(in *previzRunInput) { in.NodeID = "  " }), want: false},
		{name: "节点标识过长", in: with(func(in *previzRunInput) { in.NodeID = strings.Repeat("n", 129) }), want: false},
		{name: "供应商为空", in: with(func(in *previzRunInput) { in.ProviderID = "" }), want: false},
		{name: "模型为空", in: with(func(in *previzRunInput) { in.ModelID = "" }), want: false},
		{name: "思考档位非法", in: with(func(in *previzRunInput) { in.ThinkingLevel = "ultra" }), want: false},
		{name: "系统提示词为空", in: with(func(in *previzRunInput) { in.SystemPrompt = "" }), want: false},
		{name: "提示词为空", in: with(func(in *previzRunInput) { in.Prompt = "" }), want: false},
		{name: "提示词过长", in: with(func(in *previzRunInput) { in.Prompt = strings.Repeat("字", 200_001) }), want: false},
		{name: "没有世界工具", in: with(func(in *previzRunInput) { in.Tools = nil }), want: false},
		{
			name: "世界工具超过 128",
			in: with(func(in *previzRunInput) {
				tools := make([]previzTool, 0, 129)
				for i := 0; i < 129; i++ {
					tools = append(tools, tool("tool"+strings.Repeat("x", i%5)+string(rune('a'+i%26))+string(rune('a'+i/26))))
				}
				in.Tools = tools
			}),
			want: false,
		},
		{name: "工具名重复", in: with(func(in *previzRunInput) { in.Tools = []previzTool{tool("a"), tool("a")} }), want: false},
		{
			name: "工具名非法",
			in:   with(func(in *previzRunInput) { in.Tools = []previzTool{tool("1bad")} }),
			want: false,
		},
		{
			name: "工具描述为空",
			in: with(func(in *previzRunInput) {
				in.Tools = []previzTool{{Name: "a", Description: "", Parameters: json.RawMessage(`{"type":"object"}`)}}
			}),
			want: false,
		},
		{
			name: "工具参数不是对象 schema",
			in: with(func(in *previzRunInput) {
				in.Tools = []previzTool{{Name: "a", Description: "d", Parameters: json.RawMessage(`{"type":"array"}`)}}
			}),
			want: false,
		},
		{
			name: "宿主工具超过 32",
			in: with(func(in *previzRunInput) {
				names := make([]string, 0, 33)
				for i := 0; i < 33; i++ {
					names = append(names, "host"+string(rune('a'+i%26))+string(rune('a'+i/26)))
				}
				in.HostTools = names
			}),
			want: false,
		},
		{
			name: "参考图超过 16 张",
			in: with(func(in *previzRunInput) {
				images := make([]previzImage, 0, 17)
				for i := 0; i < 17; i++ {
					images = append(images, refImage(1024))
				}
				in.Images = images
			}),
			want: false,
		},
		{
			name: "dataUrl 与 ref 同时提供",
			in: with(func(in *previzRunInput) {
				image := refImage(1024)
				image.DataURL = "data:image/png;base64,AAAA"
				in.Images = []previzImage{image}
			}),
			want: false,
		},
		{
			name: "dataUrl 与 ref 都没提供",
			in:   with(func(in *previzRunInput) { in.Images = []previzImage{{Name: "参考图"}} }),
			want: false,
		},
		{
			name: "内联图片格式非法",
			in: with(func(in *previzRunInput) {
				in.Images = []previzImage{{Name: "参考图", DataURL: "data:image/svg+xml;base64,AAAA"}}
			}),
			want: false,
		},
		{
			name: "内联图片合计超过 1 MiB",
			in:   with(func(in *previzRunInput) { in.Images = []previzImage{inlineImage(1_500_000)} }),
			want: false,
		},
		{
			name: "引用路径越界",
			in: with(func(in *previzRunInput) {
				image := refImage(1024)
				image.Ref.Path = "assets/../secret/previz-refs/" + goldenSha256 + ".png"
				in.Images = []previzImage{image}
			}),
			want: false,
		},
		{
			name: "引用哈希非法",
			in: with(func(in *previzRunInput) {
				image := refImage(1024)
				image.Ref.Sha256 = strings.ToUpper(goldenSha256)
				in.Images = []previzImage{image}
			}),
			want: false,
		},
		{
			name: "引用大小为 0",
			in:   with(func(in *previzRunInput) { in.Images = []previzImage{refImage(0)} }),
			want: false,
		},
		{
			name: "单张引用超过 8 MiB",
			in:   with(func(in *previzRunInput) { in.Images = []previzImage{refImage(8<<20 + 1)} }),
			want: false,
		},
		{
			name: "引用合计超过 64 MiB",
			in: with(func(in *previzRunInput) {
				images := make([]previzImage, 0, 9)
				for i := 0; i < 9; i++ {
					images = append(images, refImage(8<<20))
				}
				in.Images = images
			}),
			want: false,
		},
	}
	for _, tc := range cases {
		got := tc.in.validate() == ""
		if got != tc.want {
			t.Fatalf("%s：validate 通过=%v（%q），期望 %v", tc.name, got, tc.in.validate(), tc.want)
		}
	}
}

// 上限之间的不变式：任何一条被改坏都会让「领单后才失败」或「句柄先于桥失效」重新出现。
func TestPrevizLimitsInvariants(t *testing.T) {
	// 回调句柄必须晚于桥的 10 分钟超时失效。
	if previzLimits.CallMinTTL <= 10*time.Minute {
		t.Fatalf("CallMinTTL=%v 必须大于桥的 10 分钟超时", previzLimits.CallMinTTL)
	}
	// 领单前预检的阈值必须为正，且小于 worker 上下文上限。
	if previzLimits.ContextReserveBytes <= 0 || previzLimits.ContextReserveBytes >= agentContextMaxBytes {
		t.Fatalf("ContextReserveBytes=%d 与 agentContextMaxBytes=%d 不自洽",
			previzLimits.ContextReserveBytes, agentContextMaxBytes)
	}
}
