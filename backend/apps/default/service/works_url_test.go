package service

import "testing"

func TestWorksPathBase(t *testing.T) {
	if got := coverPathOf("default", "w1"); got != "/api/apps/default/works/w1/assets/cover" {
		t.Fatalf("无 base 应保持相对路径: %q", got)
	}
	if got := coverPathOf("default", "w1", "https://api.example.com"); got != "https://api.example.com/api/apps/default/works/w1/assets/cover" {
		t.Fatalf("有 base 应拼绝对地址: %q", got)
	}
	if got := videoPathOf("default", "w1", "https://api.example.com/"); got != "https://api.example.com/api/apps/default/works/w1/assets/video" {
		t.Fatalf("base 尾斜杠应归一: %q", got)
	}
}
