package canvasapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/controller"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/relay"
)

// invokeInProcessCtx 走同步媒体入口并把响应体取回来（图片/语音）。
//
// 执行器没有 gin 上下文：这里用入队时保存的 ClientIP 重建审计上下文，
// 并显式注入 controller 依赖的 api_key_record / user_record。
func invokeInProcessCtx(ctx context.Context, uid uint64, clientIP, requestID string, key *model.APIKey, kind string, body map[string]any) ([]byte, string, error) {
	var user model.User
	if err := db.DB.WithContext(ctx).First(&user, uid).Error; err != nil {
		return nil, "", err
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, "", err
	}
	rec := httptest.NewRecorder()
	inner, _ := gin.CreateTestContext(rec)
	inner.Request = &http.Request{
		Method: http.MethodPost,
		Header: http.Header{},
		Body:   io.NopCloser(bytes.NewReader(raw)), ContentLength: int64(len(raw)),
		RemoteAddr: clientIP, URL: &url.URL{Path: "/"},
	}
	inner.Request.Header.Set("Content-Type", "application/json")
	inner.Request.Header.Set("X-Request-Id", "canvas-"+requestID)
	inner.Set("api_key_record", key)
	inner.Set("user_record", &user)
	inner.Set("user_id", uid)
	inner.Set("key_id", key.ID)
	switch kind {
	case "image":
		controller.ImagesCreate(inner)
	case "tts":
		relay.AudioSpeech(inner)
	default:
		return nil, "", errs.InvalidParam
	}
	if rec.Code >= http.StatusBadRequest {
		return nil, "", &upstreamError{status: rec.Code, message: upstreamMessage(rec.Body.Bytes())}
	}
	mime := strings.TrimSpace(strings.Split(rec.Header().Get("Content-Type"), ";")[0])
	return rec.Body.Bytes(), mime, nil
}

// canvasIdempotencyKey 生成平台异步入口的幂等键。
//
// 上限是 `tasks.idempotency_key` 的 64 字符：`canvas:<26 位项目号>:<36 位 UUID>` 正好 70，
// 会在 task.Submit 的入参校验处直接 400（2026-12-13 实测）。项目号用 8 位哈希保留隔离性，
// 键长固定为 7+8+1+36=52；画布 taskId 重试时不变，幂等语义不变。
func canvasIdempotencyKey(projectID, clientTaskID string) string {
	sum := sha256.Sum256([]byte(projectID))
	return "canvas:" + hex.EncodeToString(sum[:4]) + ":" + strings.TrimSpace(clientTaskID)
}

// canvasTaskAckID 解析平台异步媒体入口的受理回执。
//
// 回执是 `taskshell.AckOf` / `FlatOf` 的**扁平**结构（id/task_id 在顶层），
// 不是管理台的 {code,message,data} 信封；按 data.id 读会永远拿到空串，
// 表现为「平台已建单，画布却报媒体入口未返回任务号」。
func canvasTaskAckID(body []byte) (string, error) {
	var ack struct {
		ID     string `json:"id"`
		TaskID string `json:"task_id"`
	}
	if err := json.Unmarshal(body, &ack); err != nil {
		return "", errs.Internal
	}
	if ack.ID != "" {
		return ack.ID, nil
	}
	if ack.TaskID != "" {
		return ack.TaskID, nil
	}
	return "", fmt.Errorf("媒体入口未返回任务号")
}

// submitCanvasTaskCtx 进程内调用平台媒体入口（与公开 API 完全同一条链路）。
//
// 幂等：把画布 taskId（带项目哈希前缀）作为 Idempotency-Key，重复提交直接命中平台唯一索引。
func submitCanvasTaskCtx(ctx context.Context, uid uint64, pid, clientTaskID, clientIP string, key *model.APIKey, kind string, body map[string]any) (string, error) {
	var user model.User
	if err := db.DB.WithContext(ctx).First(&user, uid).Error; err != nil {
		return "", err
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	rec := httptest.NewRecorder()
	inner, _ := gin.CreateTestContext(rec)
	inner.Request = &http.Request{
		Method: http.MethodPost,
		Header: http.Header{},
		Body:   io.NopCloser(bytes.NewReader(raw)), ContentLength: int64(len(raw)),
		RemoteAddr: clientIP, URL: &url.URL{Path: "/"},
	}
	inner.Request.Header.Set("Content-Type", "application/json")
	inner.Request.Header.Set("Idempotency-Key", canvasIdempotencyKey(pid, clientTaskID))
	inner.Request.Header.Set("X-Request-Id", "canvas-"+clientTaskID)
	inner.Set("api_key_record", key)
	inner.Set("user_record", &user)
	inner.Set("user_id", uid)
	inner.Set("key_id", key.ID)
	switch kind {
	case "video":
		controller.VideoCreate(inner)
	case "music":
		controller.MusicCreate(inner)
	default:
		return "", errs.InvalidParam
	}
	if rec.Code >= http.StatusBadRequest {
		return "", &upstreamError{status: rec.Code, message: upstreamMessage(rec.Body.Bytes())}
	}
	return canvasTaskAckID(rec.Body.Bytes())
}
