package controller

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/assets/brandicon"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/httpx"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/uploadcfg"
	"lingdong-api/internal/service/audit"
	iconsvc "lingdong-api/internal/service/icon"
	"lingdong-api/internal/service/iconref"
	"lingdong-api/internal/service/storage"
	"lingdong-api/internal/service/upload"
)

// 约定：本文件的**控制台**接口（/api/admin/icons）成功也走 response.OK 信封。
//
// 曾经这两处写成裸 `c.JSON(http.StatusOK, ...)`：失败分支有信封、成功分支没有，
// 前端 parseResponse 拿不到 code 就把 200 判成失败 —— 表现是「图标库永远加载失败」，
// 而页面其它部分完全正常，排查时最容易怀疑网络。该事故由
// success_envelope_gate_test.go（AST 扫描）与 icon_admin_contract_test.go（真 handler）双守。
// 裸 c.JSON 只留给 /v1 网关与二进制响应。

// iconRateLimitPerMin 是图标图片路由的 IP 限流阈值（每分钟）。
//
// 600 而不是 60：门户首屏一次就要 30+ 张图（模型卡片、供应商胶囊、文档站成员表），
// 按 60rpm 分给 /f 直链的口径会把正常浏览打成 429 —— 而 429 的表现是
// "图标时有时无"，比整片不显示更难判断。
const iconRateLimitPerMin = 600

// iconCacheMaxAge 是图标响应的缓存时长（秒）。
//
// 一年 + 内容指纹 ETag：图标内容**永不变化**（内置的是编译进去的字节，
// 上传的是按 sha256 去重的一次性对象，id 与内容一一对应）。
// 刻意不加 `immutable`：那会逼出第二个缓存实现（现有 writeETag 只发 max-age），
// 而一年已经足够让浏览器不再回源。
const iconCacheMaxAge = 31536000

// BrandIconAsset 处理 GET/HEAD /api/icons/b/:key：内置图标（编译进二进制的 PNG）。
//
// 为什么在 engine 根而不在 /api 组：<img src> 带不了 Cookie 之外的任何凭证，
// 而组上的 RateLimit(60rpm) 会被门户首屏打爆（同 /v1/media 的理由与做法）。
func BrandIconAsset(c *gin.Context) {
	if !allowBucket(c.ClientIP(), "icon", iconRateLimitPerMin) {
		c.Header("Retry-After", "60")
		// 图片路由不返回 JSON 错误体：<img> 收到 JSON 只会显示坏图，
		// 而这里唯一有意义的信息就是状态码。
		c.Status(http.StatusTooManyRequests)
		return
	}
	key := strings.TrimSpace(c.Param("key"))
	raw, etag, ok := brandicon.Asset(key)
	if !ok {
		// 不返回 JSON 错误体：与 404 的语义一致，且避免把错误结构暴露给 <img>。
		c.Status(http.StatusNotFound)
		return
	}
	if iconNotModified(c, etag, "image/png") {
		return
	}
	if c.Request.Method == http.MethodHead {
		c.Header("Content-Length", strconv.Itoa(len(raw)))
		c.Status(http.StatusOK)
		return
	}
	c.Data(http.StatusOK, "image/png", raw)
}

