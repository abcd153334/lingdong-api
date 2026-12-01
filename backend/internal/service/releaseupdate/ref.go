package releaseupdate

import (
	"errors"
	"fmt"
	"strings"
)

// 回退材料的种类（写进 `release_update_jobs.rollback_kind`）。
const (
	// RollbackKindImage 生产：回退目标是上一版镜像（`rollback_ref` 存镜像引用）。 [agent]
	RollbackKindImage = "image"
	// RollbackKindFile 本地：回退目标是上一版的二进制文件（`rollback_ref` 存 FormatFileRef 的结果）。 [dev]
	RollbackKindFile = "file"
)

// ErrBadRollbackRef 表示 rollback_ref 的形状不对。
//
// 它是**数据损坏信号**，不是用户输入错误：写进去的一方必须用 FormatFileRef，
// 读出来的一方必须用 ParseFileRef。两边各拼各的字符串，就会出现
// "回滚时拿到一个不存在的路径"这种只能在事故现场调试的故障。
var ErrBadRollbackRef = errors.New("releaseupdate: rollback_ref 形状不合法")

// 本地回退点的分隔符。
//
// 选 '#' 而不是 '|' / ':' ：Windows 绝对路径里必然有 ':'（盘符），
// '|' 在部分 shell 与 CSV 语境里是元字符；'#' 在两类路径里都不常见，
// 且解析时**从右往左**取最后一个 '#'，路径里真的含 '#' 也不会截错。
const fileRefSep = "#"

// FormatImageRef 把生产回退点编成一行字符串：`<镜像 ID>#<镜像报告的版本>`。
//
// 为什么不能只记镜像 ID：回滚时要调 `upgrade.sh <tag> --expect-version <版本>`，
// 而健康校验是**严格相等**（healthcheck.sh:83）—— 少了版本这一半，回滚必然
// 卡在"切换成功但校验失败"，也就是把一条能成功的回滚判成 rollback_failed。
//
// 为什么不用当前 tag 当版本：tag 只是名字，镜像里的 `/api/health.version`
// 才是它自报的身份；两者历史上出现过不一致（本地构建带 `-3-gabc` 后缀）。
func FormatImageRef(imageID, version string) string {
	return strings.TrimSpace(imageID) + fileRefSep + strings.TrimSpace(version)
}

// ParseImageRef 解析 FormatImageRef 的结果。
func ParseImageRef(ref string) (imageID, version string, err error) {
	ref = strings.TrimSpace(ref)
	i := strings.LastIndex(ref, fileRefSep)
	if i <= 0 || i == len(ref)-1 {
		return "", "", fmt.Errorf("%w: %q 缺少镜像 ID 或版本", ErrBadRollbackRef, ref)
	}
	imageID = strings.TrimSpace(ref[:i])
	version = strings.TrimSpace(ref[i+1:])
	if imageID == "" || strings.Contains(imageID, fileRefSep) {
		return "", "", fmt.Errorf("%w: %q 的镜像 ID 为空或含分隔符", ErrBadRollbackRef, ref)
	}
	if version == "" || strings.ContainsAny(version, " \t"+fileRefSep) {
		return "", "", fmt.Errorf("%w: %q 的版本 %q 不合法", ErrBadRollbackRef, ref, version)
	}
	return imageID, version, nil
}

// FormatFileRef 把本地回退点编成一行字符串：`<二进制绝对路径>#<源码 commit>`。
//
// 为什么两者必须成对：只记路径，回滚后仓库还停在目标版本，"跑的二进制"与
// "磁盘上的源码"对不上；只记 commit，无法把旧二进制放回原位（它就是被换掉的那个）。
func FormatFileRef(path, commit string) string {
	return strings.TrimSpace(path) + fileRefSep + strings.TrimSpace(commit)
}

// ParseFileRef 解析 FormatFileRef 的结果。
//
// 返回值 path 可能不存在（用户手工删了备份），这是调用方要处理的情况，
// 不是本函数能判定的 —— 这里只保证"形状对"。
func ParseFileRef(ref string) (path, commit string, err error) {
	ref = strings.TrimSpace(ref)
	i := strings.LastIndex(ref, fileRefSep)
	if i <= 0 || i == len(ref)-1 {
		return "", "", fmt.Errorf("%w: %q 缺少路径或 commit", ErrBadRollbackRef, ref)
	}
	path = strings.TrimSpace(ref[:i])
	commit = strings.TrimSpace(ref[i+1:])
	if path == "" {
		return "", "", fmt.Errorf("%w: %q 的路径为空", ErrBadRollbackRef, ref)
	}
	if !validCommit(commit) {
		return "", "", fmt.Errorf("%w: %q 的 commit %q 不是 7-40 位十六进制", ErrBadRollbackRef, ref, commit)
	}
	return path, commit, nil
}

// validCommit 校验提交号形状（与 releasecheck 的 commitRe 同口径，但不跨包引用：
// 那个常量未导出，而这里只需要一个形状判断，不值得为它开一个导出 API）。
func validCommit(s string) bool {
	if len(s) < 7 || len(s) > 40 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
		case c >= 'a' && c <= 'f':
		case c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}
