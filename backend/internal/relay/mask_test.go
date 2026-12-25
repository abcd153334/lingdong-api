package relay

import (
	"errors"
	"strings"
	"testing"
)

func TestExtractMaskAliasesAndConfiguredField(t *testing.T) {
	const u = "https://cdn.example.com/m.png"
	cases := []struct {
		name      string
		field     string
		body      string
		wantMask  string
		forbidKey string
	}{
		{"默认字段 mask_url", "", `{"model":"m","prompt":"p","mask_url":"` + u + `"}`, u, "mask_url"},
		{"别名 mask", "", `{"model":"m","prompt":"p","mask":"` + u + `"}`, u, "mask"},
		{"配置字段 mask", "mask", `{"model":"m","prompt":"p","mask":"` + u + `"}`, u, "mask"},
		{"配置字段自定义", "mask_image", `{"model":"m","prompt":"p","mask_image":"` + u + `"}`, u, "mask_image"},
		{"历史别名在自定义配置下也剥离", "mask_image", `{"model":"m","prompt":"p","mask_url":"` + u + `"}`, u, "mask_url"},
		{"同值多键允许", "mask", `{"model":"m","prompt":"p","mask":"` + u + `","mask_url":"` + u + `"}`, u, "mask_url"},
		{"null 仅剥离", "mask", `{"model":"m","prompt":"p","mask":null}`, "", "mask"},
		{"未传蒙版原样返回", "mask", `{"model":"m","prompt":"p"}`, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clean, mask, err := ExtractMask([]byte(tc.body), tc.field)
			if err != nil {
				t.Fatalf("不应报错：%v", err)
			}
			if mask != tc.wantMask {
				t.Fatalf("mask = %q，期望 %q", mask, tc.wantMask)
			}
			if tc.forbidKey != "" && strings.Contains(string(clean), tc.forbidKey) {
				t.Fatalf("剥离后仍包含 %s：%s", tc.forbidKey, clean)
			}
			if tc.wantMask == "" && tc.forbidKey == "" && string(clean) != tc.body {
				t.Fatalf("未传蒙版时应原样返回，实际 %s", clean)
			}
		})
	}
}

func TestExtractMaskConflictRejected(t *testing.T) {
	body := `{"model":"m","prompt":"p","mask":"https://a.example.com/a.png","mask_url":"https://b.example.com/b.png"}`
	_, _, err := ExtractMask([]byte(body), "mask")
	if err == nil {
		t.Fatal("不同蒙版地址同时出现必须报错")
	}
	if !errors.Is(err, ErrCallerParam) {
		t.Fatalf("应返回 ErrCallerParam，实际 %v", err)
	}
}

func TestExtractMaskNonObjectPassthrough(t *testing.T) {
	raw := "[1,2,3]"
	clean, mask, err := ExtractMask([]byte(raw), "mask")
	if err != nil || mask != "" || string(clean) != raw {
		t.Fatalf("非对象应原样返回，实际 clean=%q mask=%q err=%v", clean, mask, err)
	}
}
