package canvasapi

import (
	"lingdong-api/internal/collab/protocol"
	"lingdong-api/internal/collab/realtime"
)

// EventChat 是 LLM 文本增量事件名（与前端订阅键一致）。
const EventChat = "chat"

// publishCanvasEvent 是画布事件的唯一发布入口（协议 v2：统一 WS 通道帧）。
//
// 路由口径：
//   - chat（LLM 文本增量）→ 用户级流式通道 `user:{uid}:stream`；
//   - 其余（agent/previz/ffmpeg/localModel/media）→ 项目任务通道 `project:{pid}:tasks`。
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
