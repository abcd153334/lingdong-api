package middleware

import (
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/collab/blobs"
	"lingdong-api/internal/pkg/uploadcfg"
	"lingdong-api/internal/pkg/workslimits"
)

// 请求体上限分两档，**按路径**判定（不看 Content-Type）。
//
// 为什么不能看 Content-Type：旧实现是「路径不以 /v1/ 开头 **且** Content-Type 含
// application/json → 1 MiB，否则 → 上传总上限（默认 201 MiB）」。于是把
// Content-Type 写成 text/plain 就能让一个**未认证**的 /api/portal/auth/login
// 收到 201 MiB —— 一个请求头就把整档防护关掉了。
//
// 现在的判据反向：默认小档，只有明确登记过的大体积入口才放开。
//   - 上传类入口（/v1、/v1beta、/suno 全前缀 + 四个 /api multipart 端点）：
//     UploadBodyCap（上传配置推导的 RequestCap，默认 201 MiB）。
//     /v1 是网关转发入口，Ark 图片端点接受 b64 参考图（10 MB 图内联后 ≈13 MB），
//     按 1 MiB 收会在业务校验前就拒掉合法请求。
//   - 其余全部（门户/管理台 JSON、登录注册、支付回调、未匹配路由）：1 MiB。
//     本项目门户 JSON 入参最大是「粘贴一段提示词」与结构化 spec 表单，1 MiB 远超
//     正常用量；不设上限时一个未认证 POST 只要报个巨大的 Content-Length
//     就能让进程按需撑开内存。
//
// 上传体积的唯一真相源仍是 `uploadcfg`：任何在这里重新写死数字的改动都是回归。
// **新增大体积上传路由必须登记到 uploadExactPaths**，否则会被 1 MiB 卡住。
const (
	// worksUploadChunkBodyLimit 是作品分片上传单片上限（应用层分片 8MiB + 余量）。
	worksUploadChunkBodyLimit = 16 << 20
	portalBodyLimit           = 1 << 20
	// userDataBodyLimit 是用户数据批量写入的精确档（2 MiB）。
	// AI 设置单行上限 512KB，一次 PUT 可能带多条；用默认 1 MiB 会在业务校验前截断。
	userDataBodyLimit = 2 << 20
	// canvasJSONBodyLimit 是画布生成类 JSON 端点的档位（32 MiB）。
	//
	// 白模预演的 run / tool-result / answer 与助手的 run / canvas-result 走 JSON：
	// 载荷已引用化，正常用量远小于 1 MiB，但场景文档与工具结果仍可能超过默认门，
	// 不登记就会在业务校验前被截断成 413。
	canvasJSONBodyLimit = 32 << 20
	// MaxRelayBodyBytes 是 /v1/* JSON 形态请求体的内层上限（relay.readRequest 执行）。
	MaxRelayBodyBytes = 16 << 20
	// MaxChatBodyBytes 是对话补全类请求（/api/canvas-llm 与 relay chat/messages）的请求体上限。
	// 1M 上下文 + 多模态历史可超过数 MiB，必须与执行节点网关、relay 内层共用同一数值。
	MaxChatBodyBytes = 64 << 20
)

// uploadPrefixes 是大体积网关入口的路径前缀。
//
// /v1beta 是 Gemini 协议面，/suno 是音乐任务面 —— 两者都不以 /v1/ 开头，
// 漏登记就会被 1 MiB 卡住（而它们今天本来就是大档）。
var uploadPrefixes = []string{"/v1/", "/v1beta/", "/suno/"}

// uploadExactPaths 是挂在 /api 下的 multipart 上传入口（精确匹配）。
//
// 已枚举全部 FormFile/ParseMultipartForm：file.go(/v1/files)、portal_file.go、
// avatar.go（portal 与 user 两个面的头像端点）、icon.go、video.go(/v1/video/*)、
// relay multipart(/v1/images/edits、/v1/audio/*)、suno.go(/suno/*) ——
// 除下列四条外都在前缀档里。插件内容资产走独立的带参路径，见 bodyLimitFor。
var uploadExactPaths = []string{
	"/api/portal/files",
	"/api/user/chat/attachments",
	"/api/portal/me/avatar",
	"/api/user/me/avatar",
	"/api/admin/icons",
}

