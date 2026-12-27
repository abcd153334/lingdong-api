// Package canvasapi 提供画布服务端能力：云端项目、协作文档/任务、工作区路径/blob、
// 媒体与作品打包，以及管理台的云项目管理。
//
// 单一真相（与 `docs/impl/canvas/collab.md` 一致）：
//   - 云端项目元数据（名称/设置/状态/revision）唯一写入点是 `canvas_projects`；
//   - 项目归属与权限唯一真相是 `project_members`；
//   - 文件真相是 `workspace_paths` + 不可变 `blobs`；输出投影是 `project_outputs`；
//   - 任务真相是 `canvas_tasks`（事件走统一 WS 通道）；
//   - `project.json` 是**物化投影**，由本包根据 DB 生成并写入路径索引。
//
// 路径规则：所有 API 只接受相对画布根的路径；拒绝绝对路径、`..`、控制字符、
// Windows 保留名与 ADS。
package canvasapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"lingdong-api/internal/collab/blobs"
	"lingdong-api/internal/db"
	"lingdong-api/internal/gateway"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/storageerr"
	"lingdong-api/internal/service/storageusage"
)

// maxTextBytes 是文本/JSON 单文件上限（与契约的 1MiB 请求体门一致）。
const maxTextBytes = 1 << 20

// maxBinaryBytes 是 GLB 等磁盘二进制的单文件上限。
const maxBinaryBytes = 512 << 20

// revisionOf 返回 `sha256(bytes)[:32]`；与桌面 `canvas-workspace.ts` 完全一致。
//
// 为什么不是前 16 位：桌面已经在用 32 位，改成 16 会与既有文件的 revision 对不上，
// 表现为「每次保存都冲突」。
func revisionOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:32]
}

// 受支持的文本编码。
const (
	encUTF8    = "utf-8"
	encUTF8BOM = "utf-8-bom"
	encUTF16LE = "utf-16le"
	encUTF16BE = "utf-16be"
)

var errPathInvalid = errors.New("canvas: path invalid")

// windowsReserved 是 Windows 保留设备名（大小写不敏感，含扩展名前的部分）。
var windowsReserved = map[string]struct{}{
	"con": {}, "prn": {}, "aux": {}, "nul": {},
	"com1": {}, "com2": {}, "com3": {}, "com4": {}, "com5": {}, "com6": {}, "com7": {}, "com8": {}, "com9": {},
	"lpt1": {}, "lpt2": {}, "lpt3": {}, "lpt4": {}, "lpt5": {}, "lpt6": {}, "lpt7": {}, "lpt8": {}, "lpt9": {},
}

// normalizeRel 校验并归一化相对路径。
//
// 返回空串表示「画布根」（合法，用于 list）。
func normalizeRel(raw string) (string, error) {
	p := strings.ReplaceAll(raw, "\\", "/")
	if p == "" {
		return "", nil
	}
	// 只有空串代表根；纯空白是错误输入，不能当作空路径放行。
	if strings.TrimSpace(p) == "" {
		return "", errPathInvalid
	}
	if strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\x00") {
		return "", errPathInvalid
	}
	// 控制字符（含 \r\n\t）一律拒绝：它们会让日志/HTTP 头/文件名出现不可见歧义。
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return "", errPathInvalid
		}
	}
	// Windows 盘符（`C:`）与 ADS（`file:stream`）：`:` 在任何段内都不允许。
	if strings.Contains(p, ":") {
		return "", errPathInvalid
	}
	clean := path.Clean(p)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", errPathInvalid
	}
	for _, seg := range strings.Split(clean, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", errPathInvalid
		}
		// 尾部点/空格在 Windows 上会被静默截断，导致「写入 A 读到 B」。
		if strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
			return "", errPathInvalid
		}
		base := seg
		if idx := strings.IndexByte(base, '.'); idx >= 0 {
			base = base[:idx]
		}
		if _, bad := windowsReserved[strings.ToLower(base)]; bad {
			return "", errPathInvalid
		}
	}
	return clean, nil
}

/* ------------------------------------------------------------------ 文本编码 */

type decodedText struct {
	Text     string
	Encoding string
}

