package modelcfg

import (
	"testing"

	"lingdong-api/internal/model"
)

// TestResolveBindingAdapterRejectsDisabledSpec 守住显式选择适配器时的启停一致性：
// 渠道侧 AdapterResolvable 已要求 status=enabled，绑定侧不能再放行已停用的规格。
func TestResolveBindingAdapterRejectsDisabledSpec(t *testing.T) {
	gdb := withCfgDB(t)
	if err := gdb.AutoMigrate(&model.AdapterSpec{}); err != nil {
		t.Fatalf("建规格表失败: %v", err)
	}
	for _, sp := range []model.AdapterSpec{
		{Slug: "gone", Label: "已停用", Status: model.SpecStatusDisabled},
		{Slug: "live", Label: "启用中", Status: model.SpecStatusEnabled},
	} {
		sp.Spec = model.MustJSON(map[string]any{})
		if err := gdb.Create(&sp).Error; err != nil {
			t.Fatalf("造规格 %s 失败: %v", sp.Slug, err)
		}
	}

	if _, _, err := ResolveBindingAdapter(gdb, "openai", "spec:gone", "chat"); err == nil {
		t.Fatal("显式选择已停用规格应被拒绝")
	}
	if _, _, err := ResolveBindingAdapter(gdb, "openai", "spec:live", "chat"); err != nil {
		t.Fatalf("显式选择启用规格不应报错: %v", err)
	}
}
