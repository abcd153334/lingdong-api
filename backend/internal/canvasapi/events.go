package canvasapi

import (
	"lingdong-api/internal/collab/protocol"
	"lingdong-api/internal/collab/realtime"
)

// EventChat 是 LLM 文本增量事件名（与前端订阅键一致）。
const EventChat = "chat"

// EventAgent 是画布助手事件频道名（与前端订阅键一致）。
const EventAgent = "agent"

// publishCanvasEvent 是画布事件的唯一发布入口（协议 v2：统一 WS 通道帧）。
//
// 路由口径：
//   - chat（LLM 文本增量）→ 用户级流式通道 `user:{uid}:stream`；
//   - 其余频道（含全部 agent 事件）→ 项目任务通道 `project:{pid}:tasks`。
//
// agent 过程/控制/终态统一进入项目任务通道，由客户端按 seq/retired 去重，
// 不再区分“发起人用户流”与“项目任务流”，避免两路乱序与成员缺失。
func publishCanvasEvent(userID uint64, projectID, event string, data any) {
	if projectID == "" && userID == 0 {
		return
	}
	h := realtime.DefaultHub()
	if event == EventChat {
		h.PublishUserStream(userID, map[string]any{"channel": event, "projectId": projectID, "data": data})
		return
	}
	if projectID == "" {
		return
	}
	h.PublishProjectChannel(projectID, protocol.ChannelTasks, map[string]any{
		"event": "canvas_event", "channel": event, "data": data,
	})
}