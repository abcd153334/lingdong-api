package releaseupdate

import (
	"context"
	"testing"

	"lingdong-api/internal/model"
)

// TestObserveLatestRejectsRegression 守住"清单回退"这条防线。
//
// 背景：发布清单在 CDN 后面，实测出现过发版后仍连续十几分钟返回旧清单。
// 若把"清单比见过的最高版本旧"当成"已是最新"，管理员既看不到新版本、
// 也看不出异常 —— 回退被伪装成正常，这是 TUF 所说的 rollback attack。
func TestObserveLatestRejectsRegression(t *testing.T) {
	gdb := withDB(t)
	s := New(gdb)
	ctx := context.Background()

	regressed, err := s.ObserveLatest(ctx, "v2.4.1", "commit-241")
	if err != nil || regressed {
		t.Fatalf("首次记录不应判回退：regressed=%v err=%v", regressed, err)
	}

	// 清单回退到旧版本：必须报出来，且**不能**把水位改低。
	regressed, err = s.ObserveLatest(ctx, "v2.3.9", "commit-239")
	if err != nil {
		t.Fatalf("观察失败: %v", err)
	}
	if !regressed {
		t.Fatal("清单版本低于水位时应判定为回退")
	}
	wm, err := s.Watermark(ctx)
	if err != nil {
		t.Fatalf("读水位失败: %v", err)
	}
	if wm.HighestVersion != "v2.4.1" {
		t.Fatalf("水位被回退污染了：%q（应保持 v2.4.1）", wm.HighestVersion)
	}

	// 回到正常：水位前进，且不再报回退。
	regressed, err = s.ObserveLatest(ctx, "v2.5.0", "commit-250")
	if err != nil || regressed {
		t.Fatalf("新版本不应判回退：regressed=%v err=%v", regressed, err)
	}
	if wm, _ := s.Watermark(ctx); wm.HighestVersion != "v2.5.0" {
		t.Fatalf("水位应前进到 v2.5.0，实际 %q", wm.HighestVersion)
	}
}

// TestObserveLatestSameVersionNewCommit 守住"tag 被移动"。
//
// 同版本不同 commit 不是回退（版本号没退），但 commit 必须更新成新的，
// 否则下一次判断"是不是同一份代码"会拿旧提交去比。
func TestObserveLatestSameVersionNewCommit(t *testing.T) {
	gdb := withDB(t)
	s := New(gdb)
	ctx := context.Background()

	if _, err := s.ObserveLatest(ctx, "v2.4.1", "old-commit"); err != nil {
		t.Fatal(err)
	}
	regressed, err := s.ObserveLatest(ctx, "v2.4.1", "new-commit")
	if err != nil {
		t.Fatal(err)
	}
	if regressed {
		t.Fatal("同版本不同 commit 不应判回退")
	}
	if wm, _ := s.Watermark(ctx); wm.HighestCommit != "new-commit" {
		t.Fatalf("commit 应更新为新值，实际 %q", wm.HighestCommit)
	}
}

// TestSubmitCarriesExecutor 守住"任务投给谁"这件事被落库。
//
// 不落库时两个执行器会抢同一批任务（多副本共库、多开发者共库），
// 症状是"在错误的机器上换了代码"，比更新失败严重得多。
func TestSubmitCarriesExecutor(t *testing.T) {
	gdb := withDB(t)
	s := New(gdb)

	in := SubmitInput{
		RequestID: "req-exec-0001", TargetTag: "v9.9.9", FromVersion: "v2.4.1",
		AdminID: 1, Executor: ExecutorDev, TargetHost: "devbox",
	}
	job, err := s.Submit(context.Background(), in)
	if err != nil {
		t.Fatalf("提交失败: %v", err)
	}
	if job.Executor != ExecutorDev || job.TargetHost != "devbox" {
		t.Fatalf("执行器字段没落库：executor=%q host=%q", job.Executor, job.TargetHost)
	}

	// 先让第一条离开"进行中"，否则第二条会被唯一索引挡下（那是另一个用例的事）。
	if err := gdb.Model(&model.ReleaseUpdateJob{}).Where("id = ?", job.ID).
		Update("status", StatusSuccess).Error; err != nil {
		t.Fatalf("复位首条任务失败: %v", err)
	}

	// 旧调用方不传 Executor 时必须归一到 agent，否则存量部署会突然没人执行。
	in2 := SubmitInput{RequestID: "req-exec-0002", TargetTag: "v9.9.8", FromVersion: "v2.4.1", AdminID: 1}
	job2, err := s.Submit(context.Background(), in2)
	if err != nil {
		t.Fatalf("提交失败: %v", err)
	}
	if job2.Executor != ExecutorAgent {
		t.Fatalf("空 executor 应归一为 agent，实际 %q", job2.Executor)
	}
}
