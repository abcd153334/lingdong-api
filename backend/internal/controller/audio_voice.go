package controller

import (
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/gateway"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/pagination"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/voice"
)

const audioVoiceMaxUploadBytes = 64 << 20

func failVoiceErr(c *gin.Context, err error) {
	if err == nil {
		gateway.FailDef(c, errs.Internal)
		return
	}
	if def, ok := errs.AsDef(err); ok {
		gateway.FailDef(c, def)
		return
	}
	gateway.FailDef(c, errs.Internal)
}

type voiceDesignRequest struct {
	Model          string `json:"model"`
	Name           string `json:"name"`
	Prompt         string `json:"prompt"`
	PreviewText    string `json:"preview_text"`
	Language       string `json:"language"`
	SampleRate     int    `json:"sample_rate"`
	ResponseFormat string `json:"response_format"`
}

// AudioVoiceDesign 处理 POST /v1/audio/voices/design。
func AudioVoiceDesign(c *gin.Context) {
	k := relay.APIKeyOf(c)
	u := relay.UserOf(c)
	if k == nil || u == nil {
		gateway.FailDef(c, errs.InvalidAPIKey)
		return
	}
	var req voiceDesignRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		gateway.FailDef(c, errs.InvalidParam.WithMessage("请求体不是合法 JSON 对象"))
		return
	}
	v, err := voice.CreateDesign(c.Request.Context(), voice.CreateDesignInput{
		UserID: u.ID, KeyID: k.ID,
		ModelID: req.Model, Name: req.Name, Prompt: req.Prompt, PreviewText: req.PreviewText,
		Language: req.Language, SampleRate: req.SampleRate, ResponseFormat: req.ResponseFormat,
	})
	if err != nil {
		failVoiceErr(c, err)
		return
	}
	gateway.OKStatus(c, http.StatusCreated, v)
}

type voiceCloneJSONRequest struct {
	Model                     string  `json:"model"`
	Name                      string  `json:"name"`
	Audio                     string  `json:"audio"`
	Language                  string  `json:"language"`
	MaxPromptAudioLength      float64 `json:"max_prompt_audio_length"`
	EnablePreprocess          *bool   `json:"enable_preprocess"`
	EnableVolumeNormalization *bool   `json:"enable_volume_normalization"`
}

// AudioVoiceClone 处理 POST /v1/audio/voices/clone（multipart 文件或 JSON 公网地址）。
func AudioVoiceClone(c *gin.Context) {
	k := relay.APIKeyOf(c)
	u := relay.UserOf(c)
	if k == nil || u == nil {
		gateway.FailDef(c, errs.InvalidAPIKey)
		return
	}
	in := voice.CreateCloneInput{UserID: u.ID, KeyID: k.ID}
	if strings.HasPrefix(strings.ToLower(c.GetHeader("Content-Type")), "multipart/form-data") {
		if err := c.Request.ParseMultipartForm(audioVoiceMaxUploadBytes); err != nil {
			gateway.FailDef(c, errs.InvalidParam.WithMessage("multipart 请求体解析失败"))
			return
		}
		in.ModelID = strings.TrimSpace(c.PostForm("model"))
		in.Name = c.PostForm("name")
		in.Language = c.PostForm("language")
		in.AudioURL = strings.TrimSpace(c.PostForm("audio"))
		if raw := strings.TrimSpace(c.PostForm("max_prompt_audio_length")); raw != "" {
			if f, err := strconv.ParseFloat(raw, 64); err == nil {
				in.MaxPromptAudioLength = f
			}
		}
		in.EnablePreprocess = parseBoolPtr(c.PostForm("enable_preprocess"))
		in.EnableVolumeNormalization = parseBoolPtr(c.PostForm("enable_volume_normalization"))
		if fh, err := c.FormFile("audio"); err == nil {
			f, oerr := fh.Open()
			if oerr != nil {
				gateway.FailDef(c, errs.InvalidParam.WithMessage("读取音频文件失败"))
				return
			}
			data, rerr := io.ReadAll(io.LimitReader(f, audioVoiceMaxUploadBytes+1))
			_ = f.Close()
			if rerr != nil {
				gateway.FailDef(c, errs.InvalidParam.WithMessage("读取音频文件失败"))
				return
			}
			if len(data) > audioVoiceMaxUploadBytes {
				gateway.FailDef(c, errs.AudioTooLarge)
				return
			}
			in.AudioBytes = data
			in.AudioFilename = fh.Filename
			// 文件优先：同时带了文本 audio 时忽略文本。
			in.AudioURL = ""
		}
	} else {
		var req voiceCloneJSONRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			gateway.FailDef(c, errs.InvalidParam.WithMessage("请求体不是合法 JSON 对象"))
			return
		}
		in.ModelID = req.Model
		in.Name = req.Name
		in.AudioURL = req.Audio
		in.Language = req.Language
		in.MaxPromptAudioLength = req.MaxPromptAudioLength
		in.EnablePreprocess = req.EnablePreprocess
		in.EnableVolumeNormalization = req.EnableVolumeNormalization
	}
	v, err := voice.CreateClone(c.Request.Context(), in)
	if err != nil {
		failVoiceErr(c, err)
		return
	}
	gateway.OKStatus(c, http.StatusCreated, v)
}

