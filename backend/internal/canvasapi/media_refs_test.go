package canvasapi

import (
	"strings"
	"testing"

	"lingdong-api/internal/canvasmedia"
	"lingdong-api/internal/modelcontract"
)

func ref(path, mime string) canvasmedia.Ref {
	return canvasmedia.Ref{Path: path, MimeType: mime}
}

func testElement(maxRefs int64, hasRefAudio bool) *modelcontract.ModelElement {
	params := []modelcontract.ParamElement{}
	if hasRefAudio {
		params = append(params, modelcontract.ParamElement{Key: "reference_audio"})
	}
	return &modelcontract.ModelElement{
		Capabilities: modelcontract.Capabilities{
			ReferenceImages: &modelcontract.ReferenceImages{Max: maxRefs},
		},
		Params: params,
	}
}

func TestValidateCanvasRefsImageCount(t *testing.T) {
	element := testElement(2, false)
	in := canvasMediaInput{MediaType: "image"}
	if err := validateCanvasRefs(element, in, canvasmedia.Draft{}); err != nil {
		t.Fatalf("无参考图不应报错：%v", err)
	}
	in.Images = []canvasmedia.Ref{ref("a.png", "image/png"), ref("b.png", "image/png")}
	if err := validateCanvasRefs(element, in, canvasmedia.Draft{}); err != nil {
		t.Fatalf("恰好上限不应报错：%v", err)
	}
	in.Images = append(in.Images, ref("c.png", "image/png"))
	err := validateCanvasRefs(element, in, canvasmedia.Draft{})
	if err == nil || !strings.Contains(err.Error(), "最多 2 个") {
		t.Fatalf("超限文案不对：%v", err)
	}

	zero := testElement(0, false)
	in.Images = []canvasmedia.Ref{ref("a.png", "image/png")}
	err = validateCanvasRefs(zero, in, canvasmedia.Draft{})
	if err == nil || !strings.Contains(err.Error(), "不支持参考图") {
		t.Fatalf("不支持参考图文案不对：%v", err)
	}
}

func TestValidateCanvasRefsMaskRequiresEdit(t *testing.T) {
	element := testElement(1, false)
	element.Capabilities.Image = &modelcontract.CapabilitiesImage{Edit: true}
	mask := ref("mask.png", "image/png")
	in := canvasMediaInput{
		MediaType: "image",
		Images:    []canvasmedia.Ref{ref("src.png", "image/png")},
		Mask:      &mask,
	}
	if err := validateCanvasRefs(element, in, canvasmedia.Draft{}); err != nil {
		t.Fatalf("开启图片编辑后应允许提交透明蒙版：%v", err)
	}
	// 缺源图：拒绝。
	noSrc := canvasMediaInput{MediaType: "image", Mask: &mask}
	if err := validateCanvasRefs(element, noSrc, canvasmedia.Draft{}); err == nil || !strings.Contains(err.Error(), "源图") {
		t.Fatalf("缺源图应拒绝：%v", err)
	}
	// 非 PNG 蒙版：拒绝。
	jpegMask := ref("mask.jpg", "image/jpeg")
	badMime := canvasMediaInput{MediaType: "image", Images: in.Images, Mask: &jpegMask}
	if err := validateCanvasRefs(element, badMime, canvasmedia.Draft{}); err == nil || !strings.Contains(err.Error(), "PNG") {
		t.Fatalf("非 PNG 蒙版应拒绝：%v", err)
	}
	element.Capabilities.Image.Edit = false
	err := validateCanvasRefs(element, in, canvasmedia.Draft{})
	if err == nil || !strings.Contains(err.Error(), "未开启图片编辑能力") {
		t.Fatalf("未开启编辑能力应拒绝蒙版：%v", err)
	}
}

func TestValidateCanvasRefsMediaType(t *testing.T) {
	element := testElement(2, false)
	in := canvasMediaInput{
		MediaType: "image",
		Images:    []canvasmedia.Ref{ref("a.mp4", "video/mp4")},
	}
	err := validateCanvasRefs(element, in, canvasmedia.Draft{})
	if err == nil || !strings.Contains(err.Error(), "类型不匹配") {
		t.Fatalf("类型不匹配应被拒绝：%v", err)
	}

	// 旧客户端缺 mime 时不误杀，交给发布/模型层。
	in.Images = []canvasmedia.Ref{ref("a.png", "")}
	if err := validateCanvasRefs(element, in, canvasmedia.Draft{}); err != nil {
		t.Fatalf("缺 mime 不应在此拒绝：%v", err)
	}
}

func videoElement(maxRefs int64, firstLast bool) *modelcontract.ModelElement {
	params := []modelcontract.ParamElement{
		{Key: "image"},
		{Key: "reference_images"},
	}
	if firstLast {
		params = append(params,
			modelcontract.ParamElement{Key: "first_frame"},
			modelcontract.ParamElement{Key: "last_frame"},
		)
	}
	element := testElement(maxRefs, false)
	element.Params = params
	firstLastFlag := firstLast
	element.Capabilities.Video = &modelcontract.CapabilitiesVideo{FirstLastFrame: &firstLastFlag}
	return element
}

