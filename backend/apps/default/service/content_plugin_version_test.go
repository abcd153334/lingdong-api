package service

import (
	"errors"
	"testing"
)

func TestResolvePluginVersion(t *testing.T) {
	long := "1.2.3"
	for len(long) < 33 {
		long += "0"
	}
	cases := []struct {
		name      string
		requested string
		detected  string
		want      string
		wantField string
	}{
		{name: "空版本取包内", requested: "", detected: "1.2.0", want: "1.2.0"},
		{name: "覆写版本", requested: "2.0.0", detected: "1.2.0", want: "2.0.0"},
		{name: "首尾空格", requested: " 2.0.0 ", detected: "1.2.0", want: "2.0.0"},
		{name: "非法形状", requested: "1.2", detected: "1.2.0", wantField: "version"},
		{name: "超长", requested: long, detected: "1.2.0", wantField: "version"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolvePluginVersion(tc.requested, tc.detected)
			if tc.wantField != "" {
				var ve *ValidationError
				if !errors.As(err, &ve) {
					t.Fatalf("期望 ValidationError，实际 err=%v", err)
				}
				if ve.Field != tc.wantField {
					t.Fatalf("字段 = %q，期望 %q", ve.Field, tc.wantField)
				}
				return
			}
			if err != nil {
				t.Fatalf("意外错误：%v", err)
			}
			if got != tc.want {
				t.Fatalf("版本 = %q，期望 %q", got, tc.want)
			}
		})
	}
}
