package canvasapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/canvasmedia"
	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/db"
	"lingdong-api/internal/middleware"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/audiocaption"
	"lingdong-api/internal/service/sessionkey"
	"lingdong-api/internal/service/upload"
	"lingdong-api/internal/usermodel"
)

type audioCaptionInput struct {
	Path             string               `json:"path"`
	FileURL          string               `json:"fileUrl"`
	RequestID        string               `json:"requestId"`
	ModelEntryID     string               `json:"modelEntryId"`
	SourceDurationMs int64                `json:"sourceDurationMs"`
	Options          audiocaption.Options `json:"options"`
}

type audioCaptionSubmitResp struct {
	TaskID string `json:"taskId"`
	Status string `json:"status"`
}

// audioCaptionCreateProject POST /api/canvas/projects/:pid/audio-captions
func audioCaptionCreateProject(c *gin.Context) {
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
	var input audioCaptionInput
	if !jsonBody(c, &input) {
		return
	}
	resolved, rules, ok := resolveAudioCaptionModel(c, actorID, projectID, input.ModelEntryID)
	if !ok {
		return
	}
	rel, err := normalizeRel(strings.TrimSpace(input.Path))
	if err != nil || rel == "" {
		response.FailDefMsg(c, errs.InvalidParam, "音频文件路径无效")
		return
	}
	if def, bad := validateAudioFormat(rel, rules); bad {
		response.FailDef(c, def)
		return
	}
	maxFile := audioCaptionMaxFileBytes(rules)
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
	durationMs := relay.AudioDurationSecs(data) * 1000
	estimatedAmount, qerr := audiocaption.EstimateAmount(resolved.Entry.ModelID, "default", rules, maxInt64(input.SourceDurationMs, durationMs))
	if qerr != nil {
		if def, ok := errs.AsDef(qerr); ok {
			response.FailDef(c, def)
			return
		}
		response.FailDef(c, errs.CanvasAudioCaptionFailed)
		return
	}
	if !checkGenerationQuota(c, acc, decision, 1, estimatedAmount) {
		return
	}
	key, err := sessionkey.Ensure(c.Request.Context(), payerID)
	if err != nil {
		response.FailDefMsg(c, errs.ServiceUnavailable, "会话密钥暂不可用，请稍后重试")
		return
	}
	fileURL, err := publishAudioCaptionFile(c.Request.Context(), actorID, key.ID, siteBaseOf(c), path.Base(rel), data)
	if err != nil {
		response.FailDefMsg(c, errs.CanvasAudioCaptionURLInvalid, "平台公网地址不可用，请配置站点地址或公网反代")
		return
	}
	// 字节探测只用于冻结/上限预估（整秒）；结果归一化以模型 original_duration 为准，避免整秒截断。
	submitAudioCaptionTask(c, actorID, payerID, projectID, input, resolved, rules, fileURL, 0, maxInt64(input.SourceDurationMs, durationMs))
}

// audioCaptionCreateUser POST /api/canvas/audio-captions
//
// 桌面本地项目/无项目上传：支持 multipart 音频，或 JSON 传入平台受控 upload 地址。
func audioCaptionCreateUser(c *gin.Context) {
	actorID := c.GetUint64("user_id")
	payerID := actorID
	contentType := strings.ToLower(c.GetHeader("Content-Type"))
	if strings.HasPrefix(contentType, "multipart/form-data") {
		handleAudioCaptionMultipart(c, actorID, payerID)
		return
	}
	var input audioCaptionInput
	if !jsonBody(c, &input) {
		return
	}
	fileURL := strings.TrimSpace(input.FileURL)
	if fileURL == "" {
		response.FailDefMsg(c, errs.InvalidParam, "缺少音频文件或 fileUrl")
		return
	}
	resolved, rules, ok := resolveAudioCaptionModel(c, actorID, "", input.ModelEntryID)
	if !ok {
		return
	}
	rec, err := validateOwnedUploadURL(c.Request.Context(), actorID, fileURL)
	if err != nil {
		response.FailDefMsg(c, errs.CanvasAudioCaptionURLInvalid, err.Error())
		return
	}
	if rec.SizeBytes > audioCaptionMaxFileBytes(rules) {
		response.FailDef(c, errs.AudioTooLarge)
		return
	}
	if def, bad := validateAudioFormat(rec.Filename, rules); bad {
		response.FailDef(c, def)
		return
	}
	// 用户上传 URL 入口无服务端字节可探测：结果时长以模型 original_duration 为准，客户端时长只作冻结预估。
	submitAudioCaptionTask(c, actorID, payerID, "", input, resolved, rules, fileURL, 0, input.SourceDurationMs)
}

