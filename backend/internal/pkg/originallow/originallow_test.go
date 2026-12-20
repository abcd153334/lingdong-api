package originallow

import "testing"

func TestValidateList(t *testing.T) {
	got, err := ValidateList(" https://app.example.com , https://admin.example.com ")
	if err != nil {
		t.Fatalf("合法列表不应报错: %v", err)
	}
	if len(got) != 2 || got[0] != "https://app.example.com" || got[1] != "https://admin.example.com" {
		t.Fatalf("归一结果不符: %#v", got)
	}
	// 尾斜杠归一为 origin（不拒绝），避免运营填 https://app.example.com/ 启动失败。
	if got, err := ValidateList("https://app.example.com/"); err != nil || len(got) != 1 || got[0] != "https://app.example.com" {
		t.Fatalf("尾斜杠应归一为 origin: %#v, err=%v", got, err)
	}
	for _, bad := range []string{
		"*",
		"https://app.example.com/path",
		"https://app.example.com?x=1",
		"ftp://app.example.com",
		"https://app.example.com, , https://b.example.com",
	} {
		if _, err := ValidateList(bad); err == nil {
			t.Errorf("非法列表 %q 应报错", bad)
		}
	}
}

func TestAllowed(t *testing.T) {
	list := "https://app.example.com,https://admin.example.com"
	if !Allowed(list, "https://app.example.com") {
		t.Fatal("白名单 origin 应允许")
	}
	if Allowed(list, "https://evil.example.com") {
		t.Fatal("非白名单 origin 必须拒绝")
	}
	if Allowed(list, "https://app.example.com/path") {
		t.Fatal("带路径的 origin 必须拒绝")
	}
	if Allowed("", "https://app.example.com") {
		t.Fatal("空白名单必须拒绝")
	}
}