// UploadBodyCap 是 multipart 端点（图片/音频/文件上传）的请求体总量上限。
//
// 值来自上传配置（带 3 秒缓存，见 uploadcfg.RequestCapCached）；单独导出是为了让
// relay 在丢弃超限 part 时复用同一个数，不再各写一个常量。
func UploadBodyCap() int64 { return uploadcfg.RequestCapCached() }

// worksAssetBodyLimit 识别作品分享的三种资产上传（PUT .../works/:wid/assets/<kind>）。
//
// 这三条是原始流 PUT，不是 multipart：路径含 app slug 与作品 ID，无法精确枚举，
// 只能按「/api/apps/ + /works/ + 固定后缀」识别。上限与 apps/default/service
// 共用 internal/pkg/workslimits，避免「业务允许 5MB、门只放 1MB」这类分叉。
func worksAssetBodyLimit(path string) (int64, bool) {
	if !strings.HasPrefix(path, "/api/apps/") || !strings.Contains(path, "/works/") {
		return 0, false
	}
	// 分片上传会话（桌面大文件上传）：chunks 为单分片原始流，其余为 JSON 小请求体。
	if strings.Contains(path, "/assets/") && strings.Contains(path, "/upload-sessions") {
		if strings.Contains(path, "/chunks/") {
			return worksUploadChunkBodyLimit, true
		}
		return portalBodyLimit, true
	}
	switch {
	case strings.HasSuffix(path, "/assets/cover"):
		return workslimits.CoverBytes, true
	case strings.HasSuffix(path, "/assets/video"):
		return workslimits.VideoBytes, true
	case strings.HasSuffix(path, "/assets/project"):
		return workslimits.ProjectBytes, true
	}
	return 0, false
}

// canvasBodyLimit 是画布与执行节点通道的档位登记。
//
// 三类入口必须放开，否则会被默认 1 MiB 门截断（handler 内部再包的大上限不生效，
// 因为全局中间件已经在外层限死）：
//   - 工作区/素材库上传与执行节点产物入库（multipart / 原始流）→ 上传总上限；
//   - 项目不可变 blob 原始流上传（`POST .../blobs`）→ blobs.MaxBlobBytes（与 handler 上限同源）；
//   - 白模预演与助手的生成类 JSON（run / tool-result / answer / canvas-result）→ 32 MiB；
//   - 音频/多模态对话（/chat）→ MaxChatBodyBytes（音频 base64 随音频时长增长，1 MiB 会截断）；
//   - 执行节点内部通道（文件读写、产物入库）→ 上传总上限（仅内网可达 + 共享密钥）。
//
// 只登记这些具体路径：画布其余 JSON 端点仍是 1 MiB，避免把整组端点的防护一起放宽。
func canvasBodyLimit(path string) (int64, bool) {
	if strings.HasPrefix(path, "/internal/canvas/") {
		return UploadBodyCap(), true
	}
	if !strings.HasPrefix(path, "/api/canvas/") && !strings.HasPrefix(path, "/api/canvas-desktop/") {
		return 0, false
	}
	switch {
	case strings.HasSuffix(path, "/storage/files"),
		strings.Contains(path, "/media-library"):
		return UploadBodyCap(), true
	case strings.HasSuffix(path, "/blobs"):
		return blobs.MaxBlobBytes, true
	case strings.HasSuffix(path, "/previz/run"),
		strings.HasSuffix(path, "/previz/tool-result"),
		strings.HasSuffix(path, "/previz/answer"),
		strings.HasSuffix(path, "/agent/run"),
		strings.HasSuffix(path, "/agent/canvas-result"),
		strings.HasSuffix(path, "/local-models/jobs"):
		return canvasJSONBodyLimit, true
	case strings.HasSuffix(path, "/chat"):
		return MaxChatBodyBytes, true
	case path == "/api/canvas/audio-captions" || path == "/api/canvas-desktop/audio-captions":
		// 桌面/本地项目音频标注：支持 multipart 音频上传。
		return UploadBodyCap(), true
	case path == "/api/canvas/editor/transcriptions" || path == "/api/canvas-desktop/editor/transcriptions":
		// 桌面本地项目语音转字幕：用户级 multipart 音频上传。
		return UploadBodyCap(), true
	case strings.HasSuffix(path, "/audio-captions"):
		// 项目音频标注：仅 JSON（path/options），放宽到画布生成类档位。
		return canvasJSONBodyLimit, true
	}
	return 0, false
}