// UploadIconAsset 处理 GET/HEAD /api/icons/u/:id：运营上传的图标。
//
// 地址仍是平台路径（iconref 只认 `/api/icons/u/{id}`），但**字节从哪来由记录的后端决定**：
// 云端记录直接 302 到对象存储公开地址（浏览器自己去取，省掉平台这一跳的带宽），
// 本地记录照旧流式输出。
func UploadIconAsset(c *gin.Context) {
	if !allowBucket(c.ClientIP(), "icon", iconRateLimitPerMin) {
		c.Header("Retry-After", "60")
		c.Status(http.StatusTooManyRequests)
		return
	}
	// 先取元数据再决定 302：直接 Open 会白开一次对象流（云端 = 一次跨网往返）再丢弃。
	rec, err := iconsvc.Lookup(c.Request.Context(), strings.TrimSpace(c.Param("id")))
	if err != nil {
		// 存储不可用不能折成 404：那会让运营以为「图标被删了」去重传，
		// 而真实状态是「对象还在桶里，补配置就能读」。
		if errors.Is(err, iconsvc.ErrStorageUnavailable) {
			c.Status(http.StatusServiceUnavailable)
			return
		}
		c.Status(http.StatusNotFound)
		return
	}
	rawVariant := c.Query("variant")
	variant, variantPresent, variantValid := upload.ParsePreviewVariant(rawVariant)
	if !variantValid {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	/* 带 variant 时跳过对象存储 302：由平台同源派生缩略图（图标 ≤512KB；缓存沿用短 TTL）。 */
	if variantPresent && c.Query("download") != "1" && rec.Size <= 32<<20 &&
		strings.HasPrefix(strings.ToLower(rec.MIME), "image/") {
		serveUploadIconVariant(c, rec, variant)
		return
	}
	// ETag 直接由库里的 sha256 派生（与 writeETag 同格式：前 16 字节 = 32 hex 字符）。
	// 不从流里重算：图标最大 512KB，每个请求重算一次哈希纯属浪费，
	// 而 sha256 列在写入时就等于对象内容 —— 真相源只有一个。
	etag := `"` + rec.SHA256 + `"`
	if len(rec.SHA256) >= 32 {
		etag = `"` + rec.SHA256[:32] + `"`
	}
	if iconNotModified(c, etag, rec.MIME) {
		return
	}
	if c.Request.Method == http.MethodHead {
		c.Header("Content-Length", strconv.FormatInt(rec.Size, 10))
		c.Status(http.StatusOK)
		return
	}
	// 302 只给 GET：HEAD 已经在上面按元数据答了 Content-Length，再跳一次没有意义。
	// 缓存 5 分钟而不是一年：切后端后旧地址必须尽快失效，否则浏览器会一直拿着
	// 「本机代理地址」或旧桶地址不放。
	if url, ok := storage.PublicURL(storage.Ref{Backend: rec.StorageBackend, Bucket: rec.StorageBucket, Key: rec.ObjectKey()}); ok {
		c.Header("Cache-Control", "public, max-age=300")
		c.Redirect(http.StatusFound, url)
		return
	}
	body, size, err := iconsvc.OpenRow(c.Request.Context(), rec)
	if err != nil {
		if errors.Is(err, iconsvc.ErrStorageUnavailable) {
			c.Status(http.StatusServiceUnavailable)
			return
		}
		c.Status(http.StatusNotFound)
		return
	}
	defer body.Close()
	c.Header("Content-Length", strconv.FormatInt(size, 10))
	c.Status(http.StatusOK)
	// 写失败无法再改状态码（响应头已发出），只能中断传输；
	// 浏览器侧会看到图裂，与 404 的可见结果一致。
	_, _ = io.Copy(c.Writer, body)
}

// iconNotModified 写图标响应的公共头，并处理条件请求（命中返回 304 + true）。
func iconNotModified(c *gin.Context, etag, mime string) bool {
	c.Header("Content-Type", mime)
	c.Header("Cache-Control", "public, max-age="+strconv.Itoa(iconCacheMaxAge))
	// nosniff 必须有：上传白名单只放 png/jpeg/webp，但少了这个头，
	// 浏览器仍可能按内容猜类型（例如被塞进 HTML 的 polyglot 文件）。
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Disposition", "inline")
	c.Header("ETag", etag)
	if httpx.ETagMatch(c.GetHeader("If-None-Match"), etag) {
		c.Status(http.StatusNotModified)
		return true
	}
	return false
}

// adminIconListResp 是 GET /api/admin/icons 的响应体。
type adminIconListResp struct {
	Builtin  []adminIconBuiltin  `json:"builtin"`
	Uploaded []adminIconUploaded `json:"uploaded"`
}

// adminIconBuiltin 是一条内置图标（选择器用）。
//
// 必须返回 url：本项目的图片地址**只有一个拼接点**（service/iconref），
// 前端不再自己拼前缀。这里是浏览器渲染面，url 是同源相对路径
// （`/api/icons/b/<key>?v=…`）：站点配置的对外 API 域名只给机器面用，
// 否则那个域名一坏，选择器里 72 张图会一起静默回退成首字母，而接口仍是 200。
type adminIconBuiltin struct {
	Key   string `json:"key"`
	Name  string `json:"name"`
	Group string `json:"group"`
	// URL 是这张图的同源相对地址（已带 per-key 版本参数，见 iconref）。
	URL string `json:"url"`
	// Aliases 用于搜索（中文别名），保证是 [] 而非 null。
	Aliases []string `json:"aliases"`
}

// adminIconUploaded 是一条已上传图标。
type adminIconUploaded struct {
	ID   string `json:"id"`
	Icon string `json:"icon"` // upload:<id>：写回实体 icon 列用的令牌
	// URL 是这张图的同源相对地址（前端直接 <img src>）。
	URL  string `json:"url"`
	Size int64  `json:"size"`
	// CreatedAt 是 unix 秒（与项目其余时间字段一致）。
	CreatedAt int64 `json:"created_at"`
}

// ListAdminIcons 处理 GET /api/admin/icons：内置图库 + 最近上传的图标。
func ListAdminIcons(c *gin.Context) {
	rows, err := iconsvc.List(c.Request.Context(), iconsvc.MaxListLimit)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	// 图库只给管理台同源浏览器渲染：直接用 Path 返回同源相对路径，不跟随站点
	// 配置的对外 API 域名（配置域名不可达时选择器仍能正常出图）。
	items := brandicon.List()
	resp := adminIconListResp{
		// 两个数组都必须预分配非 nil：nil 会序列化成 null，前端 .length 抛错 → 选择器白屏。
		Builtin:  make([]adminIconBuiltin, 0, len(items)),
		Uploaded: make([]adminIconUploaded, 0, len(rows)),
	}
	for _, it := range items {
		aliases := it.Aliases
		if aliases == nil {
			aliases = []string{}
		}
		resp.Builtin = append(resp.Builtin, adminIconBuiltin{
			Key: it.Key, Name: it.Name, Group: string(it.Group), Aliases: aliases,
			URL: iconref.Path(brandicon.BuiltinToken(it.Key)),
		})
	}
	for _, r := range rows {
		token := brandicon.UploadToken(r.ID)
		resp.Uploaded = append(resp.Uploaded, adminIconUploaded{
			ID: r.ID, Icon: token, URL: iconref.Path(token), Size: r.Size,
			CreatedAt: r.CreatedAt.Unix(),
		})
	}
	response.OK(c, resp)
}

// UploadAdminIcon 处理 POST /api/admin/icons：multipart 单文件上传（字段名 file）。
//
// 返回 {id, icon, mime, size}：`icon` 是可直接写进实体 icon 列的 token，
// 省掉前端自己拼 `upload:` 前缀（拼错的表现是"上传成功但保存后图标不显示"）。
func UploadAdminIcon(c *gin.Context) {
	uid := c.GetUint64("user_id")
	// 用途优先从 query 读取，便于在解析 multipart 前确定 MaxBytesReader 档位；
	// 缺省回退表单 purpose（兼容既有品牌二维码上传）。
	purposeHint, _ := iconsvc.NormalizePurpose(c.Query("purpose"))
	maxBytes := int64(iconsvc.MaxBytes)
	if purposeHint == iconsvc.PurposeAdBanner {
		maxBytes = int64(iconsvc.AdBannerMaxBytes)
	}
	// 上限 = 用途上限 + 表单额外开销。用 MaxBytesReader 而不是只看 fh.Size：
	// fh.Size 是解析后的声明值，而 MaxBytesReader 在读流时就截断，
	// 否则一个伪造 Content-Length 的大文件会先把内存吃满再被拒。
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes+uploadcfg.UploadOverhead)
	fh, err := c.FormFile("file")
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			response.FailDefMsg(c, errs.FileTooLarge, iconTooLargeMessage(purposeHint))
			return
		}
		response.FailDef(c, errs.FileMissing)
		return
	}
	f, err := fh.Open()
	if err != nil {
		response.FailDef(c, errs.FileMissing)
		return
	}
	defer f.Close()

	rawPurpose := c.PostForm("purpose")
	if strings.TrimSpace(rawPurpose) == "" {
		rawPurpose = c.Query("purpose")
	}
	purpose, ok := iconsvc.NormalizePurpose(rawPurpose)
	if !ok {
		response.FailDef(c, errs.InvalidParam.WithMessage("图片用途不合法"))
		return
	}
	rec, err := iconsvc.SaveWithPurpose(c.Request.Context(), f, fh.Size, uid, purpose)
	if err != nil {
		response.FailDef(c, iconFailDefOf(err, purpose))
		return
	}
	audit.RecordOrWarn(db.DB, uid, audit.ActionIconUpload, "icon", rec.ID,
		gin.H{"mime": rec.MIME, "size": rec.Size, "purpose": rec.Purpose})
	token := brandicon.UploadToken(rec.ID)
	response.OK(c, gin.H{
		"id": rec.ID, "icon": token, "purpose": rec.Purpose,
		// url 与 icon 成对返回：表单里"刚上传完还没保存"这一帧要立刻显示预览，
		// 而该 token 还没经过任何实体的读投影。前端拿它填预览，不自己拼路径。
		"url":  iconref.Path(token),
		"mime": rec.MIME, "size": rec.Size,
		// created_at 是给前端「前插进已上传分组」用的：图库接口有 200 条上限，
		// 只 invalidate 再重拉的话，新图可能排在 200 名之外 —— 用户会以为上传失败。
		"created_at": rec.CreatedAt.Unix(),
	})
}

