package canvasapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/sessionkey"
	"lingdong-api/internal/usermodel"
)

// chatRequestIDRE 限制客户端请求号字符集与长度（操作号 "chat:<requestId>" 需落在 64 列宽内）。
var chatRequestIDRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,56}$`)

// canvasChatInput 是 `CanvasAiApi.generate` 的服务端入参。
//
// EntryID 可选：桌面/Web 都只保证 providerId+modelId，契约明确「entryId 存在时优先」。
type canvasChatInput struct {
	RequestID    string                `json:"requestId"`
	EntryID      string                `json:"entryId"`
	ProviderID   string                `json:"providerId"`
	ModelID      string                `json:"modelId"`
	Prompt       string                `json:"prompt"`
	SystemPrompt string                `json:"systemPrompt"`
	References   []canvasChatReference `json:"references"`
}

// canvasChatReference 是渲染层 `NodeAiReference` 的服务端投影。
// value 对 STRING 是字符串，对媒体/文件是 `{url,mimeType}`（url 为画布工作区相对路径）。
type canvasChatReference struct {
	DataType string          `json:"dataType"`
	Value    json.RawMessage `json:"value"`
}

func (r canvasChatReference) text() (string, error) {
	var text string
	if json.Unmarshal(r.Value, &text) != nil {
		return "", errors.New("文本引用格式无效")
	}
	return text, nil
}

func (r canvasChatReference) fileRef() (string, string, error) {
	var value struct {
		URL      string `json:"url"`
		MimeType string `json:"mimeType"`
	}
	if json.Unmarshal(r.Value, &value) != nil || strings.TrimSpace(value.URL) == "" {
		return "", "", errors.New("引用内容无效，请重新连接或生成引用节点")
	}
	return value.URL, value.MimeType, nil
}

// chatCancels 是 requestId → cancel 的进程内注册表。
//
// 为什么进程内：取消是「同一标签页的同一个请求」，跨实例取消需要总线；
// 聊天取消只在发起实例上生效，断线由响应体/重发兜底。
var chatCancels sync.Map // key: "uid:requestId" → context.CancelFunc

func chatCancelKey(uid uint64, requestID string) string {
	return fmt.Sprintf("%d:%s", uid, requestID)
}

// chat POST /api/canvas/projects/:pid/chat —— 画布 LLM 节点生成。
//
// 只走云端模型：内部复用平台 relay 管线（定价/选路/冻结/结算），浏览器拿不到密钥。
// 自定义模型（BYOK）已整体清退。
//
// 流式：SSE 只承载增量（契约 `NodeAiEvent` 只有 text/reasoning delta），
// 终局正文放 HTTP 响应体（`partial` 表示上游中断、已按已收结算）。
func chat(c *gin.Context) {
	actorID := c.GetUint64("user_id")
	projectID := c.Param("pid")
	acc, ok := projectAccess(c, projectID, acl.CapRead)
	if !ok {
		return
	}
	decision, ok := authorizeProjectGeneration(c, acc)
	if !ok {
		return
	}
	payerID := decision.PayerUserID
	var input canvasChatInput
	if !jsonBody(c, &input) {
		return
	}
	// 操作号由服务端校验/生成：避免不可信客户端字符串污染配额去重与审计。
	requestID := strings.TrimSpace(input.RequestID)
	if !chatRequestIDRE.MatchString(requestID) {
		requestID = ulid.New()
	}
	input.RequestID = requestID
	operationID := "chat:" + requestID
	// 配额准入锁：覆盖「同 requestId 幂等检查 → 配额校验 → relay 冻结建 pending usage」。
	// 冻结完成后由 relay.WithAfterFreeze 立即释放，不覆盖上游生成耗时。
	quotaRelease, lockErr := acquireChatQuotaLock(c.Request.Context(), projectID)
	if lockErr != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	defer quotaRelease()
	exists, existsErr := chatOperationActive(c.Request.Context(), projectID, actorID, operationID)
	if existsErr != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if exists {
		response.FailDef(c, errs.IdempotentReplay.WithMessage("相同 requestId 的请求已受理，本次未重复调用模型"))
		return
	}
	// 软金额上限：请求前检查已发生金额/次数，超限立即拒绝；单次在途由结算记账。
	if !checkGenerationQuota(c, acc, decision, 1, 0) {
		return
	}
	resolved, err := resolveChatEntry(c.Request.Context(), actorID, input)
	if err != nil {
		failChatErr(c, err)
		return
	}

	stream := &chatStream{
		requestID: requestID,
		userID:    actorID,
		projectID: projectID,
		modelID:   chatLogModelOf(resolved.Entry),
		startedAt: time.Now(),
	}
	element := contractModel(resolved.Entry.ModelID)
	if element == nil {
		response.FailDefMsg(c, errs.UserAIProviderError, "模型契约不存在，请稍后重试")
		return
	}
	parts, err := resolveCanvasRefs(c.Request.Context(), actorID, projectID, siteBaseOf(c), input.References)
	if err != nil {
		response.FailDefMsg(c, errs.InvalidParam, err.Error())
		return
	}
	content, err := buildChatContent(c.Request.Context(), chatInputCaps(element), parts)
	if err != nil {
		response.FailDefMsg(c, errs.InvalidParam, err.Error())
		return
	}
	body, err := buildChatBody(resolved.Entry, input, content)
	if err != nil {
		response.FailDefMsg(c, errs.InvalidParam, err.Error())
		return
	}

	baseCtx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()
	// relay 完成 Freeze（pending usage 已落库）后回调释放 quotaRelease；
	// defer quotaRelease 兜底失败/提前返回路径，sync.Once 保证只释放一次。
	ctx := relay.WithAfterFreeze(baseCtx, quotaRelease)
	if input.RequestID != "" {
		key := chatCancelKey(actorID, input.RequestID)
		chatCancels.Store(key, cancel)
		defer chatCancels.Delete(key)
	}

	runCloudChatStream(ctx, c, payerID, actorID, operationID, requestID, body, stream)
	if stream.idemReplay {
		response.FailDef(c, errs.IdempotentReplay.WithMessage("相同 requestId 的请求已受理，本次未重复调用模型"))
		return
	}
	finishChat(c, stream)
}

// acquireChatQuotaLock 取得项目级会话 advisory lock，返回幂等释放函数。
// 必须使用独立连接：advisory lock 属于连接会话，不能借连接池中随事务归还的连接。
func acquireChatQuotaLock(ctx context.Context, projectID string) (func(), error) {
	sqlDB, err := db.DB.DB()
	if err != nil {
		return nil, err
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return nil, err
	}
	key := "canvas_quota:" + projectID
	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock(hashtext($1))", key); err != nil {
		_ = conn.Close()
		return nil, err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			_, _ = conn.ExecContext(context.Background(), "SELECT pg_advisory_unlock(hashtext($1))", key)
			_ = conn.Close()
		})
	}, nil
}

// chatOperationActive 判断同一操作号是否已有 pending/settled 用量（处理中或已受理）。
func chatOperationActive(ctx context.Context, projectID string, actorID uint64, operationID string) (bool, error) {
	var n int64
	err := db.DB.WithContext(ctx).Model(&model.Usage{}).
		Where("project_id = ? AND actor_user_id = ? AND canvas_operation_id = ? AND status IN ?",
			projectID, actorID, operationID, []string{"pending", "settled"}).
		Limit(1).Count(&n).Error
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// resolveChatEntry 按 entryId 优先、否则 providerId+modelId 反查。
//
// 自定义模型（BYOK）已整体清退：只接受平台云端模型。非云端条目直接拒绝，
// 而不是静默改走云端 —— 同一 modelId 往往同时存在于云端契约与自有渠道，
// 静默切换会换模型、换计费方，用户看到的参数与结果完全对不上。
func resolveChatEntry(ctx context.Context, userID uint64, input canvasChatInput) (*usermodel.Resolved, error) {
	var (
		resolved *usermodel.Resolved
		err      error
	)
	entryID := strings.TrimSpace(input.EntryID)
	if entryID != "" {
		resolved, err = usermodel.Resolve(ctx, userID, entryID)
	} else {
		resolved, err = usermodel.ResolveByProviderModel(ctx, userID, input.ProviderID, input.ModelID)
	}
	if err != nil {
		// 选中的是已清退的自定义模型：与「模型未找到」分开，回同一个错误码（前端同名）。
		if usermodel.IsRetiredEntry(ctx, userID, entryID) {
			return nil, errs.CustomModelRetired
		}
		return nil, err
	}
	if resolved == nil || !resolved.IsCloud {
		return nil, errs.CustomModelRetired
	}
	return resolved, nil
}

// cancelChat POST /api/canvas/projects/:pid/chat/:requestId/cancel
func cancelChat(c *gin.Context) {
	uid := c.GetUint64("user_id")
	key := chatCancelKey(uid, c.Param("requestId"))
	if cancel, ok := chatCancels.Load(key); ok {
		cancel.(context.CancelFunc)()
	}
	response.OK(c, gin.H{"ok": true})
}

// buildChatBody 把画布语义入参翻译成 OpenAI chat 请求体（流式）。
//
// content 为空时 user.content 保持字符串（与旧行为逐字一致）；有 content parts 时
// 使用 `[{type:"text"}, ...]` 数组形状。历史兼容点在调用方，不在这里猜。
func buildChatBody(entry usermodel.ModelEntry, input canvasChatInput, content []any) ([]byte, error) {
	prompt := strings.TrimSpace(input.Prompt)
	if prompt == "" && len(content) == 0 {
		return nil, errors.New("提示词为空")
	}
	messages := make([]map[string]any, 0, 2)
	if system := strings.TrimSpace(input.SystemPrompt); system != "" {
		messages = append(messages, map[string]any{"role": "system", "content": system})
	}
	var userContent any
	if len(content) == 0 {
		userContent = prompt
	} else {
		blocks := make([]any, 0, len(content)+1)
		if prompt != "" {
			blocks = append(blocks, map[string]any{"type": "text", "text": prompt})
		}
		blocks = append(blocks, content...)
		userContent = blocks
	}
	messages = append(messages, map[string]any{"role": "user", "content": userContent})
	body := map[string]any{
		"model":    upstreamModelOf(entry),
		"messages": messages,
		// 始终请求流式：终局正文由服务端聚合，SSE 增量实时下发。
		"stream": true,
	}
	// 自定义模型（BYOK）已清退：云端条目不带用户参数，请求体只由契约与入参决定。
	return json.Marshal(body)
}

// upstreamModelOf 取请求体里的 model 值：云端用平台模型 id。
func upstreamModelOf(entry usermodel.ModelEntry) string {
	return strings.TrimSpace(entry.ModelID)
}

/* ------------------------------------------------------------ 流式收集 */

// chatStream 聚合流式结果并下发 SSE 增量。
type chatStream struct {
	requestID string
	userID    uint64
	projectID string
	modelID   string
	startedAt time.Time

	mu        sync.Mutex
	text      strings.Builder
	reasoning strings.Builder
	frames    int
	done      bool
	cancelled bool
	// idemReplay 表示 relay 因 Idempotency-Key 重复返回 409，本次未调用上游。
	idemReplay bool
	// onDelta 是顶部对话的 SSE 出口；画布对话为 nil（走 publishCanvasEvent）。
	onDelta func(kind, delta string)
}

// consume 解析一个上游数据帧（OpenAI chunk），同时累积与下发。
func (s *chatStream) consume(data []byte) {
	var chunk struct {
		Choices []struct {
			Delta struct {
				Content   string `json:"content"`
				Reasoning string `json:"reasoning_content"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if json.Unmarshal(data, &chunk) != nil || len(chunk.Choices) == 0 {
		return
	}
	d := chunk.Choices[0].Delta
	s.mu.Lock()
	if d.Content != "" {
		s.text.WriteString(d.Content)
	}
	if d.Reasoning != "" {
		s.reasoning.WriteString(d.Reasoning)
	}
	s.frames++
	s.mu.Unlock()
	if d.Content != "" {
		s.publish("text", d.Content)
		if s.onDelta != nil {
			s.onDelta("text", d.Content)
		}
	}
	if d.Reasoning != "" {
		s.publish("reasoning", d.Reasoning)
		if s.onDelta != nil {
			s.onDelta("reasoning", d.Reasoning)
		}
	}
}