func decodeText(raw []byte) decodedText {
	switch {
	case len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF:
		return decodedText{Text: string(raw[3:]), Encoding: encUTF8BOM}
	case len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE:
		return decodedText{Text: decodeUTF16(raw[2:], false), Encoding: encUTF16LE}
	case len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF:
		return decodedText{Text: decodeUTF16(raw[2:], true), Encoding: encUTF16BE}
	default:
		return decodedText{Text: string(raw), Encoding: encUTF8}
	}
}

func decodeUTF16(b []byte, bigEndian bool) string {
	units := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		if bigEndian {
			units = append(units, uint16(b[i])<<8|uint16(b[i+1]))
		} else {
			units = append(units, uint16(b[i+1])<<8|uint16(b[i]))
		}
	}
	return string(utf16.Decode(units))
}

// encodeText 按请求编码写出；未知编码按 UTF-8（不静默改成 BOM 变体）。
func encodeText(text, encoding string) []byte {
	switch encoding {
	case encUTF8BOM:
		out := make([]byte, 0, len(text)+3)
		out = append(out, 0xEF, 0xBB, 0xBF)
		return append(out, text...)
	case encUTF16LE, encUTF16BE:
		units := utf16.Encode([]rune(text))
		out := make([]byte, 0, len(units)*2+2)
		if encoding == encUTF16LE {
			out = append(out, 0xFF, 0xFE)
		} else {
			out = append(out, 0xFE, 0xFF)
		}
		for _, u := range units {
			if encoding == encUTF16LE {
				out = append(out, byte(u), byte(u>>8))
			} else {
				out = append(out, byte(u>>8), byte(u))
			}
		}
		return out
	default:
		return []byte(text)
	}
}

func validEncoding(enc string) bool {
	switch enc {
	case encUTF8, encUTF8BOM, encUTF16LE, encUTF16BE:
		return true
	}
	return false
}

/* -------------------------------------------------------------- 响应/错误助手 */

// fail 把内部错误映射为统一信封。
//
// 路径类错误统一 400 `canvas.path_invalid`：前端据此阻止操作并提示，而不是显示
// 原始 Go 错误（那样会泄露绝对路径）。
func fail(c *gin.Context, err error) {
	// 存储配额/未开通：按矩阵映射并附动态 L1 文案（唯一来源 storageusage）。
	if errors.Is(err, storageusage.ErrStorageDisabled) {
		response.FailDefMsg(c, errs.StorageDisabled, storageusage.FormatQuotaMessage(err, 0))
		return
	}
	if errors.Is(err, storageusage.ErrQuotaExceeded) {
		response.FailDefMsg(c, errs.CanvasStorageQuota, storageusage.FormatQuotaMessage(err, 0))
		return
	}
	if def, ok := errs.AsDef(err); ok {
		response.FailDef(c, def)
		return
	}
	// 存储错误必须按 storageerr 的唯一映射返回：对象不存在是 404，后端缺失是 503
	// storage_backend_missing，临时不可用才是 503 storage_unavailable；不能一律落到 500。
	if def, ok := storageerr.Def(err); ok {
		log := logger.L().With(
			zap.String("request_id", gateway.RequestIDOf(c)),
			zap.String("path", c.Request.URL.Path),
			zap.Error(err))
		if def.HTTP >= 500 {
			log.Error("画布资源存储访问失败")
		} else {
			log.Warn("画布资源不可用")
		}
		response.FailDef(c, def)
		return
	}
	switch {
	case errors.Is(err, errPathInvalid):
		response.FailDef(c, errs.CanvasPathInvalid)
	case errors.Is(err, os.ErrNotExist):
		// 文件不存在用 not_found；项目不存在由 loadProject 单独给出 project_not_found。
		response.FailDef(c, errs.NotFound)
	case errors.Is(err, errTextTooLarge):
		response.FailDef(c, errs.CanvasFileTooLarge)
	case errors.Is(err, errBinaryTooLarge):
		response.FailDef(c, errs.CanvasFileTooLarge)
	default:
		// 兜底 500 必须留痕：否则调用方只看到 internal_error，根因无处可查。
		logger.L().Error("画布请求失败",
			zap.String("request_id", gateway.RequestIDOf(c)),
			zap.String("path", c.Request.URL.Path),
			zap.Error(err))
		response.FailDef(c, errs.Internal)
	}
}

var (
	errTextTooLarge   = errors.New("canvas: text too large")
	errBinaryTooLarge = errors.New("canvas: binary too large")
)