func iconTooLargeMessage(purpose string) string {
	if purpose == iconsvc.PurposeAdBanner {
		return "广告图片不能超过 5MB"
	}
	return "图标不能超过 512KB"
}

// iconFailDefOf 把图标域错误映射为对外错误码。
//
// 复用文件域的码（415/413/400/502 语义完全一致），只把**文案**换成图标口径：
// 运营看到「不支持的文件类型」时不知道该传什么，
// 而「图标只支持 PNG / JPEG / WebP」是可以直接照做的。
func iconFailDefOf(err error, purpose string) errs.Def {
	ad := purpose == iconsvc.PurposeAdBanner
	switch {
	case errors.Is(err, iconsvc.ErrEmpty):
		return errs.FileEmpty.WithMessage("请选择一个图片文件")
	case errors.Is(err, iconsvc.ErrTooLarge):
		// 与 MaxBytesReader 分支同一句话：同一类失败给出两个说法，
		// 运营会以为是两个问题（一个大、一个"格式不对"）。
		return errs.FileTooLarge.WithMessage(iconTooLargeMessage(purpose))
	case errors.Is(err, iconsvc.ErrTypeUnsupported):
		if ad {
			return errs.FileTypeUnsupported.WithMessage("广告图片只支持 PNG / JPEG / WebP")
		}
		return errs.FileTypeUnsupported.WithMessage("图标只支持 PNG / JPEG / WebP")
	case errors.Is(err, iconsvc.ErrEdgeTooLarge):
		// 与 ErrTooLarge 分开说：两者的处置动作完全不同（一个去压缩/缩小，一个去裁剪），
		// 合成「文件太大」会让人反复压体积却依然传不上去（纯色图压完还是那么像素多）。
		if ad {
			return errs.FileTooLarge.WithMessage("广告图片边长不能超过 4096px，请缩小后再上传")
		}
		return errs.FileTooLarge.WithMessage("图标边长不能超过 1024px，请缩小后再上传")
	case errors.Is(err, iconsvc.ErrStorageNotConfigured):
		return errs.StorageNotConfigured
	case errors.Is(err, iconsvc.ErrStorageUnavailable):
		return errs.StorageUnavailable
	case errors.Is(err, iconsvc.ErrNotFound):
		return errs.FileNotFound
	}
	return errs.Internal
}