func (s *chatStream) publish(kind, delta string) {
	if s.projectID == "" || s.requestID == "" {
		return
	}
	publishCanvasEvent(s.userID, s.projectID, EventChat, gin.H{
		"requestId": s.requestID,
		"event":     gin.H{"type": kind, "delta": delta},
	})
}

func (s *chatStream) markDone() {
	s.mu.Lock()
	s.done = true
	s.mu.Unlock()
}

func (s *chatStream) markCancelled() {
	s.mu.Lock()
	s.cancelled = true
	s.mu.Unlock()
}

func (s *chatStream) hasFrames() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.frames > 0
}

func (s *chatStream) snapshot() (text, reasoning string, frames int, done bool, cancelled bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text.String(), s.reasoning.String(), s.frames, s.done, s.cancelled
}

// finishChat 把终局正文写回 HTTP（partial 表示上游中断但已收 ≥1 帧）。
func finishChat(c *gin.Context, s *chatStream) {
	text, reasoning, frames, done, cancelled := s.snapshot()
	if frames == 0 {
		// 零帧：没有可交付内容，按失败处理（与 relay 的 empty_response 全额释放一致）。
		if cancelled {
			s.markCancelled()
			response.FailDefMsg(c, errs.UserAIProviderError, "已取消")
			return
		}
		response.FailDefMsg(c, errs.UserAIProviderError, "模型未返回内容")
		return
	}
	out := gin.H{"text": text}
	if reasoning != "" {
		out["reasoning"] = reasoning
	}
	// 未收到 [DONE]/正常收尾即中断：已收内容按已收结算，必须如实告知。
	if !done || cancelled {
		out["partial"] = true
	}
	response.OK(c, out)
}

