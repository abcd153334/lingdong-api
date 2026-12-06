package upgrader

import "testing"

// TestRepoOf 守住"从镜像引用里剥 tag"的边界。
//
// 它会喂给 `docker tag <id> <repo>:<name>`，所以剥错一位就会打出一个不存在的仓库名，
// 而那时的报错是"回滚兜底失败"，与真正的原因（字符串切错）隔了三层。
func TestRepoOf(t *testing.T) {
	cases := []struct{ in, want string }{
		{"lingdong-api-backend:v2.2.6", "lingdong-api-backend"},
		{"ghcr.io/acme/lingdong:v2.2.6", "ghcr.io/acme/lingdong"},
		// registry 带端口：冒号在斜杠之前，不能被当成 tag 分隔符
		{"localhost:5000/lingdong:v2.2.6", "localhost:5000/lingdong"},
		{"localhost:5000/lingdong", "localhost:5000/lingdong"},
		{"lingdong", "lingdong"},
		{"  lingdong-backend:v1  ", "lingdong-backend"},
	}
	for _, c := range cases {
		if got := repoOf(c.in); got != c.want {
			t.Errorf("repoOf(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}
}

// TestShortID 守住 revert-<id> 的形状（docker tag 只接受小写字母数字与 . _ -）。
func TestShortID(t *testing.T) {
	if got := shortID("sha256:0123456789abcdef0123"); got != "0123456789ab" {
		t.Errorf("shortID 取短号错误: %q", got)
	}
	if got := shortID("abcdef"); got != "abcdef" {
		t.Errorf("短 ID 不该被截断: %q", got)
	}
}

// TestVersionMatches 守住健康校验的匹配口径。
//
// 只要其中一种情况漏了，对应的构建方式就会"每次都更新失败"：
// 本地构建的版本常带 `-3-gabc123` 后缀，而注入的 tag 只有 `v2.5.0`。
func TestVersionMatches(t *testing.T) {
	cases := []struct {
		got, want string
		ok        bool
	}{
		{"v2.5.0", "v2.5.0", true},
		{"v2.5.0-3-gabc123", "v2.5.0", true},
		// 反向不成立：目标 v2.5.0-rc1 而实际仍在跑 v2.5.0 时，旧进程必须被判"没换"。
		// 放行这一条会让"确认换过进程"这道闸失效（回滚时尤其危险）。
		{"v2.5.0", "v2.5.0-3-gabc123", false},
		{"v2.5.0", "v2.5.0-rc1", false},
		{"v2.4.9", "v2.5.0", false},
		{"", "v2.5.0", false},
		{"v2.5.0", "", false},
	}
	for _, c := range cases {
		if got := versionMatches(c.got, c.want); got != c.ok {
			t.Errorf("versionMatches(%q,%q) = %v，期望 %v", c.got, c.want, got, c.ok)
		}
	}
}

// TestFormatCmd 守住命令日志的可复现性。
//
// 排障时唯一能复现现场的就是这行日志；含空格的参数不加引号，粘回终端就是另一条命令。
func TestFormatCmd(t *testing.T) {
	got := formatCmd("git", []string{"-C", `C:\Program Files\x`, "status"})
	want := `git -C "C:\Program Files\x" status`
	if got != want {
		t.Errorf("formatCmd = %q，期望 %q", got, want)
	}
}
