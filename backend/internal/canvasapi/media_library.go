package canvasapi

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/uploadcfg"
)

// 用户级通用素材库（双端）的云端 CRUD、硬删除与内容读取。
//
// 线契约唯一依据：`.trae/documents/impact/media-library-p0.md` 的「服务端线契约（最终版）」。
// 三条不可违反的约定：
//   - 全部读写按 `user_id` 收口，批量逐条校验归属；
//   - `mime` / `size_bytes` / `expires_at` 一律 join `longterm_files`（不在素材表里存第二份）；
//   - 内容端点只读长期存储，**绝不下发 `/sf/` 直链或云存储地址**。

// 素材类型（契约只有这五个取值；文本类与文档类都归 document，见 mediaTypeOf）。
const (
	mediaTypeImage    = "image"
	mediaTypeAudio    = "audio"
	mediaTypeVideo    = "video"
	mediaTypeDocument = "document"
	mediaTypeOther    = "other"
)

// 素材来源（仅展示与审计用，服务端不存 source 列）。
const (
	mediaOriginUpload      = "upload"
	mediaOriginCanvas      = "canvas"
	mediaOriginGlobalAsset = "global-asset"
)

const (
	// mediaDefaultPageSize / mediaMaxPageSize 是分页口径（超出上限按上限）。
	mediaDefaultPageSize = 24
	mediaMaxPageSize     = 100
	// mediaMaxBatchIDs 是单次批量操作（硬删 / 元数据批量）的条数上限。
	mediaMaxBatchIDs = 200
	// mediaMaxPage 是分页页码上限：OFFSET 随页码线性增长，放任不管等于允许慢查询。
	mediaMaxPage = 1000
	// mediaRemoveConcurrency 是批量硬删的并发上限（每条三次存储请求）。
	mediaRemoveConcurrency = 6
	// mediaNameMaxRunes 是显示名长度上限（与 `canvas_media_items.name` 的 varchar(255) 一致）。
	mediaNameMaxRunes = 255
)

// mediaItemColumns 是素材行与长期文件的 join 投影（两表同名列必须带表别名）。
const mediaItemColumns = "i.id, i.user_id, i.group_id, i.type, i.name, i.longterm_file_id, " +
	"i.origin, i.created_at, i.updated_at, f.content_type AS mime, f.size_bytes, f.expires_at"

// registerMediaLibrary 把素材库端点挂到画布分组上。
//
// 同一层既有静态段（`remove` / `batch` / `groups` / `tags`）也有通配段（`:id`）：gin v1.10.0 的
// `addChild` 保证通配子节点留在末尾，两种注册顺序都不 panic；`register.go` 里「静态段与通配段
// 不能同层」的注释针对旧写法。注册期由 `media_library_test.go` 的 TestMediaLibraryRoutesRegister 兜住。
func registerMediaLibrary(g *gin.RouterGroup) {
	ml := g.Group("/media-library")
	ml.GET("", mediaLibraryList)
	ml.POST("", mediaLibraryUpload)
	ml.POST("/remove", mediaLibraryRemove)
	ml.POST("/batch", mediaLibraryBatch)
	ml.GET("/archive", mediaLibraryArchive)
	ml.GET("/groups", mediaGroupList)
	ml.POST("/groups", mediaGroupCreate)
	ml.POST("/groups/reorder", mediaGroupReorder)
	ml.PATCH("/groups/:id", mediaGroupPatch)
	ml.DELETE("/groups/:id", mediaGroupDelete)
	ml.GET("/:id", mediaLibraryGet)
	ml.PATCH("/:id", mediaLibraryPatch)
	ml.GET("/:id/content", mediaLibraryContent)
	ml.HEAD("/:id/content", mediaLibraryContent)
}

