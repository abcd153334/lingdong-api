package voice

import (
	"context"
	"net/url"
	"path"
	"strings"
	"unicode/utf8"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/relay"
)

// CreateDesignInput 是音色设计请求。
type CreateDesignInput struct {
	UserID         uint64
	KeyID          uint64
	ModelID        string
	Name           string
	Prompt         string
	PreviewText    string
	Language       string
	SampleRate     int
	ResponseFormat string
}

// CreateCloneInput 是音色复刻请求（multipart 传 AudioBytes，JSON 传 AudioURL）。
type CreateCloneInput struct {
	UserID                    uint64
	KeyID                     uint64
	ModelID                   string
	Name                      string
	Language                  string
	AudioURL                  string
	AudioBytes                []byte
	AudioFilename             string
	MaxPromptAudioLength      float64
	EnablePreprocess          *bool
	EnableVolumeNormalization *bool
}

func optionValues(options []modelcap.Option) []string { return modelcap.Values(options) }

func containsString(values []string, target string) bool {
	for _, v := range values {
		if strings.EqualFold(strings.TrimSpace(v), strings.TrimSpace(target)) {
			return true
		}
	}
	return false
}

// CreateDesign 创建音色设计资源。
func CreateDesign(ctx context.Context, in CreateDesignInput) (*View, error) {
	if err := validateVoiceText(in.Name, in.ModelID, in.Prompt, in.PreviewText, in.Language, in.ResponseFormat); err != nil {
		return nil, err
	}
	modelID := strings.TrimSpace(in.ModelID)
	if modelID == "" {
		return nil, errs.InvalidParam.WithMessage("缺少 model")
	}
	if err := requireModelEnabled(modelID); err != nil {
		return nil, err
	}
	rules, err := loadRules(modelID)
	if err != nil {
		return nil, err
	}
	if rules.TTS == nil || rules.TTS.VoiceDesign == nil || !rules.TTS.VoiceDesign.Enabled {
		return nil, errs.VoiceOperationUnsupported
	}
	design := rules.TTS.VoiceDesign
	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" {
		return nil, errs.InvalidParam.WithMessage("prompt 不能为空")
	}
	if design.MaxPromptChars > 0 && utf8.RuneCountInString(prompt) > design.MaxPromptChars {
		return nil, errs.InvalidParam.WithMessage("prompt 超过模型允许的最大长度")
	}
	previewText := strings.TrimSpace(in.PreviewText)
	if previewText != "" {
		n := utf8.RuneCountInString(previewText)
		if design.MinPreviewChars > 0 && n < design.MinPreviewChars {
			return nil, errs.InvalidParam.WithMessage("preview_text 低于模型允许的最小长度")
		}
		if design.MaxPreviewChars > 0 && n > design.MaxPreviewChars {
			return nil, errs.InvalidParam.WithMessage("preview_text 超过模型允许的最大长度")
		}
	}
	language := strings.TrimSpace(in.Language)
	if language != "" {
		if langs := optionValues(design.Languages); len(langs) > 0 && !containsString(langs, language) {
			return nil, errs.InvalidParam.WithMessage("language 不在模型支持的语种范围内")
		}
	}
	if in.SampleRate > 0 {
		if rates := optionValues(design.SampleRates); len(rates) > 0 && !containsString(rates, itoa(in.SampleRate)) {
			return nil, errs.InvalidParam.WithMessage("sample_rate 不在模型支持的采样率范围内")
		}
	}
	format := strings.TrimSpace(in.ResponseFormat)
	if format != "" {
		if formats := optionValues(design.PreviewFormats); len(formats) > 0 && !containsString(formats, format) {
			return nil, errs.AudioFormatUnsupported
		}
	}
	if err := checkQuota(in.UserID); err != nil {
		return nil, err
	}
	cand, err := pickVoiceCandidate(modelID)
	if err != nil {
		return nil, err
	}
	va, cfg, err := adapterForCandidate(cand)
	if err != nil {
		return nil, err
	}
	id := newVoiceID()
	prefix := upstreamPrefix(id)
	req := &relay.VoiceCreateRequest{
		Kind:          TypeDesign,
		UpstreamModel: cand.UpstreamModel,
		Prefix:        prefix,
		Name:          strings.TrimSpace(in.Name),
		Prompt:        prompt,
		PreviewText:   previewText,
		LanguageHints: languageHints(language),
		SampleRate:    in.SampleRate,
		PreviewFormat: format,
	}
	res, err := va.CreateVoice(ctx, cfg, req)
	if err != nil {
		return nil, voiceUpstreamError("create_design", "", err, errs.VoiceCreateFailed)
	}
	if res == nil || strings.TrimSpace(res.VoiceID) == "" {
		return nil, errs.VoiceCreateFailed
	}
	status := mapUpstreamStatus(res.Status)
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = defaultVoiceName(TypeDesign, id)
	}
	rec := &model.AudioVoice{
		ID: id, UserID: in.UserID, CreatedKeyID: in.KeyID,
		ModelID: modelID, Type: TypeDesign, Name: name,
		Status: status, ErrorCode: res.ErrorCode,
		ChannelID: cand.Channel.ID, AdapterID: cand.AdapterID,
		UpstreamVoiceID: res.VoiceID, UpstreamModel: cand.UpstreamModel,
		Language: language,
		Params: paramsJSON(map[string]any{
			"prompt_chars":    utf8.RuneCountInString(prompt),
			"preview_chars":   utf8.RuneCountInString(previewText),
			"language":        language,
			"sample_rate":     in.SampleRate,
			"response_format": format,
		}),
	}
	storePreview(ctx, rec, res.PreviewAudio, previewContentType(format, res.PreviewContentType))
	if err := db.DB.WithContext(ctx).Create(rec).Error; err != nil {
		return nil, err
	}
	v := viewOf(rec)
	return &v, nil
}

