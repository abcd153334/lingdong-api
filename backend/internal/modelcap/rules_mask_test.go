package modelcap

import "testing"

func TestImageMaskFieldDefaultAndValidation(t *testing.T) {
	if got := NormalizeImageMaskField(""); got != DefaultImageMaskField {
		t.Fatalf("单字段归一空值应回落通用默认值，实际 %q", got)
	}
	if got := NormalizeImageMaskField("  mask  "); got != "mask" {
		t.Fatalf("空白应裁剪，实际 %q", got)
	}
	for _, ok := range []string{"", "mask", "mask_url", "mask_image", "mask.v2"} {
		if err := ValidateImageMaskField(ok); err != nil {
			t.Fatalf("%q 应合法：%v", ok, err)
		}
	}
	for _, bad := range []string{"1mask", "mo del", "model", "prompt", "image", "mask/url"} {
		if err := ValidateImageMaskField(bad); err == nil {
			t.Fatalf("%q 应被拒绝", bad)
		}
	}
}

func TestResolveImageMaskField(t *testing.T) {
	cases := []struct {
		explicit string
		adapter  string
		want     string
	}{
		{"", "grsai", "mask"},
		{"  ", "grsai", "mask"},
		{"", "duomiapi", "mask_url"},
		{"", "openai", "mask_url"},
		{"", "volcengine-ark", "mask_url"},
		{"", "", "mask_url"},
		{" mask_url ", "grsai", "mask_url"},
		{"mask_image", "duomiapi", "mask_image"},
	}
	for _, tc := range cases {
		if got := ResolveImageMaskField(tc.explicit, tc.adapter); got != tc.want {
			t.Fatalf("ResolveImageMaskField(%q, %q) = %q, want %q", tc.explicit, tc.adapter, got, tc.want)
		}
	}
}
