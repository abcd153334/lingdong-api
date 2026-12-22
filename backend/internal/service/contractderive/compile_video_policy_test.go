package contractderive

import (
	"testing"

	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/modelcontract"
)

func TestCompileVideoNormalizesResolutionAndReferencePolicy(t *testing.T) {
	rules := modelcap.Rules{
		Kind: "video",
		Video: &modelcap.VideoRules{
			Aspects:     []modelcap.Option{{Value: "16:9"}},
			Resolutions: []modelcap.Option{{Value: "480P"}, {Value: "720P"}},
			DurationGroups: []modelcap.DurationGroup{{
				Durations:   []int64{5},
				Resolutions: []string{"480P", "720P"},
			}},
			Audio: true, // 未声明 generate_audio 参数 → 编译期能力降级为 false
			ReferencePolicy: &modelcap.VideoReferencePolicy{
				FirstLastFrame:  &modelcap.VideoRefExclusion{ExcludesReferenceAudios: true},
				ReferenceAudios: &modelcap.VideoRefRequirement{RequiresImages: true},
			},
		},
	}
	payload, issues := Compile(model.Model{ID: "vid", Modality: "video"}, rules, nil, nil)
	if len(issues) != 0 {
		t.Fatalf("不应有 issue: %v", issues)
	}
	video := payload.Capabilities.Video
	if video == nil {
		t.Fatal("缺少 video 能力")
	}
	if video.Audio {
		t.Fatal("没有 generate_audio 参数时 audio 能力必须降级为 false")
	}
	if got := optionValues(paramByKey(payload.Params, "resolution")); len(got) != 2 || got[0] != "480p" || got[1] != "720p" {
		t.Fatalf("分辨率选项应统一小写：%v", got)
	}
	if len(video.Resolutions) != 2 || video.Resolutions[0].Value != "480p" {
		t.Fatalf("能力分辨率应统一小写：%+v", video.Resolutions)
	}
	if video.DurationGroups[0].Resolutions[0] != "480p" {
		t.Fatalf("时长组分辨率应统一小写：%+v", video.DurationGroups[0].Resolutions)
	}
	if video.ReferencePolicy == nil || video.ReferencePolicy.ReferenceAudios == nil ||
		video.ReferencePolicy.ReferenceAudios.RequiresImages == nil || !*video.ReferencePolicy.ReferenceAudios.RequiresImages {
		t.Fatalf("参考策略未下发：%+v", video.ReferencePolicy)
	}
	if video.ReferencePolicy.FirstLastFrame == nil || video.ReferencePolicy.FirstLastFrame.ExcludesReferenceAudios == nil ||
		!*video.ReferencePolicy.FirstLastFrame.ExcludesReferenceAudios {
		t.Fatalf("首尾帧互斥未下发：%+v", video.ReferencePolicy.FirstLastFrame)
	}
}

func TestCompileVideoAudioKeptWhenGenerateAudioDeclared(t *testing.T) {
	extra := []byte(`[{"key":"generate_audio","label":"生成有声视频","type":"boolean","control":"switch","default":true,"target":{"in":"body","name":"generate_audio"},"appliesTo":["video.submit"]}]`)
	rules := modelcap.Rules{
		Kind: "video",
		Video: &modelcap.VideoRules{
			Aspects:        []modelcap.Option{{Value: "16:9"}},
			Resolutions:    []modelcap.Option{{Value: "720p"}},
			DurationGroups: []modelcap.DurationGroup{{Durations: []int64{5}, Resolutions: []string{"720p"}}},
			Audio:          true,
		},
	}
	payload, issues := Compile(model.Model{ID: "vid", Modality: "video"}, rules, extra, nil)
	if len(issues) != 0 {
		t.Fatalf("不应有 issue: %v", issues)
	}
	if payload.Capabilities.Video == nil || !payload.Capabilities.Video.Audio {
		t.Fatal("声明 generate_audio 参数后 audio 能力应保留")
	}
	if paramByKey(payload.Params, "generate_audio") == nil {
		t.Fatal("缺少 generate_audio 参数")
	}
	_ = modelcontract.VideoAudio
}
