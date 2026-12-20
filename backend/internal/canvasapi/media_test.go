package canvasapi

import (
	"strings"
	"testing"

	"lingdong-api/internal/canvasmedia"
	"lingdong-api/internal/modelcontract"
)

// 视频请求构造必须与桌面 `runCloudVideoJob` 逐字一致：
// 首帧只在 `first_last_frame` 下发送，其余模式只发 `image`。
func TestVideoRequestOfModes(t *testing.T) {
	last := "assets/n/last.png"

	cases := []struct {
		name      string
		mode      string
		refs      []string
		lastFrame *string
		wantImage string
		wantFirst string
		wantLast  string
		wantRest  int
	}{
		{
			name: "text_only 无参考", mode: "text_only",
		},
		{
			name: "i2v 只发 image", mode: "image_to_video",
			refs: []string{"a.png"}, wantImage: "a.png",
		},
		{
			name: "首尾帧同时发 first/last", mode: "first_last_frame",
			refs: []string{"a.png"}, lastFrame: &last,
			wantImage: "a.png", wantFirst: "a.png", wantLast: last,
		},
		{
			name: "multi_ref 首张为 image 其余为 reference", mode: "multi_ref",
			refs:      []string{"a.png", "b.png", "c.png"},
			wantImage: "a.png", wantRest: 2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := videoRequestOf(canvasmedia.Draft{
				VideoMode: tc.mode, RawRefs: tc.refs, LastFrameRawRef: tc.lastFrame,
			})
			if got.Image != tc.wantImage {
				t.Fatalf("image=%q want %q", got.Image, tc.wantImage)
			}
			if got.FirstFrame != tc.wantFirst {
				t.Fatalf("firstFrame=%q want %q", got.FirstFrame, tc.wantFirst)
			}
			if got.LastFrame != tc.wantLast {
				t.Fatalf("lastFrame=%q want %q", got.LastFrame, tc.wantLast)
			}
			if len(got.ReferenceImages) != tc.wantRest {
				t.Fatalf("referenceImages=%d want %d", len(got.ReferenceImages), tc.wantRest)
			}
		})
	}
}

// 参考视频/音频必须带进请求，否则「参考生视频」会静默退化成纯文本。
func TestVideoRequestOfRefMedia(t *testing.T) {
	got := videoRequestOf(canvasmedia.Draft{
		VideoMode: "text_only",
		ReferenceVideoSources: []canvasmedia.Source{
			{URL: "https://cdn/v1.mp4"}, {URL: ""},
		},
		ReferenceAudioSources: []canvasmedia.Source{{URL: "https://cdn/a1.mp3"}},
	})
	if len(got.ReferenceVideos) != 1 || got.ReferenceVideos[0] != "https://cdn/v1.mp4" {
		t.Fatalf("referenceVideos=%v", got.ReferenceVideos)
	}
	if len(got.ReferenceAudios) != 1 {
		t.Fatalf("referenceAudios=%v", got.ReferenceAudios)
	}
}

// 未声明参数必须像桌面一样明确报错，不能静默丢弃。
func TestFilterCanvasOverridesRejectsUndeclared(t *testing.T) {
	element := &modelcontract.ModelElement{
		Model:  "m-1",
		Params: []modelcontract.ParamElement{{Key: "style"}, {Key: "lyrics"}},
	}
	in := canvasMediaInput{Other: map[string]any{"style": "pop", "unknown": 1}}
	err := filterCanvasOverrides(&in, element)
	if err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("未声明参数必须明确报错：%v", err)
	}
	in.Other = map[string]any{"style": "pop"}
	if err := filterCanvasOverrides(&in, element); err != nil {
		t.Fatalf("已声明参数应通过：%v", err)
	}
}

// TTS 参考音频必须进入草稿，否则 TTS 会静默退化成契约音色。
func TestBuildCanvasDraftCarriesReferenceAudio(t *testing.T) {
	draft, err := buildCanvasDraft(canvasMediaInput{
		MediaType: "audio", Prompt: "p",
		ReferenceAudio: &canvasmedia.Ref{Path: "https://cdn/voice.mp3"},
	})
	if err != nil {
		t.Fatalf("buildCanvasDraft: %v", err)
	}
	if draft.ReferenceAudioURL != "https://cdn/voice.mp3" {
		t.Fatalf("参考音频未进入草稿：%+v", draft)
	}
}

func TestIntToBool(t *testing.T) {
	zero, one := 0, 1
	if intToBool(nil) != nil {
		t.Fatal("nil 应保持 nil（未指定 ≠ false）")
	}
	if v := intToBool(&zero); v == nil || *v {
		t.Fatal("0 应转 false")
	}
	if v := intToBool(&one); v == nil || !*v {
		t.Fatal("1 应转 true")
	}
}

// 用错模型时必须给出「不支持」而不是契约缺参错误。
func TestCheckMediaCapability(t *testing.T) {
	img := &modelcontract.ModelElement{Capabilities: modelcontract.Capabilities{Image: &modelcontract.CapabilitiesImage{}}}
	vid := &modelcontract.ModelElement{
		Operations: []modelcontract.OperationElement{{Shape: modelcontract.VideoSubmit}},
	}
	tts := &modelcontract.ModelElement{Capabilities: modelcontract.Capabilities{TTS: &modelcontract.TTS{}}}

	if err := checkMediaCapability(img, "image"); err != nil {
		t.Fatalf("图片模型 + image 应通过: %v", err)
	}
	if err := checkMediaCapability(img, "video"); err == nil {
		t.Fatal("图片模型 + video 应报不支持")
	}
	if err := checkMediaCapability(vid, "video"); err != nil {
		t.Fatalf("视频模型 + video 应通过: %v", err)
	}
	if err := checkMediaCapability(tts, "audio"); err != nil {
		t.Fatalf("TTS 模型 + audio 应通过: %v", err)
	}
	if err := checkMediaCapability(img, "audio"); err == nil {
		t.Fatal("图片模型 + audio 应报不支持")
	}
}
