package relay

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/pkg/errs"
)

// 音频入参的能力校验（TTS / ASR）。
//
// 为什么在网关预检期做而不是全交给上游：
//   - 错误码要能分流：格式/响应格式/超限各有专门码（audio_format_unsupported /
//     response_format_unsupported / audio_too_large），合并成 invalid_param 后客户端
//     无法判断该换文件还是换参数；
//   - 参数错不该产生出站请求，更不该消耗渠道密钥的限流配额（上游 429 会把密钥
//     打进冷却，连累同一密钥下的正常请求）；
//   - ASR 冻结估算按字节折算的是「时长上限」，用上限去撞模型 max_seconds 会把
//     高码率但时长短的合法录音误拒 —— 这里先按音频头探测真实时长，探测不到才退回估算。
//
// 规则来源唯一：model_capabilities.rules。规则缺失（自定义模型未配置）时跳过校验。

const asrProbeHeadBytes = 64 << 10

// asrProbeFullBytes 是保留完整音频字节的上限：平台预设 ASR 文件上限 10MiB，
// 16MiB 足够覆盖完整文件以做 VBR 帧扫描/Ogg 尾页探测；超过上限则退回头部探测。
const asrProbeFullBytes = 16 << 20

// LoadModelRules 读取模型能力规则（model_capabilities.rules 唯一来源）。
// 规则缺失或解析失败返回零值，由调用方按「规则缺失跳过能力校验」处理。
func LoadModelRules(modelID string) modelcap.Rules {
	return loadModelRules(modelID)
}

func loadModelRules(modelID string) modelcap.Rules {
	if db.DB == nil {
		return modelcap.Rules{}
	}
	var row model.ModelCapabilityConfig
	err := db.DB.Where("model_id = ?", strings.TrimSpace(modelID)).First(&row).Error
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return modelcap.Rules{}
		}
		return modelcap.Rules{}
	}
	var rules modelcap.Rules
	if len(row.Rules) > 0 {
		if err := json.Unmarshal(row.Rules, &rules); err != nil {
			return modelcap.Rules{}
		}
	}
	return rules
}

func optionHas(list []modelcap.Option, val string) bool {
	val = strings.TrimSpace(val)
	for _, o := range list {
		if strings.EqualFold(strings.TrimSpace(o.Value), val) {
			return true
		}
	}
	return false
}

func optionValuesText(list []modelcap.Option) string {
	vals := make([]string, 0, len(list))
	for _, o := range list {
		if v := strings.TrimSpace(o.Value); v != "" {
			vals = append(vals, v)
		}
	}
	return strings.Join(vals, " / ")
}

func voiceHas(list []modelcap.VoiceOption, val string) bool {
	for _, o := range list {
		if o.On() && o.Value == val {
			return true
		}
	}
	return false
}

// validateTTSVoice 校验系统音色归属：规则声明了音色列表、voice 非空且不是平台自定义音色
// （ldv_ 前缀）时，必须精确命中启用项。跨模型混用会被上游拒绝，提前在冻结前拦下。
func validateTTSVoice(rules modelcap.Rules, voice string) (errs.Def, bool) {
	r := rules.TTS
	if r == nil || len(r.Voices) == 0 {
		return errs.Def{}, false
	}
	voice = strings.TrimSpace(voice)
	if voice == "" || strings.HasPrefix(voice, "ldv_") {
		return errs.Def{}, false
	}
	if voiceHas(r.Voices, voice) {
		return errs.Def{}, false
	}
	return errs.InvalidParam.WithMessage("音色不属于当前模型支持的音色列表"), true
}