// serveUploadIconVariant 运营上传图标的预览变体：公开只读；短 TTL 与图标一致；不跟随 302。
func serveUploadIconVariant(c *gin.Context, rec *model.Icon, variant string) {
	etag := upload.PreviewETag(rec.SHA256, variant)
	upload.WritePreviewHeaders(c.Writer.Header(), variant)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Disposition", "inline")
	c.Header("ETag", etag)
	c.Header("Cache-Control", "public, max-age="+strconv.Itoa(iconCacheMaxAge))
	if match := c.GetHeader("If-None-Match"); httpx.ETagMatch(match, etag) {
		c.Status(http.StatusNotModified)
		return
	}
	body, _, err := iconsvc.OpenRow(c.Request.Context(), rec)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	defer body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(body, 32<<20))
	if readErr != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	out, outMIME, passthrough, _ := upload.RenderPreviewVariant(raw, rec.MIME, variant)
	if passthrough || len(out) == 0 {
		c.Header("Content-Type", rec.MIME)
		c.Header("Content-Length", strconv.Itoa(len(raw)))
		c.Status(http.StatusOK)
		if c.Request.Method != http.MethodHead {
			_, _ = c.Writer.Write(raw)
		}
		return
	}
	c.Header("Content-Type", outMIME)
	c.Header("Content-Length", strconv.Itoa(len(out)))
	c.Status(http.StatusOK)
	if c.Request.Method != http.MethodHead {
		_, _ = c.Writer.Write(out)
	}
}
