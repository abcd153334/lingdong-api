package canvasapi

import (
	"testing"

	"lingdong-api/internal/usermodel"
)

func TestSelectModelFallbackOrderAndFilter(t *testing.T) {
	entries := map[string]usermodel.ModelEntry{
		"proj":     {ID: "cloud:proj", ModelID: "proj", Capability: "image", Enabled: true},
		"route1":   {ID: "cloud:route1", ModelID: "route1", Capability: "image", Enabled: true},
		"route2":   {ID: "cloud:route2", ModelID: "route2", Capability: "video", Enabled: true},
		"server":   {ID: "cloud:server", ModelID: "server", Capability: "image", Enabled: true},
		"auto1":    {ID: "cloud:auto1", ModelID: "auto1", Capability: "video", Enabled: true},
		"auto2":    {ID: "cloud:auto2", ModelID: "auto2", Capability: "image", Enabled: true},
		"disabled": {ID: "cloud:disabled", ModelID: "disabled", Capability: "image", Enabled: false},
	}
	resolve := func(id string) (*usermodel.Resolved, bool) {
		entry, ok := entries[id]
		if !ok {
			return nil, false
		}
		return &usermodel.Resolved{Entry: entry, IsCloud: true}, true
	}
	accept := func(entry usermodel.ModelEntry) bool {
		return entry.Enabled && entry.Capability == "image"
	}
	auto := func() []usermodel.ModelEntry {
		return []usermodel.ModelEntry{entries["disabled"], entries["auto1"], entries["auto2"]}
	}

	cases := []struct {
		name      string
		project   string
		routing   []string
		server    string
		wantModel string
	}{
		{"项目默认优先", "proj", []string{"route1"}, "server", "proj"},
		{"项目默认不可用则走路由", "missing", []string{"route2", "route1"}, "server", "route1"},
		{"项目默认被过滤后继续回退", "disabled", []string{"route2"}, "", "auto2"},
		{"服务端默认在路由之后", "", []string{"route2"}, "server", "server"},
		{"自动首个可用", "", []string{"disabled"}, "", "auto2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := selectModelFallback(tc.project, tc.routing, tc.server, resolve, accept, auto)
			if !ok || got == nil || got.Entry.ModelID != tc.wantModel {
				t.Fatalf("期望 %q，实际 %+v ok=%v", tc.wantModel, got, ok)
			}
		})
	}

	noAuto := func() []usermodel.ModelEntry {
		return []usermodel.ModelEntry{entries["disabled"], entries["auto1"]}
	}
	if got, ok := selectModelFallback("", nil, "", resolve, accept, noAuto); ok || got != nil {
		t.Fatalf("auto 全部不满足时应返回未命中，实际 %+v ok=%v", got, ok)
	}
}

func TestMergeProjectCanvasCreationDefaults(t *testing.T) {
	defaults := map[string]any{
		"image":     map[string]any{"modelEntryId": "cloud:img"},
		"imageEdit": map[string]any{"modelEntryId": "cloud:img-edit"},
		"assistant": map[string]any{"modelEntryId": "cloud:llm"},
	}
	reqSettings := map[string]any{
		"assistant": map[string]any{"style": "导演"},
		"image":     map[string]any{"modelEntryId": "cloud:custom"},
	}
	merged := mergeNestedSlotSettings(defaults, reqSettings)
	assistant, _ := merged["assistant"].(map[string]any)
	if assistant["modelEntryId"] != "cloud:llm" || assistant["style"] != "导演" {
		t.Fatalf("assistant 默认与非模型字段应字段级合并: %+v", assistant)
	}
	image, _ := merged["image"].(map[string]any)
	if image["modelEntryId"] != "cloud:custom" {
		t.Fatalf("调用方显式模型应覆盖默认快照: %+v", image)
	}
	imageEdit, _ := merged["imageEdit"].(map[string]any)
	if imageEdit["modelEntryId"] != "cloud:img-edit" {
		t.Fatalf("请求未涉及的 imageEdit 槽应保留默认快照: %+v", imageEdit)
	}
}

