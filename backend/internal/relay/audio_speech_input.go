package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/db"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/pkg/uploadcfg"
	"lingdong-api/internal/service/contract"
	"lingdong-api/internal/service/upload"
)

// 本文件是 /v1/audio/speech 的入参归一化中间层。
//
// 三种入参形态统一成内部 JSON：
//   - JSON + voice（原生音色）
//   - JSON + reference_audio（参考音频 URL）
//   - multipart + reference_audio 文件（参考音频文件）
//
// 两个阶段：
//   - prepareAudioSpeechInput：解析/校验/查契约参数，不落盘；
//   - materializeAudioSpeechReference：选路成功后上传参考音频并注入直链。
//
// 这样无渠道、价格缺失、估算失败都不会消耗用户的上传额度；
// 上传失败时也还没有产生冻结。

const (
	audioSpeechMaxInputRunes    = 4096
	audioMultipartTextFieldSize = 256 << 10
)

// audioReferenceFile 是 multipart 里待上传的参考音频。
type audioReferenceFile struct {
	filename string
	data     []byte
}

// audioSpeechInput 是归一化后的 TTS 入参。
type audioSpeechInput struct {
	fields     map[string]any
	pendingRef *audioReferenceFile // Phase B 上传用；nil 表示无文件
}

func (in *audioSpeechInput) jsonBody() []byte {
	b, _ := json.Marshal(in.fields)
	return b
}

// 两个 seam 只用于单测替换；生产路径是真实实现。
var audioReferenceParam = func(modelID string) (*modelcontract.ParamElement, error) {
	return contract.ParamOf(db.DB, modelID, "reference_audio")
}

var audioReferenceUpload = func(ctx context.Context, c *gin.Context, filename string, data []byte) (string, error) {
	up := &uploadCtx{c: c}
	if err := up.prepare(); err != nil {
		return "", err
	}
	return storeUploadedFile(ctx, up.k, up.u, filename, data, up.base, uploadcfg.KindAudio)
}

// prepareAudioSpeechInput 是 Phase A：解析 + 校验 + 查契约参数，不落盘。
func prepareAudioSpeechInput(wireBody, rawBody []byte, contentType, modelID string) (*audioSpeechInput, error) {
	if isMultipartBody(contentType) {
		return parseAudioSpeechMultipart(rawBody, contentType, modelID)
	}
	return normalizeAudioSpeechJSON(wireBody, modelID)
}

// normalizeAudioSpeechJSON 处理 JSON 形态。
func normalizeAudioSpeechJSON(body []byte, modelID string) (*audioSpeechInput, error) {
	var fields map[string]any
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return nil, &CallerParamError{Msg: "请求体不是合法 JSON 对象"}
	}
	fields["model"] = modelID

	input, ok := fields["input"].(string)
	if !ok || strings.TrimSpace(input) == "" {
		return nil, &CallerParamError{Msg: "input 不能为空"}
	}
	if n := utf8.RuneCountInString(input); n > audioSpeechMaxInputRunes {
		return nil, &CallerParamError{Msg: fmt.Sprintf(
			"input 超过 %d 字符上限（当前 %d 字符）", audioSpeechMaxInputRunes, n)}
	}

	ref, hasRef, err := referenceAudioValue(fields["reference_audio"])
	if err != nil {
		return nil, err
	}
	if hasRef {
		fields["reference_audio"] = ref
	} else {
		delete(fields, "reference_audio")
	}
	if err := checkAudioReferenceContract(modelID, hasRef); err != nil {
		return nil, err
	}
	if hasRef {
		// reference_audio 优先：同时传 voice 时按参考音频处理。
		delete(fields, "voice")
	}
	return &audioSpeechInput{fields: fields}, nil
}

// referenceAudioValue 校验并归一化 JSON 里的 reference_audio。
func referenceAudioValue(v any) (string, bool, error) {
	if v == nil {
		return "", false, nil
	}
	s, ok := v.(string)
	if !ok {
		return "", false, &CallerParamError{Msg: "reference_audio 必须是 URL 字符串"}
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return "", false, nil
	}
	return s, true, nil
}