func handleAudioCaptionMultipart(c *gin.Context, actorID, payerID uint64) {
	if c.Request.ContentLength > middleware.UploadBodyCap() {
		response.FailDef(c, errs.AudioTooLarge)
		return
	}
	if err := c.Request.ParseMultipartForm(32 << 20); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			response.FailDef(c, errs.AudioTooLarge)
			return
		}
		response.FailDefMsg(c, errs.InvalidParam, "上传表单解析失败")
		return
	}
	if c.Request.MultipartForm != nil {
		defer c.Request.MultipartForm.RemoveAll()
	}
	entryID := strings.TrimSpace(c.PostForm("modelEntryId"))
	if entryID == "" {
		entryID = strings.TrimSpace(c.PostForm("entryId"))
	}
	resolved, rules, ok := resolveAudioCaptionModel(c, actorID, "", entryID)
	if !ok {
		return
	}
	file, header, err := c.Request.FormFile("file")
	if err != nil {
		file, header, err = c.Request.FormFile("audio")
	}
	if err != nil || header == nil {
		response.FailDefMsg(c, errs.InvalidParam, "缺少音频文件")
		return
	}
	defer file.Close()
	maxFile := audioCaptionMaxFileBytes(rules)
	if header.Size > maxFile {
		response.FailDef(c, errs.AudioTooLarge)
		return
	}
	data, err := io.ReadAll(io.LimitReader(file, maxFile+1))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			response.FailDef(c, errs.AudioTooLarge)
			return
		}
		response.FailDefMsg(c, errs.InvalidParam, "读取音频文件失败")
		return
	}
	if len(data) == 0 {
		response.FailDefMsg(c, errs.InvalidParam, "音频文件为空")
		return
	}
	if int64(len(data)) > maxFile {
		response.FailDef(c, errs.AudioTooLarge)
		return
	}
	filename := header.Filename
	if filename == "" {
		filename = "audio.wav"
	}
	if def, bad := validateAudioFormat(filename, rules); bad {
		response.FailDef(c, def)
		return
	}
	input := audioCaptionInput{
		RequestID:    strings.TrimSpace(firstFormValue(c, "requestId", "requestID")),
		ModelEntryID: entryID,
	}
	if raw := strings.TrimSpace(c.PostForm("options")); raw != "" {
		_ = json.Unmarshal([]byte(raw), &input.Options)
	}
	if v := strings.TrimSpace(firstFormValue(c, "audioSeparation", "audio_separation")); v != "" {
		input.Options.AudioSeparation = parseBoolText(v)
	}
	if v := strings.TrimSpace(firstFormValue(c, "maxSpeakers", "max_speakers")); v != "" {
		if n, err := parseIntText(v); err == nil {
			input.Options.MaxSpeakers = n
		}
	}
	if v := strings.TrimSpace(firstFormValue(c, "alignmentMaxSeconds", "alignment_max_seconds")); v != "" {
		if n, err := parseIntText(v); err == nil {
			input.Options.AlignmentMaxSeconds = n
		}
	}
	if v := strings.TrimSpace(firstFormValue(c, "sourceDurationMs", "source_duration_ms")); v != "" {
		if n, err := parseIntText(v); err == nil && n > 0 {
			input.SourceDurationMs = int64(n)
		}
	}
	durationMs := relay.AudioDurationSecs(data) * 1000
	key, err := sessionkey.Ensure(c.Request.Context(), payerID)
	if err != nil {
		response.FailDefMsg(c, errs.ServiceUnavailable, "会话密钥暂不可用，请稍后重试")
		return
	}
	fileURL, err := publishAudioCaptionFile(c.Request.Context(), actorID, key.ID, siteBaseOf(c), path.Base(filename), data)
	if err != nil {
		response.FailDefMsg(c, errs.CanvasAudioCaptionURLInvalid, "平台公网地址不可用，请配置站点地址或公网反代")
		return
	}
	submitAudioCaptionTask(c, actorID, payerID, "", input, resolved, rules, fileURL, 0, maxInt64(input.SourceDurationMs, durationMs))
}

