package httpx

import "testing"

func TestETagMatch(t *testing.T) {
	cases := []struct {
		name   string
		header string
		tag    string
		want   bool
	}{
		{"精确命中", `"abc"`, `"abc"`, true},
		{"弱前缀命中", `W/"abc"`, `"abc"`, true},
		{"逗号列表命中", `"x", "abc", "y"`, `"abc"`, true},
		{"通配符命中", `*`, `"abc"`, true},
		{"未命中", `"x", "y"`, `"abc"`, false},
		{"空请求头", ``, `"abc"`, false},
		{"空标签", `*`, ``, false},
		{"不相关子串不算命中", `"xabc"`, `"abc"`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ETagMatch(tc.header, tc.tag); got != tc.want {
				t.Fatalf("ETagMatch(%q, %q) = %v, want %v", tc.header, tc.tag, got, tc.want)
			}
		})
	}
}
