package canvasmedia

import (
	"testing"

	"lingdong-api/internal/canvasreq"
	"lingdong-api/internal/modelcontract"
)

func imageModel() modelcontract.ModelElement {
	return modelcontract.ModelElement{
		Model: "img-1",
		Capabilities: modelcontract.Capabilities{
			Image: &modelcontract.CapabilitiesImage{
				Pixels: map[string]map[string]string{
					"1K": {"16:9": "1536x864"},
				},
			},
		},
		Params: []modelcontract.ParamElement{{Key: "size"}, {Key: "prompt"}},
	}
}

func TestTTSValuesFormatKeyFollowsContract(t *testing.T) {
	formatModel := modelcontract.ModelElement{
		Model:  "tts-format",
		Params: []modelcontract.ParamElement{{Key: "input"}, {Key: "voice"}, {Key: "format"}, {Key: "speed"}},
	}
	values := TTSValues(formatModel, TTSRequest{Input: "hi", Voice: "v", Format: "wav"})
	if values["format"] != "wav" {
		t.Fatalf("format 应落位到 format 键: %+v", values)
	}
	if _, ok := values["response_format"]; ok {
		t.Fatalf("契约只声明 format 时不应写入 response_format: %+v", values)
	}

	responseFormatModel := modelcontract.ModelElement{
		Model:  "tts-response-format",
		Params: []modelcontract.ParamElement{{Key: "input"}, {Key: "voice"}, {Key: "response_format"}, {Key: "speed"}},
	}
	values = TTSValues(responseFormatModel, TTSRequest{Input: "hi", Voice: "v", ResponseFormat: "mp3"})
	if values["response_format"] != "mp3" {
		t.Fatalf("format 应落位到 response_format 键: %+v", values)
	}
	if _, ok := values["format"]; ok {
		t.Fatalf("契约只声明 response_format 时不应写入 format: %+v", values)
	}
}

func TestImageValuesTranslatesTierToPixels(t *testing.T) {
	values, err := ImageValues(imageModel(), ImageRequest{Prompt: "p", Size: "1K", AspectRatio: "16:9"})
	if err != nil {
		t.Fatalf("ImageValues: %v", err)
	}
	if values["size"] != "1536x864" || values["model"] != "img-1" {
		t.Fatalf("unexpected values: %+v", values)
	}
	if _, err := ImageValues(imageModel(), ImageRequest{Size: "1K"}); err == nil {
		t.Fatal("tier without aspect must fail")
	}
	if _, err := ImageValues(imageModel(), ImageRequest{Size: "1K", AspectRatio: "1:1"}); err == nil {
		t.Fatal("unsupported aspect must fail")
	}
	// 已是像素则原样返回。
	values, _ = ImageValues(imageModel(), ImageRequest{Size: "1024x1024"})
	if values["size"] != "1024x1024" {
		t.Fatalf("pixel size should pass through: %+v", values)
	}
}

func videoModelWithRefs() modelcontract.ModelElement {
	return modelcontract.ModelElement{
		Model: "v-1",
		Params: []modelcontract.ParamElement{
			{Key: "prompt"}, {Key: "seconds"},
			{Key: "image", Type: modelcontract.Array},
			{Key: "first_frame", Type: modelcontract.ParamTypeString},
			{Key: "last_frame", Type: modelcontract.ParamTypeString},
			{Key: "reference_images", Type: modelcontract.Array},
		},
	}
}