// checkAudioReferenceContract 用模型契约判断参考音频是否可用/是否必填。
func checkAudioReferenceContract(modelID string, hasRef bool) error {
	param, err := audioReferenceParam(modelID)
	if err != nil {
		return err
	}
	if hasRef {
		if param == nil {
			return &CallerParamError{Msg: fmt.Sprintf(
				"模型 %s 不支持参考音频（reference_audio）；请改用 voice，或让管理员为该模型接入参考音频能力", modelID)}
		}
		return nil
	}
	if param != nil && param.Required != nil && *param.Required {
		return &CallerParamError{Msg: "缺少必填参数 reference_audio（参考音频）"}
	}
	return nil
}

// parseAudioSpeechMultipart 处理 multipart 形态。
//
// 第一遍只读文本字段并记录是否存在参考音频文件；契约校验通过后，
// 第二遍才把文件读进内存，避免为“不支持的模型”白读一个大文件。
func parseAudioSpeechMultipart(body []byte, contentType, modelID string) (*audioSpeechInput, error) {
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil || strings.TrimSpace(params["boundary"]) == "" {
		return nil, &CallerParamError{Msg: "multipart 请求缺少 boundary（请按 multipart/form-data 提交）"}
	}
	boundary := params["boundary"]

	fields := make(map[string]any, 8)
	hasRefFile := false
	refFilename := ""

	mr := multipart.NewReader(bytes.NewReader(body), boundary)
	for {
		p, rerr := mr.NextPart()
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, &CallerParamError{Msg: "multipart 请求体解析失败：" + rerr.Error()}
		}
		name := p.FormName()
		filename := p.FileName()
		if name == "" {
			_, _ = io.Copy(io.Discard, io.LimitReader(p, audioMultipartTextFieldSize))
			continue
		}
		if filename == "" {
			buf, berr := io.ReadAll(io.LimitReader(p, audioMultipartTextFieldSize+1))
			if berr != nil {
				return nil, &CallerParamError{Msg: fmt.Sprintf("读取字段 %s 失败：%v", name, berr)}
			}
			if len(buf) > audioMultipartTextFieldSize {
				return nil, &CallerParamError{Msg: fmt.Sprintf(
					"字段 %s 过长（超过 %d 字节）", name, audioMultipartTextFieldSize)}
			}
			fields[name] = normalizeAudioMultipartText(name, string(buf))
			continue
		}
		// 文件 part：只记录，不读字节。
		switch name {
		case "reference_audio", "reference_audio[]":
			if hasRefFile {
				return nil, &CallerParamError{Msg: "只支持一个参考音频"}
			}
			hasRefFile = true
			refFilename = filename
			_, _ = io.Copy(io.Discard, p)
		default:
			return nil, &CallerParamError{Msg: fmt.Sprintf(
				"不支持的文件字段 %s；参考音频请使用 reference_audio", name)}
		}
	}

	fields["model"] = modelID
	input, ok := fields["input"].(string)
	if !ok || strings.TrimSpace(input) == "" {
		return nil, &CallerParamError{Msg: "input 不能为空"}
	}
	if n := utf8.RuneCountInString(input); n > audioSpeechMaxInputRunes {
		return nil, &CallerParamError{Msg: fmt.Sprintf(
			"input 超过 %d 字符上限（当前 %d 字符）", audioSpeechMaxInputRunes, n)}
	}

	hasTextRef := false
	if s, ok := fields["reference_audio"].(string); ok && strings.TrimSpace(s) != "" {
		fields["reference_audio"] = strings.TrimSpace(s)
		hasTextRef = true
	} else {
		delete(fields, "reference_audio")
	}

	hasRef := hasRefFile || hasTextRef
	if err := checkAudioReferenceContract(modelID, hasRef); err != nil {
		return nil, err
	}
	if hasRef {
		delete(fields, "voice")
	}

	in := &audioSpeechInput{fields: fields}
	if hasRefFile {
		data, rerr := readMultipartAudioFile(body, boundary)
		if rerr != nil {
			return nil, rerr
		}
		in.pendingRef = &audioReferenceFile{filename: refFilename, data: data}
	}
	return in, nil
}

