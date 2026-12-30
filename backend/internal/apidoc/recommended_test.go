package apidoc

import (
	"strings"
	"testing"
)

// TestRecommendedEndpoints 守「预选策划集」的三条不变量（v3 端点方案 A1）。
//
// recommendedEndpoints 是「新建模型默认预选」的唯一真相，三处错一处都会
// 直接变成运营看到的错误交互，所以在源头用测试锁死：
//  1. ⊆ 可声明闭集（SpecEndpointTable）—— 预选一个勾不出来的端点是死选项；
//  2. ⊆ DefaultEndpoints(modality) —— 预选超出兜底集意味着「用户没勾它，
//     运行期也放行不了」，承诺了做不到的事；
//  3. 覆盖全部 8 个模态且每模态 ≥1 —— 缺一个模态，新建该类模型时
//     端点区就是空白，交互退回重构前。
func TestRecommendedEndpoints(t *testing.T) {
	declared := map[string]string{} // key -> modality
	for _, e := range SpecEndpointTable() {
		declared[e.Key] = e.Modality
	}
	if len(declared) != 15 {
		t.Fatalf("可声明闭集应恰好 15 个端点（见 v3 方案 + audio/captions），实际 %d：%v", len(declared), declared)
	}

	for modality, keys := range recommendedEndpoints {
		if len(keys) == 0 {
			t.Fatalf("模态 %s 的预选集为空", modality)
		}
		if defaults := DefaultEndpoints(modality); len(defaults) == 0 {
			t.Fatalf("模态 %s 在 recommendedEndpoints 里却没有 modalityDefaults（两个 map 必须同步维护）", modality)
		}
		for _, k := range keys {
			m, ok := declared[k]
			if !ok {
				t.Fatalf("模态 %s 预选了不在可声明闭集里的端点 %q", modality, k)
			}
			if m != modality && !EndpointAllowsModelModality(k, modality) {
				t.Fatalf("端点 %q 属于模态 %s，却被 %s 预选", k, m, modality)
			}
			found := false
			for _, d := range DefaultEndpoints(modality) {
				if d == k {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("模态 %s 预选了 %q，但它不在该模态的 DefaultEndpoints 里（预选超出兜底集）", modality, k)
			}
		}
	}

	// 反向：modalityDefaults 里的每个模态都必须有预选（8 模态全覆盖）。
	for modality := range modalityDefaults {
		if len(recommendedEndpoints[modality]) == 0 {
			t.Fatalf("模态 %s 没有预选集（新建该类模型时端点区会空白）", modality)
		}
	}
}

// TestRecommendedImageNarrowed 守唯一刻意收窄：image 只预选 images/generations。
//
// images/edits（改图）需要渠道真实支持上传原图，预选进文档会让只支持文生图的
// 模型在 /v1/models 虚报端点，用户照文档调用就 400。这条收窄是方案拍板的结果，
// 被人"顺手补齐"时这里必须炸。
func TestRecommendedImageNarrowed(t *testing.T) {
	got := map[string]bool{}
	for _, k := range recommendedEndpoints["image"] {
		got[k] = true
	}
	if len(got) != 1 || !got["images/generations"] {
		t.Fatalf("image 预选集应恰为 {images/generations}（兜底放行 ≠ 文档承诺），实际 %v", recommendedEndpoints["image"])
	}
}

// TestSpecEndpointRecommendedDerived 守 SpecEndpoint.Recommended 与 map 同源。
//
// SpecEndpointTable 是 catalog 与 AI 上下文的投影源；这里曾在 map 与投影各维护
// 一份，漏改的结果是「前端预选一个 recommended=false 的端点」这类静默漂移。
func TestSpecEndpointRecommendedDerived(t *testing.T) {
	for _, e := range SpecEndpointTable() {
		want := recommendedSet[e.Key]
		if e.Recommended != want {
			t.Fatalf("端点 %q 的 Recommended 投影不一致：表 %v，策划集 %v", e.Key, e.Recommended, want)
		}
	}
}

// TestEndpointDescComplete 守每条可声明端点都有一句话通俗说明（v3 指令③）。
//
// Desc 是管理台勾选行与 AI 上下文的人话解释；漏一条的表现是勾选列表里出现
// 一个"没有解释的选项"，运营只能靠猜。说明文案是中文一句话：非空、不过长、
// 不带首尾空白。
func TestEndpointDescComplete(t *testing.T) {
	for _, e := range SpecEndpointTable() {
		d := strings.TrimSpace(e.Desc)
		if d == "" {
			t.Fatalf("端点 %q 缺少通俗说明（Desc）", e.Key)
		}
		if len([]rune(d)) > 40 {
			t.Fatalf("端点 %q 的说明过长（%d 字）：勾选行只容得下一句话，长解释请进文档", e.Key, len([]rune(d)))
		}
		if d != e.Desc {
			t.Fatalf("端点 %q 的说明带首尾空白: %q", e.Key, e.Desc)
		}
	}
}