func submitAudioCaptionTask(c *gin.Context, actorID, payerID uint64, projectID string, input audioCaptionInput,
	resolved *usermodel.Resolved, rules modelcap.AudioCaptionRules, fileURL string, durationMs, durationHintMs int64) {
	requestID := strings.TrimSpace(input.RequestID)
	if !chatRequestIDRE.MatchString(requestID) {
		requestID = ulid.New()
	}
	// 画布智能拆解内部强制按需句级对齐；公开 /v1 不暴露 alignment。
	input.Options.Alignment = true
	if input.Options.AlignmentMaxSeconds <= 0 {
		// 旧版客户端未携带 alignmentMaxSeconds：按画布默认最长时长兜底，避免升级服务端后旧客户端 400。
		input.Options.AlignmentMaxSeconds = 15
	}
	billingDurationMs := durationMs
	if durationHintMs > billingDurationMs {
		billingDurationMs = durationHintMs
	}
	if rules.MaxAudioSeconds > 0 && billingDurationMs > 0 {
		secs := (billingDurationMs + 999) / 1000
		if secs > rules.MaxAudioSeconds {
			response.FailDefMsg(c, errs.InvalidParam, fmt.Sprintf("音频时长超过模型上限 %d 秒", rules.MaxAudioSeconds))
			return
		}
	}
	task, _, err := audiocaption.New(db.DB).Submit(c.Request.Context(), audiocaption.SubmitInput{
		UserID: actorID, ActorUserID: actorID, PayerUserID: payerID, ProjectID: projectID,
		RequestID: requestID, ModelEntryID: resolved.Entry.ID, ModelID: resolved.Entry.ModelID,
		FileURL: fileURL, SourceDurationMs: durationMs, DurationHintMs: durationHintMs, Options: input.Options, Rules: rules,
	})
	if err != nil {
		if def, ok := errs.AsDef(err); ok {
			response.FailDef(c, def)
			return
		}
		response.FailDef(c, errs.CanvasAudioCaptionFailed)
		return
	}
	response.OK(c, audioCaptionSubmitResp{TaskID: task.ID, Status: task.Status})
}

// audioCaptionGet GET /api/canvas/audio-captions/:taskId
func audioCaptionGet(c *gin.Context) {
	uid := c.GetUint64("user_id")
	task, ok := audiocaption.New(db.DB).Find(c.Request.Context(), c.Param("taskId"))
	if !ok || !audioCaptionTaskVisible(c, uid, task) {
		response.FailDef(c, errs.CanvasAudioCaptionTaskNotFound)
		return
	}
	response.OK(c, audiocaption.View(task))
}

