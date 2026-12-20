package canvasapi

import (
	"encoding/json"
	"strings"
	"testing"

	"lingdong-api/internal/model"
	"lingdong-api/internal/service/taskshell"
)

// 幂等键必须 ≤ 64：`canvas:<26 位项目号>:<36 位 UUID>` 是 70，曾导致视频/音乐 100% 400。
func TestCanvasIdempotencyKeyWithinLimit(t *testing.T) {
	const projectID = "01J8Z6Q8Y9K3M4N5P6R7S8T9V0" // 26 位项目号（ULID）
	const taskID = "3f2b8c1e-9a4d-4e6f-8b2c-1d0e9f8a7b6c"
	key := canvasIdempotencyKey(projectID, taskID)
	if !strings.HasPrefix(key, "canvas:") {
		t.Fatalf("幂等键前缀不符：%q", key)
	}
	if len(key) > 64 {
		t.Fatalf("幂等键 %d 字符，超过平台 64 上限：%q", len(key), key)
	}
	if key != canvasIdempotencyKey(projectID, taskID) {
		t.Fatal("同输入必须得到稳定幂等键（重试语义）")
	}
	if key == canvasIdempotencyKey("01J8Z6Q8Y9K3M4N5P6R7S8T9V1", taskID) {
		t.Fatal("不同项目号应生成不同幂等键（避免复制画布跨项目撞键）")
	}
	if strings.Contains(key, projectID) {
		t.Fatal("幂等键不应包含完整项目号（会再次超长）")
	}
}

// 受理回执是扁平结构；旧实现按 {data:{id}} 解析会永远拿不到任务号。
func TestCanvasTaskAckID(t *testing.T) {
	row := &model.Task{PublicID: "task_abc123"}
	cases := map[string]any{
		"视频受理回执": taskshell.AckOf(row),
		"音乐平铺回执": taskshell.FlatOf(row),
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			got, err := canvasTaskAckID(raw)
			if err != nil || got != row.PublicID {
				t.Fatalf("回执解析 = %q, %v；期望 %q", got, err, row.PublicID)
			}
		})
	}
	if _, err := canvasTaskAckID([]byte(`{}`)); err == nil {
		t.Fatal("缺少 id/task_id 必须报错")
	}
	if _, err := canvasTaskAckID([]byte(`not-json`)); err == nil {
		t.Fatal("坏响应体必须报错")
	}
}