func TestResolveVideoWireByMode(t *testing.T) {
	model := videoModelWithRefs()

	// i2v 单图 → image，不落 first_frame。
	wire, err := ResolveVideoWire("image_to_video", VideoRequest{Image: "p"}, model.Params)
	if err != nil || len(wire.Images) != 1 || wire.Images[0] != "p" || wire.FirstFrame != "" {
		t.Fatalf("i2v wire wrong: %+v err=%v", wire, err)
	}
	// i2v 多图 → 明确拒绝。
	if _, err := ResolveVideoWire("image_to_video", VideoRequest{Image: "p", ReferenceImages: []string{"r"}}, model.Params); err == nil {
		t.Fatal("i2v 多图应拒绝")
	}
	// first_last → 首尾帧。
	wire, err = ResolveVideoWire("first_last_frame", VideoRequest{FirstFrame: "f", LastFrame: "l"}, model.Params)
	if err != nil || wire.FirstFrame != "f" || wire.LastFrame != "l" || len(wire.Images) > 0 {
		t.Fatalf("first_last wire wrong: %+v err=%v", wire, err)
	}
	// first_last 带参考图 → 拒绝。
	if _, err := ResolveVideoWire("first_last_frame", VideoRequest{FirstFrame: "f", LastFrame: "l", ReferenceImages: []string{"r"}}, model.Params); err == nil {
		t.Fatal("first_last 附带参考图应拒绝")
	}
	// multi_ref → 全部进 image。
	wire, err = ResolveVideoWire("multi_ref", VideoRequest{Image: "p", ReferenceImages: []string{"r"}}, model.Params)
	if err != nil || len(wire.Images) != 2 {
		t.Fatalf("multi wire wrong: %+v err=%v", wire, err)
	}
	// text_only → 空。
	wire, err = ResolveVideoWire("text_only", VideoRequest{Image: "p"}, model.Params)
	if err != nil || wire.Image != "" || len(wire.Images) > 0 {
		t.Fatalf("text wire wrong: %+v err=%v", wire, err)
	}
	// 契约无 image 时回退 reference_images。
	aliasOnly := []modelcontract.ParamElement{{Key: "reference_images", Type: modelcontract.Array}}
	wire, err = ResolveVideoWire("image_to_video", VideoRequest{Image: "p"}, aliasOnly)
	if err != nil || len(wire.ReferenceImages) != 1 {
		t.Fatalf("alias fallback wrong: %+v err=%v", wire, err)
	}
	// 两者都无 → 报错。
	if _, err := ResolveVideoWire("image_to_video", VideoRequest{Image: "p"}, nil); err == nil {
		t.Fatal("无参考图字段应报错")
	}
}