func TestSlotEntryUsableChecksCapabilityAndEnabled(t *testing.T) {
	image := usermodel.ModelEntry{ID: "cloud:img", ModelID: "img", Capability: "image", Enabled: true}
	video := usermodel.ModelEntry{ID: "cloud:vid", ModelID: "vid", Capability: "video", Enabled: true}
	disabled := usermodel.ModelEntry{ID: "cloud:off", ModelID: "off", Capability: "image", Enabled: false}
	llm := usermodel.ModelEntry{ID: "cloud:llm", ModelID: "llm", Capability: "llm", Enabled: true}
	edit := usermodel.ModelEntry{ID: "cloud:edit", ModelID: "edit", Capability: "image", Enabled: true, ImageEdit: true}
	if !slotEntryUsable(image, "image") {
		t.Fatalf("image 槽应接受启用的图片模型")
	}
	if slotEntryUsable(video, "image") || slotEntryUsable(disabled, "image") {
		t.Fatalf("能力不匹配或停用条目应被拒绝")
	}
	if !slotEntryUsable(llm, "assistant") || slotEntryUsable(image, "assistant") {
		t.Fatalf("assistant 槽只接受 llm 条目")
	}
	if !slotEntryUsable(edit, "imageEdit") || slotEntryUsable(image, "imageEdit") || slotEntryUsable(disabled, "imageEdit") {
		t.Fatalf("imageEdit 槽只接受启用且声明 image.edit 的图片模型")
	}
}

func TestNormalizeCloudEntryID(t *testing.T) {
	cases := map[string]string{
		"":                    "",
		" gpt-image-2.5 ":     "cloud:gpt-image-2.5",
		"cloud:gpt-image-2.5": "cloud:gpt-image-2.5",
	}
	for input, want := range cases {
		if got := normalizeCloudEntryID(input); got != want {
			t.Fatalf("normalizeCloudEntryID(%q)=%q want %q", input, got, want)
		}
	}
}

func TestResolveImageEditFallbackOrderAndFilter(t *testing.T) {
	entries := map[string]usermodel.ModelEntry{
		"project-edit": {ID: "cloud:project-edit", ModelID: "project-edit", Capability: "image", Enabled: true, ImageEdit: true},
		"user-edit":    {ID: "cloud:user-edit", ModelID: "user-edit", Capability: "image", Enabled: true, ImageEdit: true},
		"server-edit":  {ID: "cloud:server-edit", ModelID: "server-edit", Capability: "image", Enabled: true, ImageEdit: true},
		"server-plain": {ID: "cloud:server-plain", ModelID: "server-plain", Capability: "image", Enabled: true},
		"disabled":     {ID: "cloud:disabled", ModelID: "disabled", Capability: "image", Enabled: false, ImageEdit: true},
	}
	resolve := func(id string) (*usermodel.Resolved, bool) {
		entry, ok := entries[id]
		if !ok {
			return nil, false
		}
		return &usermodel.Resolved{Entry: entry, IsCloud: true}, true
	}

	cases := []struct {
		name       string
		candidates []string
		want       string
		ok         bool
	}{
		{"项目优先", []string{"project-edit", "user-edit", "server-edit"}, "cloud:project-edit", true},
		{"用户配置优先于服务端默认", []string{"", "user-edit", "server-edit"}, "cloud:user-edit", true},
		{"未配置回退服务端默认图片模型", []string{"", "", "server-edit"}, "cloud:server-edit", true},
		{"无效或不可编辑项跳过", []string{"missing", "disabled", "server-plain", "server-edit"}, "cloud:server-edit", true},
		{"服务端默认不支持编辑且无其它候选时不自动选首候选", []string{"", "", "server-plain"}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := resolveImageEditFallback(tc.candidates, resolve)
			if ok != tc.ok {
				t.Fatalf("ok=%v want %v, got=%+v", ok, tc.ok, got)
			}
			if tc.ok && (got == nil || got.Entry.ID != tc.want) {
				t.Fatalf("want %q got %+v", tc.want, got)
			}
		})
	}
}
