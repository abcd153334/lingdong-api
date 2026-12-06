package releaseupdate

import (
	"errors"
	"strings"
	"testing"
)

// TestFileRefRoundTrip 守住"写进去的能原样读出来"。
func TestFileRefRoundTrip(t *testing.T) {
	cases := []struct{ path, commit string }{
		{`C:\xm\lingdong-api\.dev\bin\lingdong-api.exe`, "c4078a5"},
		{`/opt/lingdong/updater/lingdong-api`, "0123456789abcdef0123456789abcdef01234567"},
		// 路径含 '#'：解析必须从右往左切，否则会把目录名截断。
		{`/tmp/a#b/lingdong-api`, "abcdef0"},
	}
	for _, c := range cases {
		ref := FormatFileRef(c.path, c.commit)
		gotPath, gotCommit, err := ParseFileRef(ref)
		if err != nil {
			t.Fatalf("ParseFileRef(%q) 报错: %v", ref, err)
		}
		if gotPath != c.path || gotCommit != c.commit {
			t.Fatalf("往返不一致：写成 %q/%q，读回 %q/%q", c.path, c.commit, gotPath, gotCommit)
		}
	}
}

// TestParseFileRefRejects 守住"形状不对就报错，而不是返回半截路径"。
//
// 返回半截路径的后果：回滚会去 rename 一个不存在的文件，然后在最不该失败的时刻失败。
func TestParseFileRefRejects(t *testing.T) {
	bad := []string{
		"",                                  // 空
		"   ",                               // 全空白
		"/tmp/x",                            // 没有分隔符
		"#abcdef0",                          // 路径为空
		"/tmp/x#",                           // commit 为空
		"/tmp/x#abc",                        // commit 太短
		"/tmp/x#" + strings.Repeat("z", 8),  // 非十六进制
		"/tmp/x#" + strings.Repeat("a", 41), // 太长
	}
	for _, s := range bad {
		if _, _, err := ParseFileRef(s); err == nil {
			t.Errorf("ParseFileRef(%q) 应该报错但没有", s)
		} else if !errors.Is(err, ErrBadRollbackRef) {
			t.Errorf("ParseFileRef(%q) 的错误应可被 errors.Is(ErrBadRollbackRef) 识别，实际: %v", s, err)
		}
	}
}

// TestImageRefRoundTrip 守住生产回退点的成对语义：镜像 ID + 它自报的版本。
//
// 反例（只记 ID）会让回滚卡在 `healthcheck.sh --expect-version` 的严格相等比较上，
// 于是"切换其实成功了"被记成 rollback_failed。
func TestImageRefRoundTrip(t *testing.T) {
	id := "sha256:" + strings.Repeat("a", 64)
	for _, version := range []string{"v2.2.6", "v2.5.0-3-gabc123", "local-20261128"} {
		ref := FormatImageRef(id, version)
		gotID, gotVer, err := ParseImageRef(ref)
		if err != nil {
			t.Fatalf("ParseImageRef(%q) 报错: %v", ref, err)
		}
		if gotID != id || gotVer != version {
			t.Fatalf("往返不一致：写成 %q/%q，读回 %q/%q", id, version, gotID, gotVer)
		}
	}
}

// TestParseImageRefRejects 守住"形状不对就报错"。
func TestParseImageRefRejects(t *testing.T) {
	bad := []string{
		"",
		"sha256:" + strings.Repeat("a", 64), // 没有分隔符
		"#v2.2.6",                           // 镜像 ID 为空
		"sha256:abc#",                       // 版本为空
		"sha256:abc#v2 .2.6",                // 版本含空白
		"sha256:abc#v2#2.6",                 // 版本里又出现分隔符
	}
	for _, s := range bad {
		if _, _, err := ParseImageRef(s); err == nil {
			t.Errorf("ParseImageRef(%q) 应该报错但没有", s)
		} else if !errors.Is(err, ErrBadRollbackRef) {
			t.Errorf("ParseImageRef(%q) 的错误应可被 errors.Is(ErrBadRollbackRef) 识别，实际: %v", s, err)
		}
	}
}

// TestFileRefTrimsSpaces 守住"两侧空白不该变成路径的一部分"。
//
// 上游从 DB 读出来的值可能带换行（psql 输出、手工 UPDATE），
// 不清掉的话 rename 会指向一个带 '\n' 的文件名 —— 报错信息还看不出来。
func TestFileRefTrimsSpaces(t *testing.T) {
	path, commit, err := ParseFileRef("  /tmp/x#abcdef0\n")
	if err != nil {
		t.Fatalf("不该报错: %v", err)
	}
	if path != "/tmp/x" || commit != "abcdef0" {
		t.Fatalf("空白未清理: %q / %q", path, commit)
	}
}