// jsonBody 读取并解析 JSON 请求体（上限由 gin 的 MaxBytesReader 在路由层设置）。
func jsonBody(c *gin.Context, out any) bool {
	if err := c.ShouldBindJSON(out); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return false
	}
	return true
}

// projectSettings 是 `canvas_projects.settings` 的读写视图。
//
// 只做「原样保存/原样下发」：设置项由前端与契约定义，服务端不理解字段语义，
// 因此新增设置项不需要改这里。
func projectSettings(raw []byte) map[string]any {
	if len(raw) == 0 {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

// canvasProjectSchemaVersion 是物化 `project.json` 写入的 `schema_version`。
//
// 必须与桌面 `packages/core/src/documents/schema-versions.ts` 的 `SCHEMA_VERSIONS.project` 一致：
// 作品包（zip）里的 project.json 要能被桌面克隆后按当前版本打开，缺这个字段时桌面判不出版本。
const canvasProjectSchemaVersion = 1

// projectJSONView 是 `project.json` 物化投影的形状。
//
// 字段名与桌面 `project.json` 对齐（`id/name/settings/updated_at/mode/origin/cloud_id`），
// 桌面云缓存直接读它；**DB 仍是真相**，这里只是投影。
type projectJSONView struct {
	SchemaVersion int            `json:"schema_version"`
	ID            string         `json:"id"`
	Name          string         `json:"name"`
	Mode          string         `json:"mode"`
	Origin        string         `json:"origin"`
	CloudID       string         `json:"cloud_id"`
	EpisodeCount  int            `json:"episode_count"`
	AspectRatio   string         `json:"aspect_ratio,omitempty"`
	StyleName     string         `json:"style_name,omitempty"`
	Settings      map[string]any `json:"settings"`
	UpdatedAt     string         `json:"updated_at"`
	CreatedAt     string         `json:"created_at"`
}

func materializeProjectJSON(p *projectRow) ([]byte, error) {
	settings := projectSettings(p.Settings)
	view := projectJSONView{
		SchemaVersion: canvasProjectSchemaVersion,
		ID:            p.ID,
		Name:          p.Name,
		Mode:          "canvas",
		Origin:        "cloud",
		CloudID:       p.ID,
		EpisodeCount:  0,
		AspectRatio:   stringOf(settings, "aspectRatio", "aspect_ratio"),
		StyleName:     stringOf(settings, "styleName", "style_name"),
		Settings:      settings,
		UpdatedAt:     p.UpdatedAt.UTC().Format(time.RFC3339),
		CreatedAt:     p.CreatedAt.UTC().Format(time.RFC3339),
	}
	body, err := json.MarshalIndent(view, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(body, '\n'), nil
}

func stringOf(m map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := m[key]; ok {
			if s, ok := v.(string); ok {
				return s
			}
		}
	}
	return ""
}

// syncProjectJson 物化 project.json 到路径索引（首次创建、设置变更与作品打包前调用）。
func syncProjectJson(p *projectRow, ownerID uint64) error {
	return syncProjectJsonCtx(context.Background(), p, ownerID)
}

// syncProjectJsonCtx 与 syncProjectJson 相同，但使用调用方 ctx：长任务/SSE 取消后不再继续补写投影。
func syncProjectJsonCtx(ctx context.Context, p *projectRow, ownerID uint64) error {
	body, err := materializeProjectJSON(p)
	if err != nil {
		return err
	}
	svc := blobs.NewService(db.DB)
	blob, err := svc.Put(ctx, ownerID, bytes.NewReader(body), int64(len(body)), "application/json", "canvas_project_json")
	if err != nil {
		return err
	}
	_, err = svc.PutPathSkipQuota(ctx, p.ID, "project.json", "file", blob.Sha256, ownerID, 0)
	return err
}

// readLimited 读取请求体并限制大小（用于非 multipart 的原始 JSON 提交）。
func readLimited(c *gin.Context, limit int64) ([]byte, error) {
	body := http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	defer body.Close()
	raw, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// trimUTF8Safe 截断到不超过 limit 字节且不切断多字节字符。
func trimUTF8Safe(b []byte, limit int) []byte {
	if len(b) <= limit {
		return b
	}
	cut := b[:limit]
	for len(cut) > 0 && !utf8.Valid(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut
}

// humanBytes 仅用于日志。
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%dB", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f%cB", float64(n)/float64(div), "KMGTPE"[exp])
}