func parseBoolPtr(raw string) *bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	v := strings.EqualFold(raw, "true") || raw == "1"
	return &v
}

// AudioVoiceList 处理 GET /v1/audio/voices。
func AudioVoiceList(c *gin.Context) {
	k := relay.APIKeyOf(c)
	u := relay.UserOf(c)
	if k == nil || u == nil {
		gateway.FailDef(c, errs.InvalidAPIKey)
		return
	}
	p, err := pagination.Parse(c)
	if err != nil {
		gateway.FailDef(c, errs.InvalidParam)
		return
	}
	items, total, err := voice.List(c.Request.Context(), voice.ListFilter{
		UserID: u.ID, ModelID: c.Query("model"), Type: c.Query("type"), Status: c.Query("status"),
		Limit: p.Limit(), Offset: p.Offset(),
	})
	if err != nil {
		failVoiceErr(c, err)
		return
	}
	gateway.OK(c, gin.H{"object": "list", "data": items, "total": total})
}

// AudioVoiceGet 处理 GET /v1/audio/voices/:id。
func AudioVoiceGet(c *gin.Context) {
	k := relay.APIKeyOf(c)
	u := relay.UserOf(c)
	if k == nil || u == nil {
		gateway.FailDef(c, errs.InvalidAPIKey)
		return
	}
	v, err := voice.Get(c.Request.Context(), u.ID, c.Param("id"))
	if err != nil {
		failVoiceErr(c, err)
		return
	}
	gateway.OK(c, v)
}

type voiceUpdateRequest struct {
	Audio string `json:"audio"`
}

// AudioVoiceUpdate 处理 PATCH /v1/audio/voices/:id。
func AudioVoiceUpdate(c *gin.Context) {
	k := relay.APIKeyOf(c)
	u := relay.UserOf(c)
	if k == nil || u == nil {
		gateway.FailDef(c, errs.InvalidAPIKey)
		return
	}
	var req voiceUpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		gateway.FailDef(c, errs.InvalidParam.WithMessage("请求体不是合法 JSON 对象"))
		return
	}
	v, err := voice.Update(c.Request.Context(), u.ID, c.Param("id"), req.Audio)
	if err != nil {
		failVoiceErr(c, err)
		return
	}
	gateway.OK(c, v)
}

// AudioVoiceDelete 处理 DELETE /v1/audio/voices/:id。
func AudioVoiceDelete(c *gin.Context) {
	k := relay.APIKeyOf(c)
	u := relay.UserOf(c)
	if k == nil || u == nil {
		gateway.FailDef(c, errs.InvalidAPIKey)
		return
	}
	if err := voice.Delete(c.Request.Context(), u.ID, c.Param("id")); err != nil {
		failVoiceErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// AudioVoicePreview 处理 GET /v1/audio/voices/:id/preview（API KEY 鉴权，支持 Range）。
func AudioVoicePreview(c *gin.Context) {
	k := relay.APIKeyOf(c)
	u := relay.UserOf(c)
	if k == nil || u == nil {
		gateway.FailDef(c, errs.InvalidAPIKey)
		return
	}
	start, length, ranged := parseRangeHeader(c.GetHeader("Range"))
	rc, size, total, ct, err := voice.OpenPreview(c.Request.Context(), u.ID, c.Param("id"), start, length, ranged)
	if err != nil {
		failVoiceErr(c, err)
		return
	}
	defer rc.Close()
	if ranged && total > 0 && start >= total {
		c.Header("Content-Range", "bytes */"+strconv.FormatInt(total, 10))
		gateway.FailDef(c, errs.RangeNotSatisfiable)
		return
	}
	if c.Request.Method == http.MethodHead {
		writeArtifactMeta(c, total, ct)
		return
	}
	writeArtifact(c, rc, size, ct, start, total, ranged)
}
