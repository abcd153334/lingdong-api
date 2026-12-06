package taskshell_test

import (
	"testing"
	"time"

	"lingdong-api/internal/model"
	"lingdong-api/internal/service/taskshell"
)

// TestTaskFlatDeadlineAt 保证服务端截止时间进入 /v1 任务对象。
//
// 客户端不再用本地常量猜任务寿命：0 表示未设置，非 0 为 Unix 秒。
func TestTaskFlatDeadlineAt(t *testing.T) {
	d := time.Unix(1762322400, 0)
	f := taskshell.FlatOf(&model.Task{PublicID: "task_x", Status: "running", DeadlineAt: &d})
	if f.DeadlineAt != d.Unix() {
		t.Fatalf("deadline_at = %d，期望 %d", f.DeadlineAt, d.Unix())
	}

	none := taskshell.FlatOf(&model.Task{PublicID: "task_y", Status: "running"})
	if none.DeadlineAt != 0 {
		t.Fatalf("未设置时应下发 0，实际 %d", none.DeadlineAt)
	}
}
