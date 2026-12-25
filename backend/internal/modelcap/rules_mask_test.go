package modelcap

import "testing"

func TestImageMaskFieldDefaultAndValidation(t *testing.T) {
	if DefaultImageMaskField != "mask" {
		t.Fatalf("默认蒙版字段应为 mask，实际 %q", DefaultImageMaskField)
	}
	if got := NormalizeImageMaskField(""); got != DefaultImageMaskField {
		t.Fatalf("单字段归一空值应回落默认值，实际 %q", got)
	}
	if got := NormalizeImageMaskField("  mask_url  "); got != "mask_url" {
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

func TestNormalizeImageMaskField(t *testing.T) {
	cases := []struct {
		explicit string
		want     string
	}{
		{"", "mask"},
		{"  ", "mask"},
		{" mask_url ", "mask_url"},
		{"mask_image", "mask_image"},
	}
	for _, tc := range cases {
		if got := NormalizeImageMaskField(tc.explicit); got != tc.want {
			t.Fatalf("NormalizeImageMaskField(%q) = %q, want %q", tc.explicit, got, tc.want)
		}
	}
}
