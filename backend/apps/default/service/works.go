package service

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	dm "lingdong-api/apps/default/model"
	coremodel "lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/storageerr"
	"lingdong-api/internal/pkg/uploadcfg"
	"lingdong-api/internal/pkg/workslimits"
	"lingdong-api/internal/service/storage"
)

// works 域的哨兵错误；controller 只按这些做一次映射。
var (
	ErrWorkNotFound        = errors.New("work: 不存在")
	ErrWorkDuplicate       = errors.New("work: 该项目已分享")
	ErrWorkQuota           = errors.New("work: 分享数量已达上限")
	ErrWorkState           = errors.New("work: 当前状态不允许该操作")
	ErrWorkTooLarge        = errors.New("work: 超过大小上限")
	ErrWorkTypeUnsupported = errors.New("work: 文件类型不支持")
)

// ValidationError 与 invalid(field,msg) 由 validation.go 统一提供（字段级中文校验错误）。

// workInvalid 固定字段名 work，避免与插件字段名混用。
func workInvalid(msg string) error { return invalid("work", msg) }

// WorkErrDef 把 works 域错误映射成统一错误定义。
//
// 唯一映射点：controller 的 works 端点与画布「从工作区发布」端点共用同一份，
// 否则两处映射必然漂移（同一错误在两个入口给出不同错误码）。
// 返回 errs.Internal 表示「未映射」，调用方必须留日志再回 500。
func WorkErrDef(err error) errs.Def {
	if def, ok := storageerr.Def(err); ok {
		return def
	}
	var ve *ValidationError
	var maxBytes *http.MaxBytesError
	switch {
	case errors.As(err, &ve):
		return errs.InvalidParam.WithMessage(ve.Message)
	// 全局请求体门（middleware.BodyLimit）超限时返回的是 MaxBytesError：
	// 必须翻译成 413，而不是让「太大」看起来像「服务端坏了」。
	case errors.As(err, &maxBytes):
		return errs.FileTooLarge
	case errors.Is(err, ErrWorkNotFound):
		return errs.WorkNotFound
	case errors.Is(err, ErrWorkDuplicate):
		return errs.WorksDuplicate
	case errors.Is(err, ErrWorkQuota):
		return errs.WorksQuotaExceeded
	case errors.Is(err, ErrWorkState):
		return errs.WorksStateInvalid
	case errors.Is(err, ErrWorkTooLarge):
		return errs.FileTooLarge
	case errors.Is(err, ErrWorkTypeUnsupported):
		return errs.FileTypeUnsupported
	case errors.Is(err, storage.ErrNotConfigured):
		return errs.StorageNotConfigured
	default:
		return errs.Internal
	}
}

const (
	// 体积上限的唯一真相源在 internal/pkg/workslimits：BodyLimit 中间件按路径共用同一组数字。
	MaxCoverBytes     int64 = workslimits.CoverBytes
	MaxVideoBytes     int64 = workslimits.VideoBytes
	MaxProjectBytes   int64 = workslimits.ProjectBytes
	MaxProjectFiles         = 20000
	MaxPendingPerUser       = 10
	MaxDailySubmits         = 5

	worksPageSize  = 24
	worksPageMax   = 48
	worksQueryMax  = 40
	worksTitleMax  = 80
	worksDescMax   = 500
	worksReasonMax = 500
	draftTTL       = 7 * 24 * time.Hour
)

// CategoryView 是作品分类（服务端唯一来源，桌面只读 meta）。
type CategoryView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

var workCategories = []CategoryView{
	{ID: "drama", Name: "短剧"},
	{ID: "comic", Name: "漫剧"},
	{ID: "animation", Name: "动画"},
	{ID: "music", Name: "音乐短片"},
	{ID: "other", Name: "其他"},
}

// Categories 返回分类副本，调用方不得改动内部分类表。
func Categories() []CategoryView {
	out := make([]CategoryView, len(workCategories))
	copy(out, workCategories)
	return out
}

// LimitsView 是发布限额；扩展名由 uploads 配置派生，不另写一套。
type LimitsView struct {
	MaxCoverBytes    int64    `json:"max_cover_bytes"`
	MaxVideoBytes    int64    `json:"max_video_bytes"`
	MaxProjectBytes  int64    `json:"max_project_bytes"`
	MaxProjectFiles  int      `json:"max_project_files"`
	AllowedCoverExts []string `json:"allowed_cover_exts"`
	AllowedVideoExts []string `json:"allowed_video_exts"`
}

