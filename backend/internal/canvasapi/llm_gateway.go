package canvasapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/canvasjob"
	"lingdong-api/internal/db"
	"lingdong-api/internal/gateway"
	"lingdong-api/internal/middleware"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/sessionkey"
	"lingdong-api/internal/usermodel"
)

// CanvasRunTokenAuth 校验执行节点的 run token（Bearer）。
//
// 为什么单独一组而不是复用用户鉴权：执行节点代表「某个 run」而不是「某个用户会话」，
// 令牌把 uid/pid/run/entry 都钉死，越权面比用户 Cookie 更窄。
// 终态即失效：签发它的作业进入终态后令牌立刻不可用（见 canvasjob.RunTokenActive）。
func CanvasRunTokenAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		secret, err := canvasjob.WorkerSecret()
		if err != nil {
			gateway.FailDef(c, errs.CanvasWorkerUnavailable)
			c.Abort()
			return
		}
		raw := strings.TrimSpace(c.GetHeader("Authorization"))
		token := strings.TrimSpace(strings.TrimPrefix(raw, "Bearer "))
		claims, err := canvasjob.ParseRunToken(secret, token)
		if err != nil {
			gateway.FailDef(c, errs.Unauthorized)
			c.Abort()
			return
		}
		active, activeErr := canvasjob.RunTokenActive(c.Request.Context(), db.DB, claims)
		if activeErr != nil {
			gateway.FailDef(c, errs.Internal)
			c.Abort()
			return
		}
		if !active {
			gateway.FailDef(c, errs.Unauthorized)
			c.Abort()
			return
		}
		c.Set("canvas_run_claims", claims)
		c.Set("user_id", claims.UserID)
		c.Set("project_id", claims.ProjectID)
		actorID := claims.ActorID
		if actorID == 0 {
			actorID = claims.UserID
		}
		c.Set("actor_user_id", actorID)
		c.Set("canvas_operation_id", claims.TaskID)
		c.Next()
	}
}

// RegisterLLMGateway 挂载执行节点专用的 OpenAI 兼容对话入口。
func RegisterLLMGateway(g *gin.RouterGroup) {
	g.POST("/v1/chat/completions", llmChatCompletions)
}

// 本地上限触发 413 时不得复用 errs.RequestTooLarge：其码 request_too_large 命中 pi-ai
// 的上下文溢出正则，会把传输超限误判成 token 溢出并进入无效压缩重试。
const chatPayloadTooLargeCode = "payload_too_large"

func failChatPayloadTooLarge(c *gin.Context) {
	gateway.Fail(c, http.StatusRequestEntityTooLarge, chatPayloadTooLargeCode, "请求内容过大，请压缩或拆分后重试")
}

// llmChatCompletions 把执行节点的对话请求转发到云端 relay。
// 请求体上限统一使用 middleware.MaxChatBodyBytes，与 BodyLimit/relay 同源。
//
// 请求体是标准 OpenAI chat（`model` 传 entryId）；响应原样流式回传，
// 让 pi 运行时无需改动协议。计费/结算完全复用 relay，不在这里记账。
// 自定义模型（BYOK）已整体清退：worker 只能经平台云端模型出网。
//
// 结算口径：每一次模型调用按实际用量结算；
// 作业失败或中止都不重跑、不重复计费，也不为已发生的调用退款 —— previz 禁止自动重跑后
// 「失败即失败」，失败与中止同一口径。
func llmChatCompletions(c *gin.Context) {
	claims, _ := c.Get("canvas_run_claims")
	run, ok := claims.(*canvasjob.RunClaims)
	if !ok || run == nil {
		gateway.FailDef(c, errs.Unauthorized)
		return
	}
	maxBody := int64(middleware.MaxChatBodyBytes)
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, maxBody+1))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			failChatPayloadTooLarge(c)
			return
		}
		gateway.FailDef(c, errs.InvalidParam)
		return
	}
	if int64(len(raw)) > maxBody {
		failChatPayloadTooLarge(c)
		return
	}
	var probe struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(raw, &probe) != nil {
		gateway.FailDef(c, errs.InvalidParam)
		return
	}
	entryID := strings.TrimSpace(probe.Model)
	if entryID == "" {
		entryID = run.EntryID
	}
	if err := run.CheckScope(run.ProjectID, entryID); err != nil {
		gateway.FailDef(c, errs.Forbidden)
		return
	}
	actorID := run.ActorID
	if actorID == 0 {
		actorID = run.UserID
	}
	resolved, err := usermodel.Resolve(c.Request.Context(), actorID, entryID)
	if err != nil {
		failGatewayChatErr(c, err)
		return
	}
	element := contractModel(resolved.Entry.ModelID)
	if element == nil {
		gateway.FailDefMsg(c, errs.UserAIProviderError, "模型契约不存在，请稍后重试")
		return
	}
	if inputType, unsupported := unsupportedGatewayInput(raw, chatInputCaps(element)); unsupported {
		gateway.FailDefMsg(c, errs.InvalidParam, "当前模型配置不支持"+inputType+"输入")
		return
	}
	proxyCloudLLM(c, run.UserID, resolved.Entry.ModelID, raw)
}

