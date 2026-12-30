package canvasapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"path"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/db"
	"lingdong-api/internal/middleware"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/sessionkey"
)

type canvasEditorTranscribeInput struct {
	Path      string `json:"path"`
	RequestID string `json:"requestId"`
}

// editorTranscriptions POST /api/canvas/projects/:pid/editor/transcriptions
// 画布剪辑工作台语音转字幕：会话鉴权薄代理，只使用服务端默认 ASR（/api/pricing.defaults 的 asr 槽）。
func editorTranscriptions(c *gin.Context) {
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
	var input canvasEditorTranscribeInput
	if !jsonBody(c, &input) {
		return
	}
	rel, err := normalizeRel(strings.TrimSpace(input.Path))
	if err != nil || rel == "" {
		response.FailDefMsg(c, errs.InvalidParam, "音频文件路径无效")
		return
	}
	requestID := strings.TrimSpace(input.RequestID)
	if !chatRequestIDRE.MatchString(requestID) {
		requestID = ulid.New()
	}
	operationID := "asr:" + requestID

	entryID := pricingDefaultForSlot("asr")
	if entryID == "" {
		response.FailDef(c, errs.CanvasAsrModelMissing)
		return
	}
	resolved, ok := resolveCloudEntryID(c.Request.Context(), actorID, entryID)
	if !ok || resolved == nil || !resolved.Entry.Enabled || resolved.Entry.Capability != "asr" {
		response.FailDef(c, errs.CanvasAsrModelMissing)
		return
	}
	rules := relay.LoadModelRules(resolved.Entry.ModelID)
	if rules.ASR == nil {
		response.FailDef(c, errs.CanvasAsrModelUnsupported)
		return
	}
	responseFormat := pickASRResponseFormat(rules.ASR.ResponseFormats)
	if responseFormat == "" {
		response.FailDef(c, errs.CanvasAsrModelUnsupported)
		return
	}
	maxFile := rules.ASR.MaxFileBytes
	capBytes := middleware.UploadBodyCap() - (64 << 10)
	if capBytes <= 0 {
		capBytes = middleware.UploadBodyCap()
	}
	if maxFile <= 0 || maxFile > capBytes {
		maxFile = capBytes
	}
	data, err := readWorkspaceBytesStrict(projectID, rel, maxFile)
	if err != nil {
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			response.FailDefMsg(c, errs.NotFound, "音频文件不存在")
		case errors.Is(err, errWorkspaceFileTooLarge):
			response.FailDef(c, errs.AudioTooLarge)
		case errors.Is(err, errWorkspaceNotFile):
			response.FailDefMsg(c, errs.InvalidParam, "引用不是文件")
		default:
			response.FailDefMsg(c, errs.Internal, "读取音频文件失败")
		}
		return
	}
	if len(data) == 0 {
		response.FailDefMsg(c, errs.InvalidParam, "音频文件为空或不存在")
		return
	}
	body, contentType, err := buildASRMultipart(rel, data, asrMultipartOptions{
		Model:                  upstreamModelOf(resolved.Entry),
		ResponseFormat:         responseFormat,
		SpeakerDiarization:     rules.ASR.SpeakerDiarization,
		TimestampGranularities: enabledASROptionValues(rules.ASR.TimestampGranularities, "segment"),
	})
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}

	// 配额准入锁：覆盖幂等检查 → 配额校验 → relay 冻结建 pending usage；
	// 冻结完成后由 relay.WithAfterFreeze 立即释放，不覆盖上游识别耗时。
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
	if !checkGenerationQuota(c, acc, decision, 1, 0) {
		return
	}

	baseCtx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()
	ctx := relay.WithAfterFreeze(baseCtx, quotaRelease)
	key, err := sessionkey.Ensure(ctx, payerID)
	if err != nil {
		response.FailDefMsg(c, errs.ServiceUnavailable, "会话密钥暂不可用，请稍后重试")
		return
	}
	var user model.User
	if err := db.DB.WithContext(ctx).First(&user, payerID).Error; err != nil {
		response.FailDefMsg(c, errs.ServiceUnavailable, "账号信息读取失败，请稍后重试")
		return
	}

	req := c.Request.Clone(ctx)
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(body)), nil
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("X-Request-Id", requestID)
	req.Header.Set("Idempotency-Key", fmt.Sprintf("canvas_asr:%s:%d:%s", projectID, actorID, requestID))

	capture := &bodyCapture{header: http.Header{}}
	inner, _ := gin.CreateTestContext(capture)
	inner.Request = req
	inner.Set("api_key_record", key)
	inner.Set("user_record", &user)
	inner.Set("user_id", payerID)
	inner.Set("key_id", key.ID)
	inner.Set("project_id", projectID)
	inner.Set("actor_user_id", actorID)
	inner.Set("canvas_operation_id", operationID)
	// jsonBody 已耗尽原请求体；显式交给 relay 预置 body，避免再次读取空 Body。
	relay.SetPreloadedBody(inner, body)
	relay.AudioTranscriptions(inner)

	if ctx.Err() != nil {
		response.FailDefMsg(c, errs.InvalidParam, "请求已取消")
		return
	}
	if capture.status == http.StatusConflict {
		response.FailDef(c, errs.IdempotentReplay.WithMessage("相同 requestId 的请求已受理，本次未重复调用模型"))
		return
	}
	if capture.status == 0 || capture.status >= http.StatusBadRequest {
		failASRRelay(c, capture.status, capture.body())
		return
	}
	srt, err := asrResponseToSRT(responseFormat, capture.body())
	if err != nil {
		response.FailDefMsg(c, errs.UserAIProviderError, err.Error())
		return
	}
	response.OK(c, gin.H{"srt": srt})
}

