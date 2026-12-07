package upgrader

import (
	"path/filepath"
	"testing"
)

// TestWorktreeDirIsPerJob 守住"同一 tag 的不同任务不复用构建目录"。
//
// 复用目录的后果：上一次超时留下的半成品会让下一次 `worktree add` 直接失败，
// 或者被误删后与另一次构建互相踩踏。带 jobID 是这条路径的唯一隔离手段。
func TestWorktreeDirIsPerJob(t *testing.T) {
	a := worktreeDir(filepath.Join("repo", ".dev"), "v2.9.6", 1)
	b := worktreeDir(filepath.Join("repo", ".dev"), "v2.9.6", 2)
	if a == b {
		t.Fatalf("不同任务复用了同一个构建目录: %q", a)
	}
	if got := filepath.Base(a); got != "v2.9.6-1" {
		t.Fatalf("构建目录名 = %q，期望 v2.9.6-1", got)
	}
}