func TestValidateCanvasVideoMode(t *testing.T) {
	last := "l.png"
	// i2v：只有 firstFrame 的旧请求（草稿 rawRefs=[f]）也应通过。
	in := canvasMediaInput{MediaType: "video", FirstFrame: &canvasmedia.Ref{Path: "f.png", MimeType: "image/png"}}
	draft := canvasmedia.Draft{VideoMode: "image_to_video", RawRefs: []string{"f.png"}}
	if err := validateCanvasRefs(videoElement(1, false), in, draft); err != nil {
		t.Fatalf("i2v 单图应通过：%v", err)
	}
	// i2v 多图明确拒绝。
	draft.RawRefs = []string{"f.png", "x.png"}
	if err := validateCanvasRefs(videoElement(4, false), in, draft); err == nil || !strings.Contains(err.Error(), "只能提交一张") {
		t.Fatalf("i2v 多图应拒绝：%v", err)
	}
	// i2v 附带音频/视频参考拒绝。
	withAudio := canvasMediaInput{MediaType: "video", FirstFrame: &canvasmedia.Ref{Path: "f.png", MimeType: "image/png"}, Audios: []canvasmedia.Ref{ref("a.mp3", "audio/mpeg")}}
	singleDraft := canvasmedia.Draft{VideoMode: "image_to_video", RawRefs: []string{"f.png"}}
	if err := validateCanvasRefs(videoElement(1, false), withAudio, singleDraft); err == nil || !strings.Contains(err.Error(), "多参考") {
		t.Fatalf("i2v 带音频应拒绝：%v", err)
	}
	// first_last：首尾帧齐全通过；缺尾帧拒绝；带视频拒绝。
	firstLast := videoElement(0, true)
	okDraft := canvasmedia.Draft{VideoMode: "first_last_frame", RawRefs: []string{"f.png"}, LastFrameRawRef: &last}
	if err := validateCanvasRefs(firstLast, canvasMediaInput{MediaType: "video"}, okDraft); err != nil {
		t.Fatalf("首尾帧应通过：%v", err)
	}
	missing := canvasmedia.Draft{VideoMode: "first_last_frame", RawRefs: []string{"f.png"}}
	if err := validateCanvasRefs(firstLast, canvasMediaInput{MediaType: "video"}, missing); err == nil || !strings.Contains(err.Error(), "首帧与尾帧") {
		t.Fatalf("缺尾帧应拒绝：%v", err)
	}
	withVideo := canvasMediaInput{MediaType: "video", Videos: []canvasmedia.Ref{ref("a.mp4", "video/mp4")}}
	if err := validateCanvasRefs(firstLast, withVideo, okDraft); err == nil || !strings.Contains(err.Error(), "不能附带") {
		t.Fatalf("首尾帧带视频应拒绝：%v", err)
	}
	// 契约未声明首尾帧字段 → 拒绝。
	noFrames := testElement(2, false)
	firstLastFlag := false
	noFrames.Capabilities.Video = &modelcontract.CapabilitiesVideo{FirstLastFrame: &firstLastFlag}
	if err := validateCanvasRefs(noFrames, canvasMediaInput{MediaType: "video"}, okDraft); err == nil || !strings.Contains(err.Error(), "未声明首尾帧") {
		t.Fatalf("契约缺首尾帧字段应拒绝：%v", err)
	}
}

func TestValidateCanvasRefsVideoAudioNeedsContractParam(t *testing.T) {
	el := videoElement(4, false)
	maxAudio := int64(2)
	el.Capabilities.ReferenceAudios = &modelcontract.CapabilitiesReferenceAudios{Max: &maxAudio}
	in := canvasMediaInput{
		MediaType: "video",
		Images:    []canvasmedia.Ref{ref("a.png", "image/png")},
		Audios:    []canvasmedia.Ref{ref("a.mp3", "audio/mpeg")},
	}
	draft := canvasmedia.Draft{VideoMode: "multi_ref", RawRefs: []string{"a.png"}}
	if err := validateCanvasRefs(el, in, draft); err == nil || !strings.Contains(err.Error(), "未声明参考音频字段") {
		t.Fatalf("契约缺 reference_audios 参数应拒绝：%v", err)
	}
	el.Params = append(el.Params, modelcontract.ParamElement{Key: "reference_audios"})
	if err := validateCanvasRefs(el, in, draft); err != nil {
		t.Fatalf("契约声明 reference_audios 应放行：%v", err)
	}
}

func TestValidateCanvasRefsReferenceAudio(t *testing.T) {
	in := canvasMediaInput{
		MediaType:      "audio",
		ReferenceAudio: &canvasmedia.Ref{Path: "voice.mp3", MimeType: "audio/mpeg"},
	}
	if err := validateCanvasRefs(testElement(0, false), in, canvasmedia.Draft{}); err == nil {
		t.Fatal("契约未声明 reference_audio 时应拒绝")
	}
	if err := validateCanvasRefs(testElement(0, true), in, canvasmedia.Draft{}); err != nil {
		t.Fatalf("契约声明 reference_audio 时应放行：%v", err)
	}
}