// proxyCloudLLM 用会话密钥在进程内跑平台 relay（流式直通）。
// userID 是计费主体（payer）；项目/操作者/操作号从 run claims 写入 gin context 供 relay 记账。
func proxyCloudLLM(c *gin.Context, userID uint64, upstreamModel string, raw []byte) {
	if claims, ok := c.Get("canvas_run_claims"); ok {
		if run, ok := claims.(*canvasjob.RunClaims); ok && run != nil {
			c.Set("project_id", run.ProjectID)
			actorID := run.ActorID
			if actorID == 0 {
				actorID = run.UserID
			}
			c.Set("actor_user_id", actorID)
			c.Set("canvas_operation_id", run.TaskID)
			if run.TaskID != "" && c.GetHeader("X-Request-Id") == "" {
				c.Request.Header.Set("X-Request-Id", run.TaskID)
			}
		}
	}
	key, err := sessionkey.Ensure(c.Request.Context(), userID)
	if err != nil {
		gateway.FailDef(c, errs.Internal)
		return
	}
	var user model.User
	if err := db.DB.WithContext(c.Request.Context()).First(&user, userID).Error; err != nil {
		gateway.FailDef(c, errs.Forbidden)
		return
	}
	body, err := rewriteModel(raw, upstreamModel)
	if err != nil {
		gateway.FailDef(c, errs.InvalidParam)
		return
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	c.Request.ContentLength = int64(len(body))
	c.Request.Header.Set("Content-Type", "application/json")
	relay.SetPreloadedBody(c, body)
	c.Set("api_key_record", key)
	c.Set("user_record", &user)
	c.Set("key_id", key.ID)
	relay.ChatCompletions(c)
}

// rewriteModel 只替换 model 字段，其余保持原始字节（避免数字精度和结构被 map 重排改变）。
func rewriteModel(raw []byte, model string) ([]byte, error) {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	modelJSON, err := json.Marshal(model)
	if err != nil {
		return nil, err
	}
	body["model"] = modelJSON
	return json.Marshal(body)
}

// unsupportedGatewayInput 按模型契约检查消息内容块，返回首个不支持的类型名。
func unsupportedGatewayInput(raw []byte, caps ChatInputCaps) (string, bool) {
	var body struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return "", false
	}
	for _, message := range body.Messages {
		var parts []struct {
			Type string `json:"type"`
		}
		if len(message.Content) == 0 || json.Unmarshal(message.Content, &parts) != nil {
			continue
		}
		for _, part := range parts {
			switch part.Type {
			case "image_url", "image":
				if !caps.Image {
					return "图片", true
				}
			case "input_audio", "audio":
				if !caps.Audio {
					return "音频", true
				}
			case "video_url", "video":
				if !caps.Video {
					return "视频", true
				}
			}
		}
	}
	return "", false
}
