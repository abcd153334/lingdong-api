package billing

import "testing"

func TestNormalizeProjectID(t *testing.T) {
	valid := "0123456789abcdefghijklmnop" // 26 位 ULID 形态
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "空串", in: "", want: ""},
		{name: "去空白", in: "  " + valid + "  ", want: valid},
		{name: "超长丢弃", in: valid + "x", want: ""},
		{name: "非法字符丢弃", in: "0123456789abc-defghijklmnop", want: ""},
		{name: "合法保留", in: valid, want: valid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := normalizeProjectID(tc.in); got != tc.want {
				t.Fatalf("normalizeProjectID(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
