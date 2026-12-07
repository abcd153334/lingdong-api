package releaseupdate

import "time"

// 预算表：这里**不定义数字**，只把"三层超时之间必须成立的不等式"变成可执行的东西。
//
// 为什么不再建一份"所有超时的单一常量表"：
// 三层预算解的是三个不同问题 ——
//
//	exec.CommandContext 的单条命令预算   upgrader/exec.go（git 120s / build 900s / backup 1200s / upgrade 900s / 其余 300s）
//	执行器自己的节拍                     upgrader/platform.go（心跳 10s / 健康 300s / 端口 15s/65s）
//	后端判死阈值                         本包（心跳 90s / 切换 1200s / 停滞 30min）
//
// 把它们塞进一个文件并不会减少真相源，只会破坏内聚（服务层不该管执行器多久发一次心跳）。
// 真正的风险是**它们之间的不等式没有任何人保证**：
// switchTimeout 曾经是 180s，比命令预算 300s 还短 —— 脚本还在正常跑，库已经判
// "切换中断"并写 manual_required，这就是"库说中断、机器已是新版"的来源之一。
//
// 所以这里只导出三个**只读访问器**，配 upgrader/budget_test.go 的断言：
// 数值仍留在各自的语义域里，但任何一处被改动，断言都会失败。
func SwitchTimeout() time.Duration { return switchTimeout }

// HeartbeatTimeout 是"多久没心跳算失联"。
func HeartbeatTimeout() time.Duration { return heartbeatTimeout }

// StallTimeout 是"状态多久没推进算卡死"（心跳仍新鲜）。
func StallTimeout() time.Duration { return stallTimeout }
