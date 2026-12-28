package conf

import (
	"testing"
)

// TestGetenvBool 校验布尔开关的解析口径。
//
// 非法值必须回落默认值（既不当 true 也不当 false）。
func TestGetenvBool(t *testing.T) {
	cases := []struct {
		val  string
		def  bool
		want bool
	}{
		{"", false, false},
		{"", true, true},
		{"1", false, true},
		{"true", false, true},
		{"TRUE", false, true},
		{" yes ", false, true},
		{"on", false, true},
		{"0", true, false},
		{"false", true, false},
		{"off", true, false},
		{"no", true, false},
		// 非法值：回落 def（既不当 true 也不当 false）
		{"treu", false, false},
		{"treu", true, true},
		{"2", true, true},
	}
	for _, c := range cases {
		t.Setenv("LD_TEST_BOOL", c.val)
		if got := getenvBool("LD_TEST_BOOL", c.def); got != c.want {
			t.Fatalf("getenvBool(%q, %v) = %v，期望 %v", c.val, c.def, got, c.want)
		}
	}
}
