package canvasapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/pkg/errs"
)

const worksSSEHeartbeatInterval = 15 * time.Second

// worksSSE 把作品发布/导入的长任务进度以 SSE 写回同一请求；
// 15s 注释心跳避免代理空闲超时；断流即请求 ctx 取消，服务端流程在检查点退出并清理。
type worksSSE struct {
	c      *gin.Context
	mu     sync.Mutex
	stop   chan struct{}
	closed sync.Once
}

func wantsWorksSSE(c *gin.Context) bool {
	return strings.Contains(strings.ToLower(c.GetHeader("Accept")), "text/event-stream")
}

func startWorksSSE(c *gin.Context) *worksSSE {
	h := c.Writer.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)
	c.Writer.Flush()
	s := &worksSSE{c: c, stop: make(chan struct{})}
	go s.heartbeat()
	return s
}

func (s *worksSSE) heartbeat() {
	ticker := time.NewTicker(worksSSEHeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-s.c.Request.Context().Done():
			return
		case <-ticker.C:
			s.mu.Lock()
			rc := http.NewResponseController(s.c.Writer)
			_ = rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
			_, err := fmt.Fprint(s.c.Writer, ": ping\n\n")
			if err == nil {
				err = rc.Flush()
			}
			_ = rc.SetWriteDeadline(time.Time{})
			s.mu.Unlock()
			if err != nil {
				return
			}
		}
	}
}

func (s *worksSSE) close() {
	if s == nil {
		return
	}
	s.closed.Do(func() { close(s.stop) })
}

func (s *worksSSE) write(payload any) bool {
	if s == nil || s.c == nil {
		return true
	}
	if s.c.Request.Context().Err() != nil {
		return false
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rc := http.NewResponseController(s.c.Writer)
	_ = rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
	if _, err := fmt.Fprintf(s.c.Writer, "data: %s\n\n", raw); err != nil {
		return false
	}
	err = rc.Flush()
	_ = rc.SetWriteDeadline(time.Time{})
	return err == nil
}

type worksSSEProgress struct {
	Type       string `json:"type"`
	Phase      string `json:"phase"`
	Percent    int    `json:"percent"`
	BytesDone  int64  `json:"bytesDone"`
	BytesTotal int64  `json:"bytesTotal"`
	FilesDone  *int   `json:"filesDone,omitempty"`
	FilesTotal *int   `json:"filesTotal,omitempty"`
}

func (s *worksSSE) progress(phase string, percent int, bytesDone, bytesTotal int64, filesDone, filesTotal int) bool {
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	msg := worksSSEProgress{
		Type: "progress", Phase: phase, Percent: percent,
		BytesDone: bytesDone, BytesTotal: bytesTotal,
	}
	if filesDone >= 0 {
		v := filesDone
		msg.FilesDone = &v
	}
	if filesTotal >= 0 {
		v := filesTotal
		msg.FilesTotal = &v
	}
	return s.write(msg)
}

func (s *worksSSE) done(fields map[string]any) bool {
	payload := map[string]any{"type": "done"}
	for k, v := range fields {
		payload[k] = v
	}
	return s.write(payload)
}

func (s *worksSSE) fail(def errs.Def) bool {
	return s.write(map[string]any{
		"type": "error", "status": def.HTTP, "error_code": def.Code, "message": def.Message,
	})
}