// audioCaptionCancel POST /api/canvas/audio-captions/:taskId/cancel
func audioCaptionCancel(c *gin.Context) {
	uid := c.GetUint64("user_id")
	svc := audiocaption.New(db.DB)
	task, ok := svc.Find(c.Request.Context(), c.Param("taskId"))
	if !ok || !audioCaptionTaskVisible(c, uid, task) {
		response.FailDef(c, errs.CanvasAudioCaptionTaskNotFound)
		return
	}
	// 项目任务允许项目协作者取消，但必须通过生成权限校验；只读成员不能中止他人任务。
	if task.UserID != uid {
		if task.ProjectID == nil || strings.TrimSpace(*task.ProjectID) == "" {
			response.FailDef(c, errs.CanvasAudioCaptionTaskNotFound)
			return
		}
		acc, ok := projectAccess(c, *task.ProjectID, acl.CapRead)
		if !ok {
			return
		}
		if _, ok := authorizeProjectGeneration(c, acc); !ok {
			return
		}
	}
	owner := task.UserID
	updated, err := svc.Cancel(c.Request.Context(), owner, task.ID)
	if err != nil {
		if def, ok := errs.AsDef(err); ok {
			response.FailDef(c, def)
			return
		}
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, audiocaption.View(*updated))
}

func audioCaptionTaskVisible(c *gin.Context, uid uint64, task model.AudioCaptionTask) bool {
	if task.UserID == uid {
		return true
	}
	if task.ProjectID == nil || strings.TrimSpace(*task.ProjectID) == "" {
		return false
	}
	_, ok := projectAccess(c, *task.ProjectID, acl.CapRead)
	return ok
}

func resolveAudioCaptionModel(c *gin.Context, uid uint64, projectID, entryID string) (*usermodel.Resolved, modelcap.AudioCaptionRules, bool) {
	ctx := c.Request.Context()
	var resolved *usermodel.Resolved
	if strings.TrimSpace(entryID) != "" {
		r, ok := resolveCloudEntryID(ctx, uid, strings.TrimSpace(entryID))
		if !ok || !audioCaptionEntryUsable(r.Entry) {
			response.FailDef(c, errs.CanvasAudioCaptionModelUnsupported)
			return nil, modelcap.AudioCaptionRules{}, false
		}
		resolved = r
	} else {
		snap, err := usermodel.Load(ctx, uid)
		if err != nil {
			response.FailDef(c, errs.CanvasAudioCaptionModelMissing)
			return nil, modelcap.AudioCaptionRules{}, false
		}
		r, ok := selectModelFallback(
			projectCanvasDefault(ctx, uid, projectID, "audioCaption"),
			snap.Routing["audioCaption"],
			pricingDefaultForSlot("audioCaption"),
			func(id string) (*usermodel.Resolved, bool) { return resolveCloudEntryID(ctx, uid, id) },
			func(entry usermodel.ModelEntry) bool { return audioCaptionEntryUsable(entry) },
			func() []usermodel.ModelEntry {
				all, err := usermodel.CloudModels()
				if err != nil {
					return nil
				}
				return all
			},
		)
		if !ok || r == nil {
			response.FailDef(c, errs.CanvasAudioCaptionModelMissing)
			return nil, modelcap.AudioCaptionRules{}, false
		}
		resolved = r
	}
	rules := relay.LoadModelRules(resolved.Entry.ModelID)
	if rules.AudioCaption == nil {
		response.FailDef(c, errs.CanvasAudioCaptionModelUnsupported)
		return nil, modelcap.AudioCaptionRules{}, false
	}
	return resolved, *rules.AudioCaption, true
}

func audioCaptionEntryUsable(entry usermodel.ModelEntry) bool {
	if !entry.Enabled || entry.Capability != "audioCaption" {
		return false
	}
	element := agentContractModel(entry)
	return element != nil && hasShape(element, modelcontract.AudioCaptions)
}

func audioCaptionMaxFileBytes(rules modelcap.AudioCaptionRules) int64 {
	maxFile := rules.MaxFileBytes
	capBytes := middleware.UploadBodyCap() - (64 << 10)
	if capBytes <= 0 {
		capBytes = middleware.UploadBodyCap()
	}
	if maxFile <= 0 || maxFile > capBytes {
		maxFile = capBytes
	}
	return maxFile
}

