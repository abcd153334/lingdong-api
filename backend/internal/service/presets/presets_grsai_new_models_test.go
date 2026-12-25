package presets

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/service/contract"
	"lingdong-api/internal/service/contractderive"
)

// TestGrsaiSeedNewModels 锁定 happywan / nano-banana-3 的出厂价格、能力、契约参数与文档枚举一致性。
func TestGrsaiSeedNewModels(t *testing.T) {
	var g presetGroup
	for _, x := range presetGroups() {
		if x.Channel.AdapterID == "grsai" {
			g = x
			break
		}
	}
	if g.MarkerKey == "" {
		t.Fatal("没有找到 grsai 出厂组")
	}
	if g.Version != 8 {
		t.Fatalf("grsai 组版本应为 8（蒙版能力三态与协议默认收口需补到存量库），实际 %d", g.Version)
	}
	byID := map[string]presetModel{}
	for _, m := range g.Models {
		byID[m.ID] = m
	}

	// ── happywan ──
	happy, ok := byID["happywan"]
	if !ok {
		t.Fatal("grsai 组缺少 happywan")
	}
	if got := happy.Spec.SecondPrice; got["480p"] != 300000 || got["720p"] != 600000 || got["1080p"] != 1100000 {
		t.Fatalf("happywan second_price 不符：%v", got)
	}
	if got := happy.Spec.RefVideoSecondPrice; got["480p"] != 300000 || got["720p"] != 600000 || got["1080p"] != 1100000 {
		t.Fatalf("happywan ref_video_second_price 应与同档秒价一致：%v", got)
	}
	if happy.Spec.MaxSeconds == nil || *happy.Spec.MaxSeconds != 45 {
		t.Fatalf("happywan max_seconds 应为 45：%v", happy.Spec.MaxSeconds)
	}
	if happy.Capability == nil {
		t.Fatal("happywan 缺 capability")
	}
	hc := happy.Capability
	if hc.RefImagesMax != 50 || hc.RefAudiosMax != 10 || hc.RefVideosMax != 10 {
		t.Fatalf("happywan 参考素材上限应为 50/10/10，实际 %d/%d/%d", hc.RefImagesMax, hc.RefAudiosMax, hc.RefVideosMax)
	}
	if hc.Audio == nil || !*hc.Audio || hc.FirstLastFrame == nil || !*hc.FirstLastFrame {
		t.Fatalf("happywan 应声明 audio + first_last_frame：%+v", hc)
	}
	if strings.Join(hc.VideoAspects, ",") != "adaptive,16:9,9:16,21:9,4:3,1:1,3:4" {
		t.Fatalf("happywan video_aspects 不符：%v", hc.VideoAspects)
	}
	if len(hc.DurationGroups) != 1 || len(hc.DurationGroups[0].Durations) != 44 ||
		hc.DurationGroups[0].Durations[0] != 2 || hc.DurationGroups[0].Durations[43] != 45 {
		t.Fatalf("happywan 时长组应为 2..45：%+v", hc.DurationGroups)
	}
	if !apidoc.HasCap(happy.Caps, apidoc.CapVideoAudio) {
		t.Fatalf("happywan caps 应含 video_audio：%v", happy.Caps)
	}
	if len(happy.ExtraParams) != 1 || happy.ExtraParams[0].Key != "generate_audio" {
		t.Fatalf("happywan extra_params 应声明 generate_audio：%+v", happy.ExtraParams)
	}

	// ── nano-banana-3 ──
	nano, ok := byID["nano-banana-3"]
	if !ok {
		t.Fatal("grsai 组缺少 nano-banana-3")
	}
	for _, tier := range []string{"1K", "2K", "4K"} {
		if got := nano.Spec.TierPrice[tier]; got != 70000 {
			t.Fatalf("nano-banana-3 %s 应为 70000 微（0.07 元），实际 %d", tier, got)
		}
	}
	if nano.Spec.MaxN == nil || *nano.Spec.MaxN != 1 {
		t.Fatalf("nano-banana-3 max_n 应为 1：%v", nano.Spec.MaxN)
	}
	if nano.Spec.ResolutionFixed != "1K" {
		t.Fatalf("nano-banana-3 默认档应为 1K，实际 %q", nano.Spec.ResolutionFixed)
	}
	if nano.Capability == nil {
		t.Fatal("nano-banana-3 缺 capability")
	}
	nc := nano.Capability
	if nc.Edit == nil || !*nc.Edit || nc.Async == nil || !*nc.Async || nc.RefImagesMax != 10 {
		t.Fatalf("nano-banana-3 capability 不符：%+v", nc)
	}
	// 预设画幅必须与 apidoc 文档枚举一致（去掉 auto 后逐项对齐）。
	var docAspects []string
	for _, a := range apidoc.NanoBananaAspectValues {
		if a != "auto" {
			docAspects = append(docAspects, a)
		}
	}
	gotAspects := append([]string(nil), nc.Aspects...)
	sort.Strings(gotAspects)
	sort.Strings(docAspects)
	if strings.Join(gotAspects, ",") != strings.Join(docAspects, ",") {
		t.Fatalf("nano-banana-3 画幅与 apidoc 不一致：preset=%v doc=%v", nc.Aspects, apidoc.NanoBananaAspectValues)
	}

	// ── 契约编译（走真实种子路径：SuggestRules + applyPresetCapability + ExtraParams，不 ApplyCaps）──
	compile := func(p presetModel) contract.Payload {
		t.Helper()
		m := model.Model{ID: p.ID, Modality: p.Modality, BillingMode: model.BillingModeSpec, SpecPrices: p.Spec}
		rules := contractderive.SuggestRules(m, nil)
		applyPresetCapability(&rules, p.Capability)
		var extra []byte
		if len(p.ExtraParams) > 0 {
			extra, _ = json.Marshal(p.ExtraParams)
		}
		payload, issues := contractderive.Compile(m, rules, extra, nil)
		if len(issues) > 0 {
			t.Fatalf("%s 契约编译有问题：%+v", p.ID, issues)
		}
		return payload
	}

	hp := compile(happy)
	feat := map[string]bool{}
	for _, f := range hp.Capabilities.Features {
		feat[string(f)] = true
	}
	for _, want := range []string{"t2v", "i2v", "first_last", "ref_audio", "ref_video", "video_audio"} {
		if !feat[want] {
			t.Fatalf("happywan 契约缺 feature %s（实际 %v）", want, feat)
		}
	}
	foundGenerateAudio := false
	for _, param := range hp.Params {
		if param.Key == "generate_audio" {
			foundGenerateAudio = true
			if param.Type != modelcontract.ParamTypeBoolean {
				t.Fatalf("generate_audio 参数类型应为 boolean：%+v", param)
			}
		}
	}
	if !foundGenerateAudio {
		t.Fatalf("happywan 契约应含 generate_audio 参数：%+v", hp.Params)
	}

	np := compile(nano)
	nfeat := map[string]bool{}
	for _, f := range np.Capabilities.Features {
		nfeat[string(f)] = true
	}
	for _, want := range []string{"t2i", "i2i"} {
		if !nfeat[want] {
			t.Fatalf("nano-banana-3 契约缺 feature %s（实际 %v）", want, nfeat)
		}
	}
	if np.Capabilities.Image == nil || np.Capabilities.Image.Edit != true {
		t.Fatalf("nano-banana-3 契约应声明 image.edit：%+v", np.Capabilities.Image)
	}
	if len(np.Capabilities.Image.Tiers) != 3 {
		t.Fatalf("nano-banana-3 契约应有 3 个档位：%+v", np.Capabilities.Image.Tiers)
	}
	if len(np.Capabilities.Image.Aspects) != len(docAspects) {
		t.Fatalf("nano-banana-3 契约画幅数应为 %d，实际 %d", len(docAspects), len(np.Capabilities.Image.Aspects))
	}
}
