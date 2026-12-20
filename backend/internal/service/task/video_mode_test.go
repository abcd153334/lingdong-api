package task

import (
	"strings"
	"testing"

	"lingdong-api/internal/service/billing"
)

func videoModeRequest(mode string, refs []RefSummary, inputRefs []InputRefSummary) *SubmitRequest {
	return &SubmitRequest{
		Model:     "m",
		Prompt:    "p",
		Seconds:   5,
		VideoMode: mode,
		Refs:      refs,
		Params:    params{InputRef: inputRefs},
	}
}

func TestApplyVideoModeClassifiesI2VAsFrame(t *testing.T) {
	req := videoModeRequest("image_to_video",
		[]RefSummary{{Kind: "image"}},
		[]InputRefSummary{{Type: "image", URL: "https://f/a.png"}},
	)
	if err := applyVideoMode(req); err != nil {
		t.Fatalf("i2v 单图应通过：%v", err)
	}
	if req.Refs[0].Kind != "frame" {
		t.Fatalf("i2v 主图应按 frame 归类，实际 %q", req.Refs[0].Kind)
	}
	u := billing.Usage{}
	countRefs(&u, req.Refs)
	if u.RefImages != 0 {
		t.Fatalf("i2v 主图不应计入参考图，实际 %d", u.RefImages)
	}
	if req.Params.VideoMode != "image_to_video" {
		t.Fatalf("模式应落 params 审计：%q", req.Params.VideoMode)
	}
}

func TestApplyVideoModeShapes(t *testing.T) {
	cases := []struct {
		name   string
		mode   string
		refs   []RefSummary
		input  []InputRefSummary
		errSub string
	}{
		{
			name: "i2v 多图拒绝", mode: "image_to_video",
			refs:  []RefSummary{{Kind: "image"}, {Kind: "image"}},
			input: []InputRefSummary{{Type: "image"}, {Type: "image"}},
			errSub: "只能提交一张",
		},
		{
			name: "i2v 带首帧拒绝", mode: "image_to_video",
			refs:  []RefSummary{{Kind: "image"}, {Kind: "frame"}},
			input: []InputRefSummary{{Type: "image"}, {Type: "first_frame"}},
			errSub: "不接受首尾帧",
		},
		{
			name: "first_last 缺尾帧拒绝", mode: "first_last_frame",
			refs:  []RefSummary{{Kind: "frame"}},
			input: []InputRefSummary{{Type: "first_frame"}},
			errSub: "只能提交首帧与尾帧",
		},
		{
			name: "first_last 带参考图拒绝", mode: "first_last_frame",
			refs:  []RefSummary{{Kind: "frame"}, {Kind: "frame"}, {Kind: "image"}},
			input: []InputRefSummary{{Type: "first_frame"}, {Type: "last_frame"}, {Type: "image"}},
			errSub: "只能提交首帧与尾帧",
		},
		{
			name: "text_only 带素材拒绝", mode: "text_only",
			refs:  []RefSummary{{Kind: "image"}},
			input: []InputRefSummary{{Type: "image"}},
			errSub: "文生视频不接受",
		},
		{
			name: "multi_ref 空素材拒绝", mode: "multi_ref",
			errSub: "至少需要一项",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := videoModeRequest(tc.mode, tc.refs, tc.input)
			err := applyVideoMode(req)
			if err == nil || !strings.Contains(err.Error(), tc.errSub) {
				t.Fatalf("期望包含 %q 的错误，实际 %v", tc.errSub, err)
			}
		})
	}

	ok := videoModeRequest("first_last_frame",
		[]RefSummary{{Kind: "frame"}, {Kind: "frame"}},
		[]InputRefSummary{{Type: "first_frame"}, {Type: "last_frame"}},
	)
	if err := applyVideoMode(ok); err != nil {
		t.Fatalf("完整首尾帧应通过：%v", err)
	}
}

func TestParseVideoSubmitStripsVideoMode(t *testing.T) {
	body := []byte(`{"model":"m","prompt":"p","seconds":5,"image":"https://cdn.example.com/a.png","video_mode":"image_to_video"}`)
	req, err := ParseVideoSubmit(body)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if req.VideoMode != "image_to_video" || req.Params.VideoMode != "image_to_video" {
		t.Fatalf("模式未落库：%q / %q", req.VideoMode, req.Params.VideoMode)
	}
	if strings.Contains(string(req.Body), "video_mode") {
		t.Fatalf("video_mode 不得进入转发体：%s", req.Body)
	}
	if !strings.Contains(string(req.Body), `"image"`) {
		t.Fatalf("image 应保留在请求体：%s", req.Body)
	}

	if _, err := ParseVideoSubmit([]byte(`{"model":"m","video_mode":"bad"}`)); err == nil {
		t.Fatal("非法 video_mode 应 400")
	}
}