func pickASRResponseFormat(options []modelcap.Option) string {
	for _, option := range options {
		if option.On() && strings.EqualFold(strings.TrimSpace(option.Value), "verbose_json") {
			return "verbose_json"
		}
	}
	for _, option := range options {
		if option.On() && strings.EqualFold(strings.TrimSpace(option.Value), "srt") {
			return "srt"
		}
	}
	return ""
}

// enabledASROptionValues 返回规则中启用的指定值（如 segment）；停用/不存在返回空。
func enabledASROptionValues(options []modelcap.Option, value string) []string {
	for _, option := range options {
		if option.On() && strings.EqualFold(strings.TrimSpace(option.Value), value) {
			return []string{value}
		}
	}
	return nil
}

func escapeMultipartQuote(value string) string {
	return strings.NewReplacer("\\", "\\\\", `"`, `\"`, "\r", "", "\n", "").Replace(value)
}

type asrMultipartOptions struct {
	Model                  string
	ResponseFormat         string
	SpeakerDiarization     bool
	TimestampGranularities []string
}

func buildASRMultipart(rel string, data []byte, options asrMultipartOptions) ([]byte, string, error) {
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	if err := writer.WriteField("model", options.Model); err != nil {
		return nil, "", err
	}
	if err := writer.WriteField("response_format", options.ResponseFormat); err != nil {
		return nil, "", err
	}
	if options.SpeakerDiarization {
		if err := writer.WriteField("speaker_diarization", "true"); err != nil {
			return nil, "", err
		}
	}
	for _, granularity := range options.TimestampGranularities {
		if err := writer.WriteField("timestamp_granularities[]", granularity); err != nil {
			return nil, "", err
		}
	}
	filename := path.Base(rel)
	contentType := mime.TypeByExtension(path.Ext(filename))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, escapeMultipartQuote(filename)))
	header.Set("Content-Type", contentType)
	part, err := writer.CreatePart(header)
	if err != nil {
		return nil, "", err
	}
	if _, err := part.Write(data); err != nil {
		return nil, "", err
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), writer.FormDataContentType(), nil
}

