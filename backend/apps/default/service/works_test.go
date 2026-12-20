package service

import "testing"

func TestStatusWireMapping(t *testing.T) {
	cases := map[int]string{0: "draft", 1: "pending", 2: "approved", 3: "rejected", 4: "offline", 99: "draft"}
	for status, want := range cases {
		if got := StatusWire(status); got != want {
			t.Fatalf("StatusWire(%d) = %q，期望 %q", status, got, want)
		}
	}
	for _, wire := range []string{"approved", "rejected", "offline"} {
		if _, ok := WireStatus(wire); !ok {
			t.Fatalf("WireStatus(%q) 应可识别", wire)
		}
	}
	for _, wire := range []string{"draft", "pending", "", "APPROVED"} {
		if _, ok := WireStatus(wire); ok {
			t.Fatalf("WireStatus(%q) 不应可识别", wire)
		}
	}
}

func TestLimitsDeriveExts(t *testing.T) {
	limits := Limits()
	if len(limits.AllowedCoverExts) == 0 || len(limits.AllowedVideoExts) == 0 {
		t.Fatal("封面/视频扩展名必须来自 uploads 配置，不能为空")
	}
	// 出厂配置含 png 与 mp4；这里只锁定「派生」行为，不把整份清单写死（配置可改）。
	if !contains(limits.AllowedCoverExts, "png") {
		t.Fatalf("封面扩展名缺少 png: %v", limits.AllowedCoverExts)
	}
	if !contains(limits.AllowedVideoExts, "mp4") {
		t.Fatalf("视频扩展名缺少 mp4: %v", limits.AllowedVideoExts)
	}
}

func TestAllottedExt(t *testing.T) {
	if !allottedExt("project", "zip") {
		t.Fatal("项目包只接受 zip")
	}
	if allottedExt("project", "exe") {
		t.Fatal("项目包不接受 zip 之外的扩展名")
	}
	if allottedExt("cover", "exe") {
		t.Fatal("封面不接受非图片扩展名")
	}
}

func TestCategoriesHaveNames(t *testing.T) {
	categories := Categories()
	if len(categories) == 0 {
		t.Fatal("分类不能为空")
	}
	for _, c := range categories {
		if c.ID == "" || c.Name == "" {
			t.Fatalf("分类项缺少 id/name: %+v", c)
		}
	}
	if !validCategory(categories[0].ID) {
		t.Fatal("validCategory 对内置分类应返回 true")
	}
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}