// bodyLimitFor 返回该路径的请求体上限。
func bodyLimitFor(path string) int64 {
	if cap, ok := worksAssetBodyLimit(path); ok {
		return cap
	}
	// 用户数据写入：两条凭证面各一条精确路径（Cookie 面 / Bearer 面）。
	if path == "/api/canvas/user-data" || path == "/api/canvas-desktop/user-data" {
		return userDataBodyLimit
	}
	if path == "/api/canvas-llm" || strings.HasPrefix(path, "/api/canvas-llm/") {
		return MaxChatBodyBytes
	}
	// 对话补全协议面与执行节点网关共用同一档上限，覆盖 relay 内层校验之外的入口防护。
	if path == "/v1/chat/completions" || path == "/v1/messages" {
		return MaxChatBodyBytes
	}
	if cap, ok := canvasBodyLimit(path); ok {
		return cap
	}
	for _, p := range uploadPrefixes {
		if strings.HasPrefix(path, p) {
			return UploadBodyCap()
		}
	}
	for _, p := range uploadExactPaths {
		if path == p {
			return UploadBodyCap()
		}
	}
	// 插件内容资产：/api/admin/apps/:id/content-assets。路径含应用 ID，不能进精确表；
	// 漏登记会被 1 MiB 门截断，上传在浏览器侧表现为 ERR_CONNECTION_RESET。
	if strings.HasPrefix(path, "/api/admin/apps/") && strings.HasSuffix(path, "/content-assets") {
		return UploadBodyCap()
	}
	// 管理台本地模型权重上传（multipart POST .../local-models/:modelId/upload）：
	// 权重可达上百 MB，漏登记会被 1 MiB 门截断；只登记这一条路径形状，不放宽用户上传白名单。
	if strings.HasPrefix(path, "/api/admin/apps/") && strings.Contains(path, "/local-models/") &&
		strings.HasSuffix(path, "/upload") {
		return UploadBodyCap()
	}
	return portalBodyLimit
}

// BodyLimit 限制请求体大小（见文件头说明）。
//
// 超限时读取返回 *http.MaxBytesError：relay.readRequest 与各 handler 把它翻译成
// **413**（不是 400）——「太大」和「写错了」是两件要用户做不同动作的事。
func BodyLimit() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Body == nil {
			c.Next()
			return
		}
		limit := bodyLimitFor(c.Request.URL.Path)
		// 大体积/上传路由放宽读 deadline（默认 120s 会掐断慢链路大文件上传）。
		if limit > portalBodyLimit {
			if rc := http.NewResponseController(c.Writer); rc != nil {
				d := uploadReadTimeout()
				if d > 0 {
					_ = rc.SetReadDeadline(time.Now().Add(d))
				} else {
					_ = rc.SetReadDeadline(time.Time{})
				}
			}
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		c.Next()
	}
}

// uploadReadTimeout 解析上传/大请求读超时（秒），默认 600s。
func uploadReadTimeout() time.Duration {
	raw := strings.TrimSpace(os.Getenv("LD_HTTP_UPLOAD_READ_TIMEOUT"))
	if raw == "" {
		return 600 * time.Second
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 600 * time.Second
	}
	if n == 0 {
		return 0
	}
	return time.Duration(n) * time.Second
}