// Limits 返回当前发布限额。
func Limits() LimitsView {
	s := uploadcfg.Current()
	covers := make([]string, 0, 8)
	videos := make([]string, 0, 4)
	for ext, kind := range s.Types {
		switch kind {
		case uploadcfg.KindImage:
			covers = append(covers, ext)
		case uploadcfg.KindVideo:
			videos = append(videos, ext)
		}
	}
	sort.Strings(covers)
	sort.Strings(videos)
	return LimitsView{
		MaxCoverBytes: MaxCoverBytes, MaxVideoBytes: MaxVideoBytes,
		MaxProjectBytes: MaxProjectBytes, MaxProjectFiles: MaxProjectFiles,
		AllowedCoverExts: covers, AllowedVideoExts: videos,
	}
}

// Meta 是发布弹窗的引导数据（分类 + 限额）。
type Meta struct {
	Categories []CategoryView `json:"categories"`
	Limits     LimitsView     `json:"limits"`
}

// MetaOf 返回发布引导数据。
func MetaOf() Meta { return Meta{Categories: Categories(), Limits: Limits()} }

// StatusWire 是 smallint → 对外字符串的唯一映射。
func StatusWire(status int) string {
	switch status {
	case dm.WorkStatusDraft:
		return "draft"
	case dm.WorkStatusPending:
		return "pending"
	case dm.WorkStatusApproved:
		return "approved"
	case dm.WorkStatusRejected:
		return "rejected"
	case dm.WorkStatusOffline:
		return "offline"
	}
	return "draft"
}

// WireStatus 是字符串 → smallint 的反向映射（管理端状态流转唯一入口）。
func WireStatus(wire string) (int, bool) {
	switch wire {
	case "approved":
		return dm.WorkStatusApproved, true
	case "rejected":
		return dm.WorkStatusRejected, true
	case "offline":
		return dm.WorkStatusOffline, true
	}
	return 0, false
}

func categoryName(id string) string {
	for _, c := range workCategories {
		if c.ID == id {
			return c.Name
		}
	}
	return "其他"
}

func validCategory(id string) bool {
	for _, c := range workCategories {
		if c.ID == id {
			return true
		}
	}
	return false
}

// WorkSummaryView 是灵感列表项；不含头像与绝对地址。
type WorkSummaryView struct {
	ID           string     `json:"id"`
	Title        string     `json:"title"`
	CategoryID   string     `json:"category_id"`
	CategoryName string     `json:"category_name"`
	CoverPath    string     `json:"cover_path"`
	AuthorName   string     `json:"author_name"`
	CloneCount   int64      `json:"clone_count"`
	PublishedAt  *time.Time `json:"published_at,omitempty"`
}

// WorkDetailView 是详情；项目大小来自 project 资产，不存在重复列。
type WorkDetailView struct {
	WorkSummaryView
	Description      string `json:"description"`
	VideoPath        string `json:"video_path"`
	ProjectName      string `json:"project_name"`
	ProjectSizeBytes int64  `json:"project_size_bytes"`
	SchemaVersion    int    `json:"schema_version"`
}

// WorkListPage 是列表分页响应。
type WorkListPage struct {
	Page     int               `json:"page"`
	PageSize int               `json:"page_size"`
	Total    int64             `json:"total"`
	List     []WorkSummaryView `json:"list"`
}

// MyWorkView 是「我的分享」项。
type MyWorkView struct {
	ID           string     `json:"id"`
	Title        string     `json:"title"`
	Status       string     `json:"status"`
	RejectReason string     `json:"reject_reason,omitempty"`
	CoverPath    string     `json:"cover_path"`
	CreatedAt    time.Time  `json:"created_at"`
	PublishedAt  *time.Time `json:"published_at,omitempty"`
	CloneCount   int64      `json:"clone_count"`
}