// CreateClone 创建音色复刻资源。
func CreateClone(ctx context.Context, in CreateCloneInput) (*View, error) {
	if err := validateVoiceText(in.Name, in.ModelID, in.Language, in.AudioURL, in.AudioFilename); err != nil {
		return nil, err
	}
	modelID := strings.TrimSpace(in.ModelID)
	if modelID == "" {
		return nil, errs.InvalidParam.WithMessage("缺少 model")
	}
	if err := requireModelEnabled(modelID); err != nil {
		return nil, err
	}
	rules, err := loadRules(modelID)
	if err != nil {
		return nil, err
	}
	if rules.TTS == nil || rules.TTS.VoiceClone == nil || !rules.TTS.VoiceClone.Enabled {
		return nil, errs.VoiceOperationUnsupported
	}
	clone := rules.TTS.VoiceClone
	audioURL := strings.TrimSpace(in.AudioURL)
	hasBytes := len(in.AudioBytes) > 0
	if hasBytes && audioURL != "" {
		return nil, errs.InvalidParam.WithMessage("audio 只能二选一：上传文件或传公网地址")
	}
	if !hasBytes && audioURL == "" {
		return nil, errs.InvalidParam.WithMessage("缺少 audio（音频文件或公网地址）")
	}
	audioFormat := ""
	if hasBytes {
		if clone.MaxAudioBytes > 0 && int64(len(in.AudioBytes)) > clone.MaxAudioBytes {
			return nil, errs.AudioTooLarge
		}
		audioFormat = strings.ToLower(strings.TrimPrefix(path.Ext(in.AudioFilename), "."))
		if audioFormat == "" {
			audioFormat = sniffAudioFormat(in.AudioBytes)
			if audioFormat == "" {
				return nil, errs.InvalidParam.WithMessage("无法判断参考音频格式，请使用 wav/mp3/m4a 文件")
			}
		}
		if formats := optionValues(clone.AudioFormats); len(formats) > 0 && !containsString(formats, audioFormat) {
			return nil, errs.AudioFormatUnsupported
		}
	} else {
		u, perr := url.Parse(audioURL)
		if perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, errs.InvalidParam.WithMessage("audio 必须是公网 http(s) 地址")
		}
		audioFormat = strings.ToLower(strings.TrimPrefix(path.Ext(u.Path), "."))
		if audioFormat != "" {
			if formats := optionValues(clone.AudioFormats); len(formats) > 0 && !containsString(formats, audioFormat) {
				return nil, errs.AudioFormatUnsupported
			}
		}
	}
	language := strings.TrimSpace(in.Language)
	if language != "" {
		if langs := optionValues(clone.Languages); len(langs) > 0 && !containsString(langs, language) {
			return nil, errs.InvalidParam.WithMessage("language 不在模型支持的语种范围内")
		}
	}
	if in.MaxPromptAudioLength > 0 {
		if clone.MinAudioSeconds > 0 && in.MaxPromptAudioLength < clone.MinAudioSeconds {
			return nil, errs.InvalidParam.WithMessage("max_prompt_audio_length 低于模型允许的最小值")
		}
		if clone.MaxAudioSeconds > 0 && in.MaxPromptAudioLength > clone.MaxAudioSeconds {
			return nil, errs.InvalidParam.WithMessage("max_prompt_audio_length 超过模型允许的最大值")
		}
	}
	if in.EnablePreprocess != nil && *in.EnablePreprocess && !clone.EnablePreprocess {
		return nil, errs.InvalidParam.WithMessage("该模型不支持 enable_preprocess")
	}
	if in.EnableVolumeNormalization != nil && *in.EnableVolumeNormalization && !clone.EnableVolumeNormalization {
		return nil, errs.InvalidParam.WithMessage("该模型不支持 enable_volume_normalization")
	}
	if err := checkQuota(in.UserID); err != nil {
		return nil, err
	}
	cand, err := pickVoiceCandidate(modelID)
	if err != nil {
		return nil, err
	}
	va, cfg, err := adapterForCandidate(cand)
	if err != nil {
		return nil, err
	}
	id := newVoiceID()
	prefix := upstreamPrefix(id)
	req := &relay.VoiceCreateRequest{
		Kind:                      TypeClone,
		UpstreamModel:             cand.UpstreamModel,
		Prefix:                    prefix,
		Name:                      strings.TrimSpace(in.Name),
		LanguageHints:             languageHints(language),
		AudioURL:                  audioURL,
		AudioBytes:                in.AudioBytes,
		AudioMime:                 previewContentType(audioFormat, ""),
		AudioFormat:               audioFormat,
		MaxPromptAudioLength:      in.MaxPromptAudioLength,
		EnablePreprocess:          in.EnablePreprocess,
		EnableVolumeNormalization: in.EnableVolumeNormalization,
	}
	res, err := va.CreateVoice(ctx, cfg, req)
	if err != nil {
		return nil, voiceUpstreamError("create_clone", "", err, errs.VoiceCreateFailed)
	}
	if res == nil || strings.TrimSpace(res.VoiceID) == "" {
		return nil, errs.VoiceCreateFailed
	}
	status := mapUpstreamStatus(res.Status)
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = defaultVoiceName(TypeClone, id)
	}
	rec := &model.AudioVoice{
		ID: id, UserID: in.UserID, CreatedKeyID: in.KeyID,
		ModelID: modelID, Type: TypeClone, Name: name,
		Status: status, ErrorCode: res.ErrorCode,
		ChannelID: cand.Channel.ID, AdapterID: cand.AdapterID,
		UpstreamVoiceID: res.VoiceID, UpstreamModel: cand.UpstreamModel,
		Language: language,
		Params: paramsJSON(map[string]any{
			"audio_format":      audioFormat,
			"audio_bytes":       len(in.AudioBytes),
			"audio_url":         audioURL != "",
			"language":          language,
			"max_prompt_length": in.MaxPromptAudioLength,
		}),
	}
	storePreview(ctx, rec, res.PreviewAudio, previewContentType("mp3", res.PreviewContentType))
	if err := db.DB.WithContext(ctx).Create(rec).Error; err != nil {
		return nil, err
	}
	v := viewOf(rec)
	return &v, nil
}

func languageHints(language string) []string {
	if strings.TrimSpace(language) == "" {
		return nil
	}
	return []string{language}
}

func defaultVoiceName(kind, id string) string {
	short := strings.TrimPrefix(id, "ldv_")
	if len(short) > 6 {
		short = short[len(short)-6:]
	}
	if kind == TypeDesign {
		return "设计音色-" + short
	}
	return "复刻音色-" + short
}

// sniffAudioFormat 按字节魔数识别复刻参考音频格式（仅支持 wav/mp3/m4a）；
// 文件名缺扩展名时用它避免拼出 application/octet-stream 的 Data URI。
func sniffAudioFormat(data []byte) string {
	switch {
	case len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WAVE":
		return "wav"
	case len(data) >= 3 && string(data[0:3]) == "ID3":
		return "mp3"
	case len(data) >= 2 && data[0] == 0xFF && data[1]&0xE0 == 0xE0:
		return "mp3"
	case len(data) >= 8 && string(data[4:8]) == "ftyp":
		return "m4a"
	}
	return ""
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
