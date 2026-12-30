package controller

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/assets/brandicon"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/contract"
	iconsvc "lingdong-api/internal/service/icon"
)

// ---- 内部工具 ----

// contractEndpointsOf 返回契约声明的端点键（无契约行 = 无端点）。
func contractEndpointsOf(modelID string) []string {
	facts, err := contract.FactsOf(db.DB, modelID)
	if err != nil {
		return nil
	}
	return contract.OperationEndpointsFromStrings(facts.Operations)
}

// 模态与计费方式的合法性校验已下沉到 modelcfg.Build（schema.AllowsQuotaType 是
// 唯一真相源）：人工保存与 AI 提案必须过同一道闸，而不是各判一次。

// requireModel 取路径模型；不存在返回 404。
func requireModel(c *gin.Context, id string) (*model.Model, bool) {
	var m model.Model
	if err := db.DB.Where("id = ?", id).First(&m).Error; err != nil {
		response.FailDef(c, errs.NotFound)
		return nil, false
	}
	return &m, true
}

// validateIcon 是管理台写路径的图标校验唯一入口：形状 + upload 对象存在性。
//
// 失败时已写响应（icon_invalid / 500），调用方直接 return。
// 用 icon.Validate 而不是 brandicon.Normalize：后者只看形状，会放行一个指向
// 已被清理对象的 upload:<ulid>，落库后对外就是一张 404 坏图。
func validateIcon(c *gin.Context, raw string) (string, bool) {
	v, err := iconsvc.Validate(c.Request.Context(), raw)
	if err == nil {
		return v, true
	}
	if errors.Is(err, brandicon.ErrInvalid) || errors.Is(err, iconsvc.ErrNotFound) {
		response.FailDef(c, errs.IconInvalid)
		return "", false
	}
	response.FailDef(c, errs.Internal)
	return "", false
}

// displayModalityName 把模态枚举翻成中文，用于绑定校验的错误提示。
func displayModalityName(m string) string {
	switch strings.TrimSpace(m) {
	case "chat":
		return "对话"
	case "image":
		return "图像"
	case "video":
		return "视频"
	case "audio":
		return "音频"
	case "asr":
		return "语音识别"
	case "audioCaption":
		return "音频标注"
	case "music":
		return "音乐"
	case "embedding":
		return "向量"
	case "rerank":
		return "重排"
	case "moderation":
		return "审核"
	}
	if m == "" {
		return "未设置"
	}
	return m
}

// bindingCounts 已删除：判据与 modelcfg.BindingStats 是同一份 SQL 实现。
//
// 以前这里另写一遍「启用绑定 ∩ 启用渠道」，与 CountUsableBindings 各演进各的；
// 两处一旦不一致，表现是「列表显示 1 个可用渠道、点启用却报没有可用绑定」，
// 而两段代码看起来都对。现在列表直接调 modelcfg.BindingStats（同一个 bindingStatsTx）。

func randHex(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func randInt(n int) int {
	if n <= 0 {
		return 0
	}
	var b [1]byte
	_, _ = rand.Read(b[:])
	return int(b[0]) % n
}