type asrVerboseResponse struct {
	Text     string  `json:"text"`
	Duration float64 `json:"duration"`
	Segments []struct {
		Start float64 `json:"start"`
		End   float64 `json:"end"`
		Text  string  `json:"text"`
	} `json:"segments"`
}

func formatSRTTime(seconds float64) string {
	ms := int64(math.Round(seconds * 1000))
	if ms < 0 {
		ms = 0
	}
	hours := ms / 3_600_000
	minutes := (ms % 3_600_000) / 60_000
	secs := (ms % 60_000) / 1000
	millis := ms % 1000
	return fmt.Sprintf("%02d:%02d:%02d,%03d", hours, minutes, secs, millis)
}

func asrResponseToSRT(responseFormat string, body []byte) (string, error) {
	if responseFormat == "srt" {
		srt := strings.TrimSpace(string(body))
		if srt == "" {
			return "", errors.New("语音识别未返回有效字幕")
		}
		return srt, nil
	}
	var parsed asrVerboseResponse
	if err := json.Unmarshal(bytes.TrimSpace(body), &parsed); err != nil {
		return "", errors.New("语音识别未返回有效字幕")
	}
	type cue struct {
		start float64
		end   float64
		text  string
	}
	cues := make([]cue, 0, len(parsed.Segments))
	for _, segment := range parsed.Segments {
		text := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(segment.Text, "\r", " "), "\n", " "))
		if text == "" || segment.End <= segment.Start {
			continue
		}
		cues = append(cues, cue{start: segment.Start, end: segment.End, text: text})
	}
	if len(cues) == 0 && strings.TrimSpace(parsed.Text) != "" && parsed.Duration > 0 {
		cues = append(cues, cue{start: 0, end: parsed.Duration, text: strings.TrimSpace(parsed.Text)})
	}
	if len(cues) == 0 {
		return "", errors.New("语音识别未返回有效字幕")
	}
	sort.SliceStable(cues, func(i, j int) bool { return cues[i].start < cues[j].start })
	var out strings.Builder
	for index, item := range cues {
		fmt.Fprintf(&out, "%d\n%s --> %s\n%s\n", index+1, formatSRTTime(item.start), formatSRTTime(item.end), item.text)
		if index < len(cues)-1 {
			out.WriteString("\n")
		}
	}
	return strings.TrimSpace(out.String()), nil
}

func failASRRelay(c *gin.Context, status int, body []byte) {
	code, message := parseFailureBody(body)
	switch code {
	case errs.CodeIdempotentReplay:
		response.FailDef(c, errs.IdempotentReplay.WithMessage("相同 requestId 的请求已受理，本次未重复调用模型"))
		return
	case errs.CodeAudioTooLarge:
		response.FailDef(c, errs.AudioTooLarge)
		return
	case errs.CodeAudioFormatUnsupported:
		response.FailDef(c, errs.AudioFormatUnsupported)
		return
	case errs.CodeResponseFormatUnsupported:
		response.FailDef(c, errs.ResponseFormatUnsupported)
		return
	}
	if status == http.StatusRequestEntityTooLarge {
		response.FailDef(c, errs.AudioTooLarge)
		return
	}
	if status == http.StatusBadRequest {
		if strings.TrimSpace(message) != "" {
			response.FailDefMsg(c, errs.InvalidParam, message)
		} else {
			response.FailDef(c, errs.InvalidParam)
		}
		return
	}
	if strings.TrimSpace(message) == "" {
		message = friendlyChatStatusMessage(status)
	}
	response.FailDefMsg(c, errs.UserAIProviderError, message)
}

// bodyCapture 是只写内存的 http.ResponseWriter，记录 relay 的非流式响应。
type bodyCapture struct {
	header http.Header
	status int
	raw    bytes.Buffer
}

func (w *bodyCapture) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *bodyCapture) WriteHeader(status int) {
	w.status = status
}

func (w *bodyCapture) Write(p []byte) (int, error) {
	return w.raw.Write(p)
}

func (w *bodyCapture) Flush() {}

func (w *bodyCapture) body() []byte { return w.raw.Bytes() }