// validateTTSSpeechRequest 按 TTS 规则校验归一化后的字段；返回 ok=false 表示通过。
func validateTTSSpeechRequest(rules modelcap.Rules, fields map[string]any) (errs.Def, bool) {
	r := rules.TTS
	if r == nil {
		return errs.Def{}, false
	}
	str := func(key string) string {
		v, _ := fields[key].(string)
		return strings.TrimSpace(v)
	}
	num := func(key string) (float64, bool) {
		switch v := fields[key].(type) {
		case float64:
			return v, true
		case int:
			return float64(v), true
		case string:
			if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
				return f, true
			}
		}
		return 0, false
	}
	boolVal := func(key string) bool {
		switch v := fields[key].(type) {
		case bool:
			return v
		case string:
			return strings.EqualFold(strings.TrimSpace(v), "true") || strings.TrimSpace(v) == "1"
		}
		return false
	}
	if def, bad := validateTTSVoice(rules, str("voice")); bad {
		return def, true
	}
	if format := str("response_format"); format != "" && len(r.Formats) > 0 && !optionHas(r.Formats, format) {
		return errs.AudioFormatUnsupported.WithMessage("音频格式不被该模型支持，可选：" + optionValuesText(r.Formats)), true
	}
	if v, ok := num("sample_rate"); ok && len(r.SampleRates) > 0 && !optionHas(r.SampleRates, strconv.FormatInt(int64(v), 10)) {
		return errs.InvalidParam.WithMessage("sample_rate 不被该模型支持，可选：" + optionValuesText(r.SampleRates)), true
	}
	if v, ok := num("speed"); ok && r.SpeedRange != nil && (v < r.SpeedRange.Min || v > r.SpeedRange.Max) {
		return errs.InvalidParam.WithMessage("speed 超出模型允许范围"), true
	}
	if v, ok := num("pitch"); ok && r.PitchRange != nil && (v < r.PitchRange.Min || v > r.PitchRange.Max) {
		return errs.InvalidParam.WithMessage("pitch 超出模型允许范围"), true
	}
	if v, ok := num("volume"); ok && r.VolumeRange != nil && (v < r.VolumeRange.Min || v > r.VolumeRange.Max) {
		return errs.InvalidParam.WithMessage("volume 超出模型允许范围"), true
	}
	if instr := str("instruction"); instr != "" && r.InstructionMaxChars > 0 && utf8.RuneCountInString(instr) > r.InstructionMaxChars {
		return errs.InvalidParam.WithMessage("instruction 超过模型允许的最大长度"), true
	}
	if lang := str("language"); lang != "" && len(r.Languages) > 0 && !optionHas(r.Languages, lang) {
		return errs.InvalidParam.WithMessage("language 不在模型支持的语种范围内"), true
	}
	if boolVal("ssml") && !r.Ssml {
		return errs.InvalidParam.WithMessage("该模型不支持 SSML"), true
	}
	return errs.Def{}, false
}

type asrValidationInput struct {
	fields      map[string][]string
	fileName    string
	fileBytes   int64
	head        []byte
	data        []byte
	audioRef    string
	fileFormat  string
	audioFormat string
}