func TestVideoValuesProjectsWire(t *testing.T) {
	values, err := VideoValues(videoModelWithRefs(), VideoRequest{VideoMode: "image_to_video", Image: "p", Prompt: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := values["first_frame"]; ok {
		t.Fatalf("i2v 不应写 first_frame: %+v", values)
	}
	if _, ok := values["image"]; !ok {
		t.Fatalf("i2v 应写 image: %+v", values)
	}
}

// 可选值必须是解引用后的普通值：否则契约校验会把内存地址当取值。
func TestValuesDereferencePointers(t *testing.T) {
	seconds, speed, instrumental := 10, 1.25, true
	option := 10.0
	videoModel := modelcontract.ModelElement{
		Model: "v-1",
		Params: []modelcontract.ParamElement{{
			Key:     "seconds",
			Options: []modelcontract.OptionElement{{Value: &modelcontract.Value{Double: &option}}},
		}},
	}
	values, err := VideoValues(videoModel, VideoRequest{Seconds: &seconds})
	if err != nil {
		t.Fatalf("VideoValues: %v", err)
	}
	if got, ok := values["seconds"].(int); !ok || got != 10 {
		t.Fatalf("seconds 应解引用为 int，实际 %#v", values["seconds"])
	}
	if issues := canvasreq.Validate(videoModel, modelcontract.VideoSubmit, values); len(issues) > 0 {
		t.Fatalf("10 秒不应被校验拒绝：%+v", issues)
	}

	tts := TTSValues(modelcontract.ModelElement{Model: "tts-1"}, TTSRequest{Input: "hi", Speed: &speed})
	if got, ok := tts["speed"].(float64); !ok || got != 1.25 {
		t.Fatalf("speed 应解引用为 float64，实际 %#v", tts["speed"])
	}
	music := MusicValues(modelcontract.ModelElement{Model: "m-1"}, MusicRequest{Instrumental: &instrumental})
	if got, ok := music["instrumental"].(bool); !ok || !got {
		t.Fatalf("instrumental 应解引用为 bool，实际 %#v", music["instrumental"])
	}
}

// 参考音频只对声明 `reference_audio` 的模型下发，避免未声明键被静默丢弃并刷告警。
func TestTTSValuesGatesReferenceAudio(t *testing.T) {
	declared := modelcontract.ModelElement{Model: "tts-1", Params: []modelcontract.ParamElement{{Key: "reference_audio"}}}
	values := TTSValues(declared, TTSRequest{Input: "hi", ReferenceAudio: "https://cdn/a.mp3"})
	if values["reference_audio"] != "https://cdn/a.mp3" {
		t.Fatalf("声明后应下发参考音频：%+v", values)
	}
	undeclared := TTSValues(modelcontract.ModelElement{Model: "tts-2"}, TTSRequest{Input: "hi", ReferenceAudio: "https://cdn/a.mp3"})
	if _, ok := undeclared["reference_audio"]; ok {
		t.Fatalf("未声明时不应写入参考音频：%+v", undeclared)
	}
}

func TestImageValuesMaskFieldAndEditDefaults(t *testing.T) {
	model := modelcontract.ModelElement{
		Model: "img-mask",
		Capabilities: modelcontract.Capabilities{
			Image: &modelcontract.CapabilitiesImage{
				MaskField: "mask_image",
				Pixels:    map[string]map[string]string{"1K": {"1:1": "1024x1024"}},
			},
		},
		Params: []modelcontract.ParamElement{
			{Key: "prompt"}, {Key: "size", Default: "1024x1024"}, {Key: "aspect_ratio", Default: "1:1"},
		},
	}
	values, err := ImageValues(model, ImageRequest{
		Prompt: "改图", MaskURL: "https://cdn/mask.png", Images: []string{"https://cdn/ref.png"},
	})
	if err != nil {
		t.Fatalf("ImageValues: %v", err)
	}
	if values["mask_image"] != "https://cdn/mask.png" {
		t.Fatalf("应按模型配置 maskField 落位：%+v", values)
	}
	if _, ok := values["mask_url"]; ok {
		t.Fatalf("不得写入 mask_url 第二份键：%+v", values)
	}
	if _, ok := values["size"]; ok {
		t.Fatalf("编辑请求不应回填契约默认 size：%+v", values)
	}
	if _, ok := values["aspect_ratio"]; ok {
		t.Fatalf("编辑请求不应回填契约默认 aspect_ratio：%+v", values)
	}
}
func TestImageValuesDefaultMaskField(t *testing.T) {
	values, err := ImageValues(imageModel(), ImageRequest{Prompt: "改图", MaskURL: "https://cdn/mask.png"})
	if err != nil {
		t.Fatalf("ImageValues: %v", err)
	}
	if values["mask"] != "https://cdn/mask.png" {
		t.Fatalf("契约 maskField 留空应落位 mask：%+v", values)
	}
	if _, ok := values["mask_url"]; ok {
		t.Fatalf("不得写入 mask_url：%+v", values)
	}
}

func TestWithDefaultsOmitsUnsetValues(t *testing.T) {
	model := modelcontract.ModelElement{
		Model: "img-1",
		Capabilities: modelcontract.Capabilities{
			Image: &modelcontract.CapabilitiesImage{
				Pixels: map[string]map[string]string{"1K": {"16:9": "1536x864"}},
			},
		},
		Params: []modelcontract.ParamElement{
			{Key: "size"}, {Key: "prompt"}, {Key: "quality", Default: "auto"},
		},
	}
	values, err := ImageValues(model, ImageRequest{Prompt: "p", Size: "1K", AspectRatio: "16:9"})
	if err != nil {
		t.Fatalf("ImageValues: %v", err)
	}
	// 未设置的键不写入（对齐桌面 JS `undefined`），避免把空值下发给上游。
	for _, key := range []string{"background", "mask_url", "response_format", "image", "n"} {
		if _, ok := values[key]; ok {
			t.Fatalf("未设置的键不应写入：%s → %+v", key, values)
		}
	}
	if values["quality"] != "auto" {
		t.Fatalf("契约默认值应保留：%+v", values)
	}
	// 用户覆盖（paramOverrides）仍可覆盖默认值。
	values, err = ImageValues(model, ImageRequest{
		Prompt: "p", Size: "1K", AspectRatio: "16:9", Params: map[string]any{"quality": "high"},
	})
	if err != nil {
		t.Fatalf("ImageValues: %v", err)
	}
	if values["quality"] != "high" {
		t.Fatalf("paramOverrides 应覆盖默认值：%+v", values)
	}
}

func TestImageValuesReferenceGenerationKeepsResolutionDefaults(t *testing.T) {
	model := modelcontract.ModelElement{
		Model: "img-ref",
		Capabilities: modelcontract.Capabilities{
			Image: &modelcontract.CapabilitiesImage{
				Pixels: map[string]map[string]string{
					"1K": {"1:1": "1024x1024"},
					"2K": {"16:9": "2048x1152"},
				},
			},
		},
		Params: []modelcontract.ParamElement{
			{Key: "prompt"}, {Key: "size", Default: "1024x1024"}, {Key: "aspect_ratio", Default: "1:1"},
		},
	}
	// 参考图生成为普通生成：不带 editIntent 时保留契约默认尺寸/画幅。
	values, err := ImageValues(model, ImageRequest{Prompt: "参考生成", Images: []string{"https://cdn/ref.png"}})
	if err != nil {
		t.Fatalf("ImageValues: %v", err)
	}
	if values["size"] != "1024x1024" || values["aspect_ratio"] != "1:1" {
		t.Fatalf("参考图生成应保留契约默认尺寸/画幅：%+v", values)
	}
	// 显式档位 × 画幅按像素矩阵翻译并保留。
	values, err = ImageValues(model, ImageRequest{
		Prompt: "参考生成", Size: "2K", AspectRatio: "16:9", Images: []string{"https://cdn/ref.png"},
	})
	if err != nil {
		t.Fatalf("ImageValues: %v", err)
	}
	if values["size"] != "2048x1152" || values["aspect_ratio"] != "16:9" {
		t.Fatalf("显式档位/画幅应按像素矩阵下发：%+v", values)
	}
	// 显式 editIntent：不带 size/画幅时不回填契约默认。
	values, err = ImageValues(model, ImageRequest{
		Prompt: "修改类", EditIntent: true, Images: []string{"https://cdn/ref.png"},
	})
	if err != nil {
		t.Fatalf("ImageValues: %v", err)
	}
	if _, ok := values["size"]; ok {
		t.Fatalf("编辑意图不应回填契约默认 size：%+v", values)
	}
	if _, ok := values["aspect_ratio"]; ok {
		t.Fatalf("编辑意图不应回填契约默认 aspect_ratio：%+v", values)
	}
	// 编辑意图下显式画幅（全景投影）仍保留。
	values, err = ImageValues(model, ImageRequest{
		Prompt: "全景", EditIntent: true, AspectRatio: "2:1", Images: []string{"https://cdn/ref.png"},
	})
	if err != nil {
		t.Fatalf("ImageValues: %v", err)
	}
	if values["aspect_ratio"] != "2:1" {
		t.Fatalf("编辑意图下显式画幅应保留：%+v", values)
	}
	if _, ok := values["size"]; ok {
		t.Fatalf("编辑意图未显式给档位时不应回填 size：%+v", values)
	}
}