// mediaItemWire 是素材条目的服务端线形状（snake_case，无 source）。
// 永久保存的素材不返回 expires_at（不把永久哨兵暴露给客户端）。
type mediaItemWire struct {
	ID        string     `json:"id"`
	Type      string     `json:"type"`
	Mime      string     `json:"mime"`
	Name      string     `json:"name"`
	SizeBytes int64      `json:"size_bytes"`
	GroupID   *string    `json:"group_id"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// mediaItemExpiry 把 longterm_files.expires_at 折成对外字段：永久保存返回 nil（JSON 省略）。
func mediaItemExpiry(t time.Time) *time.Time {
	if model.IsPermanentExpiresAt(t) {
		return nil
	}
	return &t
}

// mediaListWire 是列表响应。
type mediaListWire struct {
	Items    []mediaItemWire `json:"items"`
	Total    int64           `json:"total"`
	Page     int             `json:"page"`
	PageSize int             `json:"page_size"`
}

// mediaOpResultWire 是批量操作的逐条结果（顺序与入参一致）。
type mediaOpResultWire struct {
	ID    string `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// mediaOpResultsWire 是批量操作的响应体。
type mediaOpResultsWire struct {
	Results []mediaOpResultWire `json:"results"`
}

// mediaItemRow 是素材行 + 长期文件的 join 视图。
//
// 列名必须显式声明 `longterm_file_id`：默认命名策略会把 `LongTermFileID` 推成
// `long_term_file_id`，扫不到列时字段静默留零值。
type mediaItemRow struct {
	ID             string    `gorm:"column:id"`
	UserID         uint64    `gorm:"column:user_id"`
	GroupID        *string   `gorm:"column:group_id"`
	Type           string    `gorm:"column:type"`
	Name           string    `gorm:"column:name"`
	LongTermFileID string    `gorm:"column:longterm_file_id"`
	Origin         string    `gorm:"column:origin"`
	CreatedAt      time.Time `gorm:"column:created_at"`
	UpdatedAt      time.Time `gorm:"column:updated_at"`
	Mime           string    `gorm:"column:mime"`
	SizeBytes      int64     `gorm:"column:size_bytes"`
	ExpiresAt      time.Time `gorm:"column:expires_at"`
}

func (r *mediaItemRow) toWire() mediaItemWire {
	return mediaItemWire{
		ID: r.ID, Type: r.Type, Mime: r.Mime, Name: r.Name, SizeBytes: r.SizeBytes,
		GroupID: r.GroupID, CreatedAt: r.CreatedAt, ExpiresAt: mediaItemExpiry(r.ExpiresAt),
	}
}

// mediaTypeOf 按**落库记录**的最终文件名后缀一次性分类（压缩可能改后缀，故不能用入参后缀）。
//
// 契约只有五个取值：text 类（txt / csv / json / md …）与 document 类（pdf / Office / ODF）
// 一律归 `document`，用户按「文档」筛选就能拿到全部文档与文本。
func mediaTypeOf(filename string) string {
	kind, ok := uploadcfg.Current().TypeOf(filepath.Ext(filename))
	if !ok {
		return mediaTypeOther
	}
	switch kind {
	case uploadcfg.KindImage, uploadcfg.KindAudio, uploadcfg.KindVideo, uploadcfg.KindDocument:
		return kind
	case uploadcfg.KindText:
		return mediaTypeDocument
	default:
		return mediaTypeOther
	}
}

func mediaOriginValid(origin string) bool {
	switch origin {
	case mediaOriginUpload, mediaOriginCanvas, mediaOriginGlobalAsset:
		return true
	}
	return false
}

// normalizeMediaLabel 是素材名 / 分组名的**唯一**校验入口：trim、空名拒绝、
// 超长拒绝（超长不截断 —— 截断会让用户以为改名成功）。`maxRunes` 取各自列宽。
func normalizeMediaLabel(raw string, maxRunes int) (string, bool) {
	name := strings.TrimSpace(raw)
	if name == "" || utf8.RuneCountInString(name) > maxRunes {
		return "", false
	}
	return name, true
}

// normalizeMediaName 校验素材显示名；上传与更新共用这一个入口。
func normalizeMediaName(raw string) (string, bool) {
	return normalizeMediaLabel(raw, mediaNameMaxRunes)
}

// mediaListFilter 是列表查询的已校验入参。
type mediaListFilter struct {
	Type      string
	GroupID   string
	Ungrouped bool
	Search    string
	Sort      string
	Page      int
	PageSize  int
}

// parseMediaListQuery 解析列表查询参数；`group_id` 与 `ungrouped` 同时出现是 400（互斥）。
func parseMediaListQuery(c *gin.Context) (mediaListFilter, bool) {
	f := mediaListFilter{Page: 1, PageSize: mediaDefaultPageSize}
	f.Type = strings.TrimSpace(c.Query("type"))
	groupID := strings.TrimSpace(c.Query("group_id"))
	ungrouped := strings.TrimSpace(c.Query("ungrouped"))
	if groupID != "" && ungrouped != "" {
		return f, false
	}
	f.GroupID = groupID
	f.Ungrouped = ungrouped == "1"
	f.Search = strings.TrimSpace(c.Query("search"))
	f.Sort = strings.TrimSpace(c.Query("sort"))
	if page, err := strconv.Atoi(strings.TrimSpace(c.Query("page"))); err == nil && page > 1 {
		f.Page = page
		if f.Page > mediaMaxPage {
			f.Page = mediaMaxPage
		}
	}
	if size, err := strconv.Atoi(strings.TrimSpace(c.Query("page_size"))); err == nil && size > 0 {
		f.PageSize = size
		if f.PageSize > mediaMaxPageSize {
			f.PageSize = mediaMaxPageSize
		}
	}
	return f, true
}

// mediaOrderBy 是稳定排序片段（第二键恒为 id，列名恒为常量，不接受外部输入）。
func mediaOrderBy(sort string) string {
	switch sort {
	case "name":
		return "i.name ASC, i.id ASC"
	case "size":
		return "f.size_bytes DESC, i.id DESC"
	default: // createdAt
		return "i.created_at DESC, i.id DESC"
	}
}

// mediaListBase 返回一条**全新**的列表查询（每次调用独立，避免 Count 与 Find 共用同一条语句）。
//
// 到期过滤下推到 SQL：永久素材写的是永久哨兵（恒 > now），过滤只对迁移前已到期的历史存量生效。
func mediaListBase(gdb *gorm.DB, uid uint64, f mediaListFilter) *gorm.DB {
	q := gdb.Table("canvas_media_items AS i").
		Joins("JOIN longterm_files f ON f.id = i.longterm_file_id").
		Where("i.user_id = ? AND f.expires_at > now()", uid)
	if f.Type != "" {
		q = q.Where("i.type = ?", f.Type)
	}
	switch {
	case f.Ungrouped:
		q = q.Where("i.group_id IS NULL")
	case f.GroupID != "":
		q = q.Where("i.group_id = ?", f.GroupID)
	}
	if f.Search != "" {
		// 目录名/文件名可能含 `%` / `_` / `\`，必须转义后再拼 LIKE。
		like := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(f.Search) + "%"
		q = q.Where(`i.name LIKE ? ESCAPE '\'`, like)
	}
	return q
}

// loadMediaItem 按 (id, user_id) 取未到期的素材行；不存在或历史已到期都是 gorm.ErrRecordNotFound。
func loadMediaItem(ctx context.Context, uid uint64, id string) (*mediaItemRow, error) {
	var row mediaItemRow
	err := db.DB.WithContext(ctx).Table("canvas_media_items AS i").
		Select(mediaItemColumns).
		Joins("JOIN longterm_files f ON f.id = i.longterm_file_id").
		Where("i.id = ? AND i.user_id = ? AND f.expires_at > now()", id, uid).
		Take(&row).Error
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// mediaOwnedCount 统计 ids 中属于本人的行数（分组的整集合归属校验）。
func mediaOwnedCount(ctx context.Context, m any, uid uint64, ids []string) (int64, error) {
	var n int64
	err := db.DB.WithContext(ctx).Model(m).
		Where("user_id = ? AND id IN ?", uid, ids).Count(&n).Error
	return n, err
}

// mediaLibraryList GET /media-library
//
// Count 与 Find 放在同一个 `REPEATABLE READ` 只读事务里：两条独立查询在并发写入下
// 会返回互相矛盾的 `total` 与 `items`（前端据此判断「还有下一页」）。
func mediaLibraryList(c *gin.Context) {
	uid := c.GetUint64("user_id")
	f, ok := parseMediaListQuery(c)
	if !ok {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	ctx := c.Request.Context()
	var (
		total int64
		rows  []mediaItemRow
	)
	err := db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := mediaListBase(tx, uid, f).Count(&total).Error; err != nil {
			return err
		}
		return mediaListBase(tx, uid, f).
			Select(mediaItemColumns).
			Order(mediaOrderBy(f.Sort)).
			Offset((f.Page - 1) * f.PageSize).
			Limit(f.PageSize).
			Find(&rows).Error
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	items := make([]mediaItemWire, 0, len(rows))
	for i := range rows {
		items = append(items, rows[i].toWire())
	}
	response.OK(c, mediaListWire{Items: items, Total: total, Page: f.Page, PageSize: f.PageSize})
}

// mediaLibraryGet GET /media-library/:id
//
// 不存在、已到期、属于他人一律 404（不区分，避免泄露「这个 id 是否存在」）。
func mediaLibraryGet(c *gin.Context) {
	uid := c.GetUint64("user_id")
	ctx := c.Request.Context()
	row, err := loadMediaItem(ctx, uid, c.Param("id"))
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.FailDef(c, errs.NotFound)
			return
		}
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, row.toWire())
}