// validateASRRequest 解析 multipart 并按 ASR 规则校验；返回 ok=false 表示通过。
// 探测到真实时长时写回 h.AudioSeconds 供冻结估算使用。
func validateASRRequest(rules modelcap.Rules, body []byte, contentType string, h *relayHead) (errs.Def, bool) {
	r := rules.ASR
	if r == nil {
		return errs.Def{}, false
	}
	in, err := parseASRValidationInput(body, contentType)
	if err != nil {
		return errs.InvalidParam.WithMessage(err.Error()), true
	}
	first := func(name string) string {
		if v := in.fields[name]; len(v) > 0 {
			return strings.TrimSpace(v[0])
		}
		return ""
	}
	hasFile := in.fileBytes > 0
	if !hasFile && in.audioRef == "" {
		return errs.InvalidParam.WithMessage("缺少音频：请上传 file 或提供 audio 公网地址"), true
	}
	format := in.fileFormat
	if format == "" {
		format = in.audioFormat
	}
	if len(r.Formats) > 0 {
		if format == "" {
			return errs.AudioFormatUnsupported.WithMessage("无法判断音频格式，请使用带扩展名的文件名或音频地址"), true
		}
		if !optionHas(r.Formats, format) {
			return errs.AudioFormatUnsupported.WithMessage("音频格式不被该模型支持，可选：" + optionValuesText(r.Formats)), true
		}
	}
	if hasFile {
		if r.MaxFileBytes > 0 && in.fileBytes > r.MaxFileBytes {
			return errs.AudioTooLarge.WithMessage("音频文件超过大小上限"), true
		}
		var secs int64
		if len(in.data) > 0 && int64(len(in.data)) == in.fileBytes {
			secs = AudioDurationSecs(in.data)
		} else {
			secs = AudioDurationSecsSized(in.head, in.fileBytes)
		}
		if secs > 0 && h != nil {
			h.AudioSeconds = secs
		}
		if r.MaxAudioSeconds > 0 && secs > r.MaxAudioSeconds {
			return errs.AudioTooLarge.WithMessage("音频时长超过模型上限，请缩短后重试"), true
		}
	}
	if in.audioRef != "" && !r.AudioURL {
		return errs.InvalidParam.WithMessage("该模型不支持通过 audio 传公网地址，请上传 file"), true
	}
	if in.audioRef != "" {
		if !strings.HasPrefix(in.audioRef, "http://") && !strings.HasPrefix(in.audioRef, "https://") {
			return errs.InvalidParam.WithMessage("audio 必须是公网 http(s) 地址"), true
		}
	}
	respFormat := strings.ToLower(first("response_format"))
	if respFormat == "" {
		respFormat = "json"
	}
	if len(r.ResponseFormats) > 0 && !optionHas(r.ResponseFormats, respFormat) {
		return errs.ResponseFormatUnsupported.WithMessage("返回格式不被该模型支持，可选：" + optionValuesText(r.ResponseFormats)), true
	}
	var hints []string
	hints = append(hints, in.fields["language_hints[]"]...)
	if raw := first("language_hints"); raw != "" {
		var arr []string
		if json.Unmarshal([]byte(raw), &arr) == nil {
			hints = append(hints, arr...)
		} else {
			hints = append(hints, strings.Split(raw, ",")...)
		}
	}
	cleanHints := 0
	for _, h := range hints {
		if strings.TrimSpace(h) != "" {
			cleanHints++
		}
	}
	if r.MaxLanguageHints > 0 && cleanHints > r.MaxLanguageHints {
		return errs.InvalidParam.WithMessage("language_hints 数量超过模型允许上限"), true
	}
	if parseBoolValue(first("speaker_diarization")) && !r.SpeakerDiarization {
		return errs.InvalidParam.WithMessage("该模型不支持说话人分离"), true
	}
	if parseBoolValue(first("keep_dialect")) && !r.KeepDialect {
		return errs.InvalidParam.WithMessage("该模型不支持方言保留"), true
	}
	if !r.Vocabulary && (first("hotwords") != "" || first("vocabulary_id") != "") {
		return errs.InvalidParam.WithMessage("该模型不支持热词表"), true
	}
	var gran []string
	gran = append(gran, in.fields["timestamp_granularities[]"]...)
	if raw := first("timestamp_granularities"); raw != "" {
		var arr []string
		if json.Unmarshal([]byte(raw), &arr) == nil {
			gran = append(gran, arr...)
		} else {
			gran = append(gran, strings.Split(raw, ",")...)
		}
	}
	if len(gran) > 0 && len(r.TimestampGranularities) > 0 {
		for _, g := range gran {
			if s := strings.TrimSpace(g); s != "" && !optionHas(r.TimestampGranularities, s) {
				return errs.InvalidParam.WithMessage("timestamp_granularities 不被该模型支持"), true
			}
		}
	}
	return errs.Def{}, false
}

