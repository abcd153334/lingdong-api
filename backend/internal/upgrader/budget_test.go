package upgrader

import (
	"testing"
	"time"

	"lingdong-api/internal/service/releaseupdate"
)

// TestBudgetInvariants 锁住三层超时之间**必须成立**的不等式。
//
// 这些关系以前只写在注释里。于是出现过：判死阈值 180s < 单条命令预算 300s，
// upgrade.sh 还在正常跑（备份 + compose + 健康检查最坏约 240s），后端已经判
// "切换中断"并写 manual_required —— 用户看到的是"库说失败、机器已升级"。
//
// 注释不会失败，断言会。改任何一处超时都要先让这些不等式继续成立。
func TestBudgetInvariants(t *testing.T) {
	// 1) 判死必须晚于一条命令跑完。否则脚本还在预算内，库里已经宣布中断。
	if got, want := releaseupdate.SwitchTimeout(), upgradeTimeout; got <= want {
		t.Fatalf("判死阈值(%s) 必须大于 upgrade 命令预算(%s)：否则脚本仍在跑，库已判中断", got, want)
	}
	// upgrade 预算必须覆盖：短排空(120s) + 脚本健康等待 + 备份/compose 余量。
	// 自动更新路径传 --no-health，但 ld.sh/手工路径仍会在脚本内等待。
	if min := 120*time.Second + healthTimeout + 300*time.Second; upgradeTimeout < min {
		t.Fatalf("upgrade 预算(%s) 覆盖不了排空+健康等待+余量(%s)", upgradeTimeout, min)
	}

	// 2) 心跳判死必须能容忍连续丢包。1 次抖动就判死等于没有容错。
	if got, want := releaseupdate.HeartbeatTimeout(), 3*heartbeatEvery; got <= want {
		t.Fatalf("心跳判死(%s) 必须大于 3 个心跳间隔(%s)", got, want)
	}

	// 3) 健康检查预算必须在 upgrade 命令预算之内，否则命令先超时、健康结论永远拿不到。
	if healthTimeout >= upgradeTimeout {
		t.Fatalf("健康检查预算(%s) 必须小于 upgrade 命令预算(%s)", healthTimeout, upgradeTimeout)
	}

	// 4) 等端口释放同样必须在命令预算之内。
	if portFreeTimeout() >= defaultTimeout {
		t.Fatalf("端口释放预算(%s) 必须小于命令预算(%s)", portFreeTimeout(), defaultTimeout)
	}

	// 5) 停滞判定用的窗口必须比心跳判死宽松：心跳还新鲜时才轮到"没进展"这条规则。
	if releaseupdate.StallTimeout() <= releaseupdate.SwitchTimeout() {
		t.Fatalf("停滞判定(%s) 必须大于切换判死(%s)：先认定进程失联，再认定它卡住",
			releaseupdate.StallTimeout(), releaseupdate.SwitchTimeout())
	}

	// 6) 停滞窗口必须晚于**任何**单条命令/单阶段预算 + 余量。
	// 否则一条正常的长命令（大库备份 / 冷编译）会被误判成"卡住"。
	for _, c := range []struct {
		name   string
		budget time.Duration
	}{
		{"go build", buildTimeout},
		{"backup.sh", backupTimeout},
		{"upgrade.sh", upgradeTimeout},
	} {
		if releaseupdate.StallTimeout() <= c.budget+5*time.Minute {
			t.Fatalf("停滞判定(%s) 必须大于 %s 预算(%s) + 5m：否则正常长命令会被判卡死",
				releaseupdate.StallTimeout(), c.name, c.budget)
		}
	}
}