/* --------------------------------------------------------------- 云端 */

// runCloudChatStream 用会话密钥在服务端内部跑一次平台 relay（流式）。
//
// 通过自定义 http.ResponseWriter 截获 relay 写出的 SSE 帧：
// 不自己实现 gin.ResponseWriter，交给 gin 包装，避免接口漂移。
func runCloudChatStream(ctx context.Context, c *gin.Context, payerID, actorID uint64, operationID, requestID string, body []byte, stream *chatStream) {
	key, err := sessionkey.Ensure(ctx, payerID)
	if err != nil {
		return
	}
	var user model.User
	if err := db.DB.WithContext(ctx).First(&user, payerID).Error; err != nil {
		return
	}

	req := c.Request.Clone(ctx)
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	req.Header.Set("Content-Type", "application/json")
	if requestID != "" {
		req.Header.Set("X-Request-Id", requestID)
		// 跨实例并发同 requestId：复用 billing 的同步幂等键，保证最多只冻结/调用一次。
		req.Header.Set("Idempotency-Key", fmt.Sprintf("canvas_chat:%s:%d:%s", stream.projectID, actorID, requestID))
	}

	capture := &sseCapture{stream: stream, header: http.Header{}}
	inner, _ := gin.CreateTestContext(capture)
	inner.Request = req
	inner.Set("api_key_record", key)
	inner.Set("user_record", &user)
	inner.Set("user_id", payerID)
	inner.Set("key_id", key.ID)
	// 项目归属/操作者/操作号经进程内 context 传给 relay 冻结；不引入 HTTP 头，避免伪造入口。
	inner.Set("project_id", stream.projectID)
	inner.Set("actor_user_id", actorID)
	inner.Set("canvas_operation_id", operationID)

	relay.ChatCompletions(inner)
	// relay 内部对重复 Idempotency-Key 统一回 409（idempotent_replay），
	// 转出到外层响应而不是被 finishChat 误判为上游无内容。
	if capture.status == http.StatusConflict && !stream.hasFrames() {
		stream.idemReplay = true
	}

	if ctx.Err() != nil {
		stream.markCancelled()
	}
	// 非流式兜底：上游忽略 stream 直接回 JSON。
	if !stream.hasFrames() {
		if text, reasoning, ok := parseChatJSON(capture.body()); ok {
			stream.mu.Lock()
			stream.text.WriteString(text)
			stream.reasoning.WriteString(reasoning)
			stream.frames++
			stream.done = true
			stream.mu.Unlock()
		}
	}
}