// validateAudioCaptionRequest 校验 /v1/audio/captions 请求参数（能力规则缺失时跳过）。
func validateAudioCaptionRequest(rules modelcap.Rules, body []byte, contentType string, h *relayHead) (errs.Def, bool) {
	r := rules.AudioCaption
	if r == nil {
		return errs.Def{}, false
	}
	var root map[string]any
	if err := json.Unmarshal(body, &root); err != nil {
		return errs.InvalidParam.WithMessage("请求体不是合法 JSON"), true
	}
	input := map[string]any(nil)
	if m, ok := root["input"].(map[string]any); ok {
		input = m
	}
	fileURL := ""
	if s, ok := root["file_url"].(string); ok {
		fileURL = strings.TrimSpace(s)
	}
	if fileURL == "" && input != nil {
		if s, ok := input["file_url"].(string); ok {
			fileURL = strings.TrimSpace(s)
		}
	}
	if fileURL == "" {
		return errs.InvalidParam.WithMessage("缺少音频地址 file_url"), true
	}
	if !strings.HasPrefix(fileURL, "http://") && !strings.HasPrefix(fileURL, "https://") {
		return errs.InvalidParam.WithMessage("file_url 必须是公网 http(s) 地址"), true
	}
	params := map[string]any(nil)
	if m, ok := root["parameters"].(map[string]any); ok {
		params = m
	}
	boolParam := func(key string) bool {
		if params == nil {
			return false
		}
		switch v := params[key].(type) {
		case bool:
			return v
		case string:
			return strings.EqualFold(strings.TrimSpace(v), "true") || strings.TrimSpace(v) == "1"
		}
		return false
	}
	if boolParam("audio_separation_enabled") && !r.AudioSeparation {
		return errs.InvalidParam.WithMessage("该模型不支持音轨分离"), true
	}
	if params != nil {
		if raw, ok := params["audio_separation_max_spk"]; ok {
			n := int64(0)
			switch v := raw.(type) {
			case float64:
				n = int64(v)
			case int:
				n = int64(v)
			case json.Number:
				parsed, _ := v.Int64()
				n = parsed
			}
			if n > 0 && r.MaxSpeakers > 0 && n > int64(r.MaxSpeakers) {
				return errs.InvalidParam.WithMessage("audio_separation_max_spk 超过模型允许上限"), true
			}
		}
	}
	_ = contentType
	_ = h
	return errs.Def{}, false
}

func parseBoolValue(raw string) bool {
	raw = strings.TrimSpace(raw)
	return strings.EqualFold(raw, "true") || raw == "1"
}

func parseASRValidationInput(body []byte, contentType string) (*asrValidationInput, error) {
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil || strings.TrimSpace(params["boundary"]) == "" {
		return nil, errors.New("语音识别只接受 multipart/form-data 表单")
	}
	in := &asrValidationInput{fields: map[string][]string{}}
	mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	for {
		p, rerr := mr.NextPart()
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, errors.New("multipart 请求体解析失败")
		}
		name := p.FormName()
		filename := p.FileName()
		if filename != "" {
			if name == "file" || name == "audio" {
				head := make([]byte, 0, asrProbeHeadBytes)
				buf := make([]byte, asrProbeHeadBytes)
				var data []byte
				captureFull := true
				total := int64(0)
				for {
					n, rerr := p.Read(buf)
					if n > 0 {
						if len(head) < asrProbeHeadBytes {
							need := asrProbeHeadBytes - len(head)
							if n < need {
								need = n
							}
							head = append(head, buf[:need]...)
						}
						if captureFull {
							if int64(len(data))+int64(n) <= asrProbeFullBytes {
								data = append(data, buf[:n]...)
							} else {
								captureFull = false
								data = nil
							}
						}
						total += int64(n)
					}
					if rerr == io.EOF {
						break
					}
					if rerr != nil {
						return nil, errors.New("读取音频文件失败")
					}
				}
				if int64(len(data)) != total {
					data = nil
				}
				in.fileName = filename
				in.fileBytes = total
				in.head = head
				in.data = data
				in.fileFormat = strings.ToLower(strings.TrimPrefix(filepath.Ext(filename), "."))
			} else {
				_, _ = io.Copy(io.Discard, p)
			}
			continue
		}
		if name == "" {
			continue
		}
		buf, berr := io.ReadAll(io.LimitReader(p, 1<<20))
		if berr != nil {
			return nil, errors.New("multipart 请求体解析失败")
		}
		in.fields[name] = append(in.fields[name], strings.TrimSpace(string(buf)))
	}
	in.audioRef = ""
	if v := in.fields["audio"]; len(v) > 0 {
		in.audioRef = strings.TrimSpace(v[0])
	}
	if in.audioRef != "" {
		clean := in.audioRef
		if idx := strings.IndexByte(clean, '?'); idx >= 0 {
			clean = clean[:idx]
		}
		in.audioFormat = strings.ToLower(strings.TrimPrefix(filepath.Ext(clean), "."))
	}
	return in, nil
}
