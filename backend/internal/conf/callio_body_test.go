package conf

import "testing"

// TestCallIOBodyMode 锁住默认值与收紧口径。
//
// 默认 meta：prompt/response 正文属于隐私数据，只有显式 full 才留存；
func TestCallIOBodyMode(t *testing.T) {
	cases := map[string]string{
		"":        "meta", // 默认不留正文
		"ful":     "meta", // 拼错按默认收紧
		"FULL ":   "full",
		"full":    "full",
		"meta":    "meta",
		"SUMMARY": "meta",
		"off":     "meta",
		"0":       "meta",
		"false":   "meta",
	}
	for in, want := range cases {
		if got := callIOBodyMode(in); got != want {
			t.Fatalf("callIOBodyMode(%q) = %q，期望 %q", in, got, want)
		}
	}
}