// sseCapture 是只写内存的 http.ResponseWriter，按 SSE 帧解析增量。
type sseCapture struct {
	stream  *chatStream
	header  http.Header
	status  int
	raw     bytes.Buffer
	pending []byte
}

func (w *sseCapture) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *sseCapture) WriteHeader(status int) { w.status = status }

func (w *sseCapture) Write(p []byte) (int, error) {
	w.raw.Write(p)
	w.pending = append(w.pending, p...)
	for {
		idx := bytes.Index(w.pending, []byte("\n\n"))
		if idx < 0 {
			break
		}
		frame := w.pending[:idx]
		w.pending = w.pending[idx+2:]
		w.handleFrame(frame)
	}
	return len(p), nil
}

func (w *sseCapture) Flush() {}

func (w *sseCapture) handleFrame(frame []byte) {
	for _, line := range bytes.Split(frame, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
		if len(data) == 0 {
			continue
		}
		if bytes.Equal(data, []byte("[DONE]")) {
			w.stream.markDone()
			continue
		}
		w.stream.consume(data)
	}
}

func (w *sseCapture) body() []byte { return w.raw.Bytes() }

// parseChatJSON 兼容「上游忽略 stream，直接返回一次性 JSON」。
func parseChatJSON(raw []byte) (text, reasoning string, ok bool) {
	var parsed struct {
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				Reasoning string `json:"reasoning_content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(raw, &parsed) != nil || len(parsed.Choices) == 0 {
		return "", "", false
	}
	return parsed.Choices[0].Message.Content, parsed.Choices[0].Message.Reasoning, true
}

/* --------------------------------------------------------------- 日志与错误映射 */

// chatLogModelOf 取调用日志里展示的模型名（产品型号优先，空则退回条目 id）。
func chatLogModelOf(entry usermodel.ModelEntry) string {
	if name := strings.TrimSpace(entry.ModelID); name != "" {
		return name
	}
	return strings.TrimSpace(entry.ID)
}

// failChatErr 把执行期错误映射为对外错误码。
//
// 自定义模型（BYOK）已清退：不再有密钥/适配器类错误，只保留模型未找到与取消。
func failChatErr(c *gin.Context, err error) {
	switch {
	case errors.Is(err, errs.CustomModelRetired):
		response.FailDef(c, errs.CustomModelRetired)
	case errors.Is(err, usermodel.ErrModelNotFound), errors.Is(err, usermodel.ErrVendorNotFound):
		response.FailDef(c, errs.NotFound)
	case errors.Is(err, context.Canceled):
		response.FailDef(c, errs.InvalidParam)
	default:
		response.FailDefMsg(c, errs.UserAIProviderError, err.Error())
	}
}
