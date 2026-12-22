package controller

// 应用品牌信息（对外展示）。与 PUT /admin/apps/{id}（身份字段）分开：
// 一次保存只改一组语义，避免"改个客服邮箱"顺带把名称/自助签发开关写回去。

import (
	"strconv"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	appsvc "lingdong-api/internal/service/app"
	"lingdong-api/internal/service/audit"
)

// adminAppBrandReq 是品牌全量提交体（不含可渲染地址，只收图标令牌）。
type adminAppBrandReq struct {
	DisplayName   string `json:"display_name"`
	Tagline       string `json:"tagline"`
	Intro         string `json:"intro"`
	LogoIcon      string `json:"logo_icon"`
	ContactName   string `json:"contact_name"`
	ContactEmail  string `json:"contact_email"`
	HelpURL       string `json:"help_url"`
	WebURL        string `json:"web_url"`
	WechatQRIcon  string `json:"wechat_qr_icon"`
	QQ            string `json:"qq"`
	ICPFiling     string `json:"icp_filing"`
	WangxinFiling string `json:"wangxin_filing"`
	ModelFiling   string `json:"model_filing"`
}

// AdminAppBrandGet 处理 GET /api/admin/apps/{id}/brand。
//
// 与 PUT 同形（含图标令牌、派生地址与文档摘要）：品牌页签只需这一条，
// 不必为了回填表单去拉一次近 7 日聚合。
func AdminAppBrandGet(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	response.OK(c, appsvc.AdminBrandOf(a, adminIconPath(a.LogoIcon), adminIconPath(a.WechatQRIcon)))
}

// AdminAppBrandUpdate 处理 PUT /api/admin/apps/{id}/brand。
func AdminAppBrandUpdate(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	var req adminAppBrandReq
	if err := c.ShouldBindJSON(&req); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	in, msg := appsvc.NormalizeBrand(appsvc.BrandInput{
		DisplayName: req.DisplayName, Tagline: req.Tagline, Intro: req.Intro,
		LogoIcon: req.LogoIcon, ContactName: req.ContactName, ContactEmail: req.ContactEmail,
		HelpURL: req.HelpURL, WebURL: req.WebURL, WechatQRIcon: req.WechatQRIcon, QQ: req.QQ,
		ICPFiling: req.ICPFiling, WangxinFiling: req.WangxinFiling, ModelFiling: req.ModelFiling,
	})
	if msg != "" {
		response.FailDef(c, errs.InvalidParam.WithMessage(msg))
		return
	}
	if err := appsvc.SaveBrand(c.Request.Context(), db.DB, a.ID, in); err != nil {
		failAppErr(c, err)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionAppBrandUpdate, "app",
		strconv.FormatUint(a.ID, 10), map[string]any{"display_name": in.DisplayName})
	// 公开面的应用行快照要立刻失效，否则品牌最多 10 秒后才会在公开接口上变化
	// （再叠加客户端 max-age，运营会认为"保存了没生效"）。
	appsvc.InvalidateAppPublic()
	// 回显归一化后的值：前端据此更新预览，也避免"提交了什么、存了什么"两套。
	a.DisplayName, a.Tagline, a.Intro, a.LogoIcon = in.DisplayName, in.Tagline, in.Intro, in.LogoIcon
	a.ContactName, a.ContactEmail = in.ContactName, in.ContactEmail
	a.HelpURL, a.WebURL, a.WechatQRIcon, a.QQ = in.HelpURL, in.WebURL, in.WechatQRIcon, in.QQ
	a.ICPFiling, a.WangxinFiling, a.ModelFiling = in.ICPFiling, in.WangxinFiling, in.ModelFiling
	response.OK(c, appsvc.AdminBrandOf(a, adminIconPath(a.LogoIcon), adminIconPath(a.WechatQRIcon)))
}

// AdminAppBrandDocGet 处理 GET /api/admin/apps/{id}/brand/docs/{key}。
func AdminAppBrandDocGet(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	view, err := appsvc.AdminBrandDocOf(a, c.Param("key"))
	if err != nil {
		failAppErr(c, err)
		return
	}
	response.OK(c, view)
}

// AdminAppBrandDocUpdate 处理 PUT /api/admin/apps/{id}/brand/docs/{key}。
func AdminAppBrandDocUpdate(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	var req struct {
		Content string `json:"content"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	updated, err := appsvc.SaveBrandDoc(c.Request.Context(), db.DB, a.ID, c.Param("key"), req.Content)
	if err != nil {
		failAppErr(c, err)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionAppBrandDocUpdate, "app",
		strconv.FormatUint(a.ID, 10), map[string]any{"key": c.Param("key"), "action": "save"})
	appsvc.InvalidateAppPublic()
	view, err := appsvc.AdminBrandDocOf(updated, c.Param("key"))
	if err != nil {
		failAppErr(c, err)
		return
	}
	response.OK(c, view)
}

// AdminAppBrandDocReset 处理 DELETE /api/admin/apps/{id}/brand/docs/{key}：恢复默认模板。
func AdminAppBrandDocReset(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	updated, err := appsvc.ResetBrandDoc(c.Request.Context(), db.DB, a.ID, c.Param("key"))
	if err != nil {
		failAppErr(c, err)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionAppBrandDocUpdate, "app",
		strconv.FormatUint(a.ID, 10), map[string]any{"key": c.Param("key"), "action": "reset"})
	appsvc.InvalidateAppPublic()
	view, err := appsvc.AdminBrandDocOf(updated, c.Param("key"))
	if err != nil {
		failAppErr(c, err)
		return
	}
	response.OK(c, view)
}