func validateAudioFormat(name string, rules modelcap.AudioCaptionRules) (errs.Def, bool) {
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(strings.ReplaceAll(name, "\\", "/")), "."))
	if ext == "" {
		return errs.InvalidParam.WithMessage("无法判断音频格式，请使用带扩展名的文件"), true
	}
	if len(rules.Formats) == 0 {
		return errs.Def{}, false
	}
	for _, option := range rules.Formats {
		if option.On() && strings.EqualFold(strings.TrimSpace(option.Value), ext) {
			return errs.Def{}, false
		}
	}
	return errs.AudioFormatUnsupported.WithMessage("音频格式不被该模型支持"), true
}

func publishAudioCaptionFile(ctx context.Context, uid, keyID uint64, base, filename string, data []byte) (string, error) {
	rec, fileURL, err := canvasmedia.PublishRefRecord(ctx, uid, keyID, base, filename, data)
	if err != nil {
		return "", err
	}
	// 云存储直接给出公网地址，不受站点 base 是否可达影响；只有本地后端才依赖 base。
	if err := validatePublicAudioURL(fileURL); err != nil {
		if rec != nil {
			_ = upload.Delete(ctx, rec.ID, upload.Scope{UserID: uid, KeyID: &keyID})
		}
		return "", err
	}
	return fileURL, nil
}

var errPrivateAudioURL = errors.New("音频地址不是公网可达地址")

// validatePublicAudioURL 校验平台发布出来的地址阿里云可公网抓取。
func validatePublicAudioURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errPrivateAudioURL
	}
	if strings.TrimSpace(os.Getenv("LD_UPSTREAM_ALLOW_PRIVATE")) != "" {
		return nil
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return errPrivateAudioURL
	}
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return errPrivateAudioURL
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
			return errPrivateAudioURL
		}
	}
	return nil
}

// validateOwnedUploadURL 校验 fileUrl 是当前用户在本平台的 uploads 记录地址（不只看域名），并返回记录。
func validateOwnedUploadURL(ctx context.Context, uid uint64, rawURL string) (*model.Upload, error) {
	if err := validatePublicAudioURL(rawURL); err != nil {
		return nil, errors.New("音频地址需为平台发布的公网地址")
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Path == "" {
		return nil, errors.New("音频地址不合法")
	}
	segments := strings.Split(strings.Trim(u.Path, "/"), "/")
	for _, seg := range segments {
		seg = strings.TrimSpace(seg)
		if len(seg) != 26 {
			continue
		}
		var rec model.Upload
		err := db.DB.WithContext(ctx).Where("id = ? AND user_id = ?", seg, uid).First(&rec).Error
		if err != nil {
			continue
		}
		if !rec.ExpiresAt.After(time.Now()) {
			return nil, errors.New("上传的音频已过期，请重新上传")
		}
		pathOK := strings.Contains(u.Path, "/f/"+rec.ID+"/") ||
			(rec.StorageKey != "" && strings.HasSuffix(u.Path, "/"+strings.TrimLeft(rec.StorageKey, "/")))
		if pathOK {
			return &rec, nil
		}
	}
	return nil, errors.New("仅支持上传到平台的受控音频地址，或直接上传音频文件")
}

func firstFormValue(c *gin.Context, keys ...string) string {
	for _, key := range keys {
		if v := strings.TrimSpace(c.PostForm(key)); v != "" {
			return v
		}
	}
	return ""
}

func parseBoolText(raw string) bool {
	raw = strings.TrimSpace(raw)
	return strings.EqualFold(raw, "true") || raw == "1"
}

func parseIntText(raw string) (int, error) {
	var n int
	_, err := fmt.Sscanf(strings.TrimSpace(raw), "%d", &n)
	return n, err
}
