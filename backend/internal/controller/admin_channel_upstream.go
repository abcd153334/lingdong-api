package controller

import (
	"errors"
	"strconv"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/audit"
	"lingdong-api/internal/service/channel"
)

// ListChannelUpstreamModels 处理 POST /api/admin/channels/{id}/upstream-models。
//
// 所有渠道都走同一条接口：原生适配器实现 ModelLister 时优先，否则用 OpenAI 兼容兜底。
func ListChannelUpstreamModels(c *gin.Context) {
	id, ok := channelID(c)
	if !ok {
		return
	}
	res, err := channel.PullUpstreamModels(c.Request.Context(), id)
	if err != nil {
		respondUpstreamModelErr(c, err)
		return
	}
	response.OK(c, res)
}

// ImportChannelUpstreamModels 处理 POST /api/admin/channels/{id}/upstream-models/import。
func ImportChannelUpstreamModels(c *gin.Context) {
	id, ok := channelID(c)
	if !ok {
		return
	}
	var req struct {
		Vendor string                        `json:"vendor"`
		Items  []channel.ImportUpstreamModel `json:"items"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	res, err := channel.ImportUpstreamModels(c.Request.Context(), id, req.Vendor, req.Items)
	if err != nil {
		var re *channel.ImportRequestError
		if errors.As(err, &re) {
			response.FailDef(c, errs.InvalidParam.WithMessage(re.Message))
			return
		}
		respondUpstreamModelErr(c, err)
		return
	}
	// 导入会改变模型契约与文档归属：逐个重算，失败只记日志（与人工创建同口径）。
	affected := make([]string, 0, len(res.Created)+len(res.Bound))
	for _, m := range res.Created {
		affected = append(affected, m.ModelID)
	}
	for _, m := range res.Bound {
		affected = append(affected, m.ModelID)
	}
	for _, modelID := range affected {
		rebuildContract(modelID)
	}
	// 契约逐模型重建；目录/定价失效与 Redis 广播只做一次。
	// reconcileDocs 等价于 lifecycle.AfterChange，放在循环里会产生 N 次全局失效。
	afterChange("model.import")

	ids := make([]string, 0, 20)
	for _, modelID := range affected {
		if len(ids) >= 20 {
			break
		}
		ids = append(ids, modelID)
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionModelImport, "channel",
		strconv.FormatUint(id, 10), gin.H{
			"created": len(res.Created), "bound": len(res.Bound),
			"skipped": len(res.Skipped), "failed": len(res.Failed), "models": ids,
		})
	response.OK(c, res)
}

func respondUpstreamModelErr(c *gin.Context, err error) {
	switch {
	case errors.Is(err, channel.ErrNotFound):
		response.FailDef(c, errs.NotFound)
	case errors.Is(err, channel.ErrNoAdapter):
		response.FailDef(c, errs.AdapterUnavailable)
	case errors.Is(err, channel.ErrModelListUnsupported):
		response.FailDef(c, errs.InvalidParam.WithMessage("该渠道的上游没有提供模型列表接口，请使用「新建模型」手动添加"))
	default:
		var unsupported *relay.ProbeUnsupportedError
		if errors.As(err, &unsupported) {
			response.FailDef(c, errs.InvalidParam.WithMessage(
				"上游返回 "+strconv.Itoa(unsupported.StatusCode)+"（未提供模型列表），请使用「新建模型」手动添加"))
			return
		}
		var cfg *relay.ConfigError
		if errors.As(err, &cfg) {
			response.FailDef(c, errs.InvalidParam.WithMessage(cfg.Error()))
			return
		}
		response.FailDef(c, errs.UpstreamBodyError.WithMessage(err.Error()))
	}
}