// normalizeAudioMultipartText 把文本字段归一：数值字段转数字，其余去首尾空白。
func normalizeAudioMultipartText(name, raw string) any {
	v := strings.TrimSpace(raw)
	switch name {
	case "speed", "pitch", "volume", "sample_rate":
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return f
		}
	}
	return v
}

// readMultipartAudioFile 第二遍读取参考音频字节，并做音频族校验。
func readMultipartAudioFile(body []byte, boundary string) ([]byte, error) {
	// 用「音频类别」的上限，而不是某个具体后缀：管理员可能删掉 mp3、
	// 只保留 wav；这时 LimitBytes("mp3") 会返回 0，把所有音频都误判成超限。
	maxMB := uploadcfg.Current().LimitMBOfKind(uploadcfg.KindAudio)
	if maxMB <= 0 {
		maxMB = uploadcfg.Defaults().LimitMBOfKind(uploadcfg.KindAudio)
	}
	maxBytes := maxMB << 20

	mr := multipart.NewReader(bytes.NewReader(body), boundary)
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, &CallerParamError{Msg: "multipart 请求体解析失败：" + err.Error()}
		}
		name := p.FormName()
		filename := p.FileName()
		if filename == "" {
			continue
		}
		if name != "reference_audio" && name != "reference_audio[]" {
			continue
		}
		// ftyp 同时覆盖 m4a 与 mp4：必须再按后缀确认它属于音频类别，
		// 否则一个 mp4 视频也能通过魔数族校验。
		ext := uploadcfg.NormalizeExt(filepath.Ext(filename))
		if kind, ok := uploadcfg.Current().TypeOf(ext); !ok || kind != uploadcfg.KindAudio {
			return nil, &CallerParamError{Msg: "参考音频只接受 " + upload.AudioFileHint}
		}
		buf, rerr := io.ReadAll(io.LimitReader(p, maxBytes+1))
		if rerr != nil {
			return nil, &CallerParamError{Msg: fmt.Sprintf("读取文件 %s 失败：%v", name, rerr)}
		}
		if int64(len(buf)) > maxBytes {
			return nil, &CallerParamError{Msg: fmt.Sprintf("参考音频超过上传上限 %d MB", maxMB)}
		}
		if len(buf) == 0 {
			return nil, &CallerParamError{Msg: "参考音频为空文件"}
		}
		if err := checkAudioFile(buf); err != nil {
			return nil, err
		}
		return buf, nil
	}
	return nil, &CallerParamError{Msg: "multipart 中缺少 reference_audio 文件"}
}

// checkAudioFile 只接受音频族（audio / ftyp），m4a 的容器头是 ftyp。
func checkAudioFile(data []byte) error {
	family, danger := upload.DetectFamily(data)
	if danger || !uploadcfg.FamiliesForKind(uploadcfg.KindAudio)[family] {
		return &CallerParamError{Msg: "参考音频只接受 " + upload.AudioFileHint}
	}
	return nil
}

// materializeAudioSpeechReference 是 Phase B：上传参考音频并注入直链。
func materializeAudioSpeechReference(c *gin.Context, in *audioSpeechInput) error {
	if in == nil || in.pendingRef == nil {
		return nil
	}
	ref := in.pendingRef
	url, err := audioReferenceUpload(c.Request.Context(), c, ref.filename, ref.data)
	if err != nil {
		return err
	}
	in.fields["reference_audio"] = url
	delete(in.fields, "voice")
	in.pendingRef = nil
	return nil
}