// AdminWorkView 是管理端列表/详情项。
type AdminWorkView struct {
	ID               string     `json:"id"`
	Title            string     `json:"title"`
	CategoryID       string     `json:"category_id"`
	CategoryName     string     `json:"category_name"`
	AuthorName       string     `json:"author_name"`
	Status           string     `json:"status"`
	RejectReason     string     `json:"reject_reason,omitempty"`
	CoverPath        string     `json:"cover_path"`
	VideoPath        string     `json:"video_path"`
	Description      string     `json:"description"`
	ProjectName      string     `json:"project_name"`
	ProjectSizeBytes int64      `json:"project_size_bytes"`
	SchemaVersion    int        `json:"schema_version"`
	CloneCount       int64      `json:"clone_count"`
	CreatedAt        time.Time  `json:"created_at"`
	SubmittedAt      *time.Time `json:"submitted_at,omitempty"`
	PublishedAt      *time.Time `json:"published_at,omitempty"`
}

// joinWorksBase 在可选 base 存在时拼成 API 域绝对地址；base 为空保持相对（同源兼容）。
func joinWorksBase(base []string, path string) string {
	if len(base) == 0 {
		return path
	}
	b := strings.TrimRight(strings.TrimSpace(base[0]), "/")
	if b == "" {
		return path
	}
	return b + path
}

func coverPathOf(slug, workID string, base ...string) string {
	return joinWorksBase(base, "/api/apps/"+slug+"/works/"+workID+"/assets/cover")
}

func videoPathOf(slug, workID string, base ...string) string {
	return joinWorksBase(base, "/api/apps/"+slug+"/works/"+workID+"/assets/video")
}

// adminCoverPathOf / adminVideoPathOf 是管理台预览地址（需管理员会话 Cookie）。
//
// 与公开路径分开的原因：公开资产只放行 approved，而审核恰恰要看 pending/
// rejected/offline。管理端视图里下发这两条路径；配置了 api_base_urls 时为 API 域绝对地址。
func adminCoverPathOf(appID uint64, workID string, base ...string) string {
	return joinWorksBase(base, "/api/admin/apps/"+strconv.FormatUint(appID, 10)+"/works/"+workID+"/assets/cover")
}

func adminVideoPathOf(appID uint64, workID string, base ...string) string {
	return joinWorksBase(base, "/api/admin/apps/"+strconv.FormatUint(appID, 10)+"/works/"+workID+"/assets/video")
}

// assetOf 返回某作品某类资产；不存在时返回 ErrWorkNotFound。
func assetOf(ctx context.Context, gdb *gorm.DB, workID, kind string) (*dm.WorkAsset, error) {
	var a dm.WorkAsset
	err := gdb.WithContext(ctx).Where("work_id = ? AND kind = ?", workID, kind).First(&a).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrWorkNotFound
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// authorNames 批量取作者名；注销用户回落「已注销用户」。
func authorNames(ctx context.Context, gdb *gorm.DB, ids []uint64) map[uint64]string {
	out := make(map[uint64]string, len(ids))
	if len(ids) == 0 {
		return out
	}
	var rows []struct {
		ID       uint64
		Username string
	}
	if err := gdb.WithContext(ctx).Table((coremodel.User{}).TableName()).
		Select("id, username").Where("id IN ?", ids).Scan(&rows).Error; err != nil {
		return out
	}
	for _, r := range rows {
		out[r.ID] = r.Username
	}
	return out
}

func authorDisplay(name string) string {
	if strings.TrimSpace(name) == "" {
		return "已注销用户"
	}
	return name
}

// escapeLike 复用 content_plugin.go 的 escapeLikePattern（LIKE 通配符转义只有一份）。

// normalizePage 归一页码与页大小。
func normalizePage(page, size int) (int, int) {
	if page < 1 {
		page = 1
	}
	if size <= 0 {
		size = worksPageSize
	}
	if size > worksPageMax {
		size = worksPageMax
	}
	return page, size
}

// cleanupOldDrafts 惰性清理 7 天前的草稿（行 + 对象），不新增 worker。
func cleanupOldDrafts(ctx context.Context, gdb *gorm.DB, appID, userID uint64) {
	cutoff := time.Now().UTC().Add(-draftTTL)
	var drafts []dm.Work
	if err := gdb.WithContext(ctx).
		Where("app_id = ? AND user_id = ? AND status = ? AND created_at < ?",
			appID, userID, dm.WorkStatusDraft, cutoff).Limit(50).Find(&drafts).Error; err != nil {
		return
	}
	for _, w := range drafts {
		_ = hardDeleteWork(ctx, gdb, &w)
	}
}
