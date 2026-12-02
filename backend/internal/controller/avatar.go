package controller

import (
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/uploadcfg"
	"lingdong-api/internal/service/upload"
)

// 头像上传的请求体门 = 头像上限 + 表单额外开销。
//
// 为什么不用 uploadcfg.RequestCapCached()：那是「所有上传类共享的外门」，等于把
// 头像上限绑在运营可调的图片上限上 —— 运营把图片上限调到 0.5MB，1MB 的头像就传不上，
// 报错还是「文件超过单文件上限」。图标同理（icon.go 用自己的 MaxBytes）。
const avatarBodyCap = upload.AvatarMaxBytes + uploadcfg.UploadOverhead

// 头像的**唯一写实现**：门户面（/api/portal/me/avatar，Cookie+CSRF）与开放面
// （/api/user/me/avatar，仅会话票）共用这一份 —— 两个凭证面对同一动作的
// 校验、编码、落库、响应形状必须完全一致，否则「同一个头像」在两个面表现不同。
//
// 头像**不落对象存储**：编码成 data URL 直接写 users.avatar，换头像就是覆盖同一个标量，
// 没有孤儿对象、没有删除复核、也不依赖存储后端是否配置好。
// 资料性自助变更，不写审计/事件（口径同 key.* 自助动作，api_key.go:460）。
func avatarApply(c *gin.Context, uid uint64) {
	if uid == 0 {
		response.FailDef(c, errs.Unauthorized)
		return
	}
	// MaxBytesReader 在读流时截断：只看 fh.Size 会被伪造的 Content-Length 绕过，
	// 大文件会先把内存吃满再被拒。
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, avatarBodyCap)
	fh, err := c.FormFile("file")
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			response.FailDefMsg(c, errs.FileTooLarge, "头像不能超过 2MB")
			return
		}
		response.FailDef(c, errs.FileMissing)
		return
	}
	if fh.Size > upload.AvatarMaxBytes {
		response.FailDefMsg(c, errs.FileTooLarge, "头像不能超过 2MB")
		return
	}
	f, err := fh.Open()
	if err != nil {
		response.FailDef(c, errs.FileMissing)
		return
	}
	defer f.Close()

	// 多读 1 字节用于判超限：fh.Size 是 multipart 头里的声明值，不可信。
	raw, err := io.ReadAll(io.LimitReader(f, upload.AvatarMaxBytes+1))
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if len(raw) > upload.AvatarMaxBytes {
		response.FailDefMsg(c, errs.FileTooLarge, "头像不能超过 2MB")
		return
	}

	dataURL, err := upload.EncodeAvatar(raw)
	if err != nil {
		response.FailDef(c, avatarFailDefOf(err))
		return
	}
	if err := db.DB.Model(&model.User{}).Where("id = ?", uid).Update("avatar", dataURL).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, gin.H{"avatar_url": dataURL})
}

// avatarClear 是删除头像的唯一实现：清空标量，前端/接入方回落默认头像。
//
// 返回 200 + `{avatar_url: ""}` 而不是 204：前端的 `parseResponse` 没有 204 分支，
// 204 会被判成「HTTP 204」错误 —— 删除成功却弹失败提示。
func avatarClear(c *gin.Context, uid uint64) {
	if uid == 0 {
		response.FailDef(c, errs.Unauthorized)
		return
	}
	if err := db.DB.Model(&model.User{}).Where("id = ?", uid).Update("avatar", "").Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, gin.H{"avatar_url": ""})
}

// AvatarUpload 处理 POST /api/portal/me/avatar（浏览器面：Cookie + CSRF）。
func AvatarUpload(c *gin.Context) {
	avatarApply(c, c.GetUint64("user_id"))
}

// AvatarDelete 处理 DELETE /api/portal/me/avatar（浏览器面）。
func AvatarDelete(c *gin.Context) {
	avatarClear(c, c.GetUint64("user_id"))
}

// UserAvatarUpload 处理 POST /api/user/me/avatar（开放面：仅会话票）。
//
// 与门户端点是**同一个动作的两个凭证面**：校验、编码、落库、响应形状完全一致。
// API KEY（自建/托管）被 SessionTokenAuth 中间件自动拒为 403 session_required ——
// 头像属于用户 PII，"应用密钥泄露不应升级为用户身份泄露"的边界与 self 的
// avatar_url 置空（user_api.go）同一条线，不在 handler 里重复判定。
func UserAvatarUpload(c *gin.Context) {
	avatarApply(c, c.GetUint64("user_id"))
}

// UserAvatarDelete 处理 DELETE /api/user/me/avatar（开放面）。幂等：无头像时同样返回成功。
func UserAvatarDelete(c *gin.Context) {
	avatarClear(c, c.GetUint64("user_id"))
}

// avatarFailDefOf 把编码域哨兵映射为对外错误码。
//
// 文案固定「头像口径」：用户看到「不支持的文件类型」并不知道该传什么，
// 而「头像只支持 PNG / JPEG / WebP」可以直接照做。
func avatarFailDefOf(err error) errs.Def {
	switch {
	case errors.Is(err, upload.ErrAvatarType):
		return errs.FileTypeUnsupported.WithMessage("头像只支持 PNG / JPEG / WebP")
	case errors.Is(err, upload.ErrAvatarEmpty):
		return errs.FileEmpty.WithMessage("请选择一个图片文件")
	case errors.Is(err, upload.ErrAvatarPixels):
		return errs.FileTooLarge.WithMessage("图片尺寸过大，请先缩小")
	case errors.Is(err, upload.ErrAvatarBroken):
		return errs.InvalidParam.WithMessage("图片解析失败，请换一张")
	case errors.Is(err, upload.ErrAvatarTooBig):
		return errs.InvalidParam.WithMessage("图片仍过大，请换一张")
	default:
		return errs.Internal
	}
}
