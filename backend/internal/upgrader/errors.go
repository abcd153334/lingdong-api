package upgrader

import (
	"errors"
	"fmt"
)

var (
	// errNoJob 表示调用方没给任务行（编程错误，不是运行时状态）。
	errNoJob = errors.New("upgrader: 缺少任务")
	// ErrNoArtifact 表示 apply 时找不到 prepare 留下的产物。
	ErrNoArtifact = errors.New("upgrader: 没有可用的暂存产物")
	// errNoTag 表示要检出的 tag 为空（数据损坏信号，不是用户输入错误）。
	errNoTag = errors.New("upgrader: 目标版本为空")
	// errNoPID 表示既没注入后端 pid、也反查不到（没法安全地"替换正在运行的进程"）。
	errNoPID = errors.New("upgrader: 不知道后端进程号（用 --backend-pid 指定）")
	// errBadKind 表示执行器种类非法。
	errBadKind = errors.New("upgrader: 执行器种类必须是 dev 或 agent")
	// errNoHostname 表示取不到主机名（心跳表需要一个机器标识）。
	errNoHostname = errors.New("upgrader: 取不到主机名")
	// errUpdaterRunning 表示本机已有另一个执行器持锁。
	// `--once` 不该等它 —— 那是排障/演练用的，静默阻塞 120 秒等于"没有任何反馈"。
	errUpdaterRunning = errors.New("upgrader: 另一个更新执行器正在运行（--once 不等待）")
)

// stageError 是"准备阶段失败"，携带失败码。
//
// 为什么带码而不是让 loop 自己判断类型：两侧的失败原因完全不同（编译失败 vs
// 镜像拉取失败），但落库时必须是同一套失败码。让 Platform 直接给出码，
// loop 就不需要知道任何平台细节。
type stageError struct {
	Code string
	Msg  string
	Err  error
}

func (e *stageError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %v", e.Msg, e.Err)
	}
	return e.Msg
}

func (e *stageError) Unwrap() error { return e.Err }

// switchError 是"切换阶段失败"，携带失败码。
type switchError struct {
	Code string
	Msg  string
	Err  error
}

func (e *switchError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %v", e.Msg, e.Err)
	}
	return e.Msg
}

func (e *switchError) Unwrap() error { return e.Err }

// failStage 构造一个准备阶段失败。
func failStage(code, msg string, err error) error {
	return &stageError{Code: code, Msg: msg, Err: err}
}

// failSwitch 构造一个切换阶段失败。
func failSwitch(code, msg string, err error) error {
	return &switchError{Code: code, Msg: msg, Err: err}
}

// codeOf 从错误里取失败码；没有携带码的错误按 fallback 处理。
//
// 这是"执行器只报事实、失败码只有一套"的落地点：任何新增的失败路径都必须
// 用 failStage/failSwitch 带上 releaseupdate.Code* 常量，而不是在 loop 里
// 按错误文案猜。
func codeOf(err error, fallback string) string {
	var se *stageError
	if errors.As(err, &se) && se.Code != "" {
		return se.Code
	}
	var we *switchError
	if errors.As(err, &we) && we.Code != "" {
		return we.Code
	}
	return fallback
}

// ErrFenced 表示这次写入被拒绝：该行已经被另一个写者落了终态（Sweep 判死、或另一次执行）。
//
// 它必须与"SQL 出错"分开：SQL 出错要重试，而被栅栏挡掉意味着**结论已经定了**，
// 继续跑下去会把真实状态掩盖得更深（曾经的表现：库说"中断"，机器已是新版，
// 期间还顺手做了镜像回收与执行器自升级）。
var errFenced = errors.New("upgrader: 写入被拒绝（任务已被判定为终态）")
