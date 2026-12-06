package task

import (
	"context"
	"errors"
	"testing"
)

func TestParseSubmitCollectsMaskURL(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"正式字段", `{"model":"m","prompt":"p","mask_url":"https://8.8.8.8/m.png"}`, "https://8.8.8.8/m.png"},
		{"兼容别名", `{"model":"m","prompt":"p","mask":"https://8.8.8.8/m.png"}`, "https://8.8.8.8/m.png"},
		{"正式字段优先", `{"model":"m","prompt":"p","mask":"https://1.1.1.1/a.png","mask_url":"https://8.8.8.8/b.png"}`, "https://8.8.8.8/b.png"},
		{"未传", `{"model":"m","prompt":"p"}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := ParseSubmit([]byte(tc.body))
			if err != nil {
				t.Fatalf("ParseSubmit 失败: %v", err)
			}
			if req.MaskURL != tc.want {
				t.Fatalf("MaskURL = %q，期望 %q", req.MaskURL, tc.want)
			}
		})
	}
}

func TestValidateMaskURLRejectsNonPublic(t *testing.T) {
	bad := []string{
		"data:image/png;base64,AAA",
		"file:///etc/passwd",
		"/mask.png",
		"http://127.0.0.1/m.png",
		"http://localhost/m.png",
	}
	for _, raw := range bad {
		err := validateMaskURL(context.Background(), raw)
		if err == nil {
			t.Fatalf("%q 应被拒绝", raw)
		}
		if !errors.Is(err, ErrInvalidParam) {
			t.Fatalf("%q 应返回 ErrInvalidParam，实际 %v", raw, err)
		}
	}
}

func TestValidateMaskURLAcceptsPublicIPLiteral(t *testing.T) {
	// 用公网 IP 字面量，避免测试依赖本机 DNS。
	if err := validateMaskURL(context.Background(), "https://8.8.8.8/mask.png"); err != nil {
		t.Fatalf("公网蒙版应通过，实际 %v", err)
	}
}
