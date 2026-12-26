package app

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/assets/brandicon"
	"lingdong-api/internal/model"
	iconsvc "lingdong-api/internal/service/icon"
)

// 应用级首页广告服务。与公告独立：广告是带图片/链接/打开方式/平台的运营位，
// 按 app_id 隔离，软删（移入回收站，controller 写审计），避免误删不可恢复。
const publicAdLimit = 50

var ErrAdNotFound = errors.New("app: 广告不存在")

const (
	adTitleMaxRunes = 100
	adLinkMaxRunes  = 1024
	adInternalRunes = 256
	adSortMax       = 9999
)

// AdInput 是广告的创建/更新输入（不含 Enabled；上下架走独立入口避免覆盖）。
type AdInput struct {
	Slot        string
	Title       string
	ImageIcon   string
	ImageWidth  int
	ImageHeight int
	LinkType    string
	LinkURL     string
	OpenMode    string
	Platforms   string
	SortOrder   int
}

// AdInputError 表示广告配置校验失败（controller 映射为 400 + 文案）。
type AdInputError struct{ Message string }

func (e *AdInputError) Error() string { return e.Message }

// AdView 是公开面广告视图（ImageURL 由 controller 用 publicIconURL 组装）。
type AdView struct {
	ID          uint64 `json:"id"`
	Slot        string `json:"slot"`
	Title       string `json:"title"`
	ImageURL    string `json:"image_url"`
	ImageWidth  int    `json:"image_width"`
	ImageHeight int    `json:"image_height"`
	LinkType    string `json:"link_type"`
	LinkURL     string `json:"link_url"`
	OpenMode    string `json:"open_mode"`
	Platforms   string `json:"platforms"`
	SortOrder   int    `json:"sort_order"`
}

type AdsData struct {
	Ads []AdView `json:"ads"`
}

// PlatformMaskOf 把平台枚举转成位掩码：web=1、desktop=2、all=3。
func PlatformMaskOf(platforms string) uint8 {
	switch platforms {
	case model.AppAdPlatformWeb:
		return 1
	case model.AppAdPlatformDesktop:
		return 2
	case model.AppAdPlatformAll:
		return 3
	default:
		return 0
	}
}

// PlatformsOverlap 判断两组平台是否有交集。
func PlatformsOverlap(a, b string) bool {
	return PlatformMaskOf(a)&PlatformMaskOf(b) != 0
}

func adPlatformLabel(platforms string) string {
	switch platforms {
	case model.AppAdPlatformAll:
		return "全部平台"
	case model.AppAdPlatformWeb:
		return "网页端"
	case model.AppAdPlatformDesktop:
		return "桌面端"
	default:
		return platforms
	}
}

func validExternalAdURL(raw string) bool {
	if raw == "" || !maxRunes(raw, adLinkMaxRunes) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return true
	default:
		return false
	}
}

func validInternalAdPath(raw string) bool {
	if raw == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || !maxRunes(raw, adInternalRunes) {
		return false
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || r == ' ' || r == '\\' || r == '#' {
			return false
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return false
	}
	switch u.Path {
	case "/home", "/inspiration", "/media-library":
		return true
	default:
		return false
	}
}

// NormalizeAd 执行广告纯函数校验与规范化（不访问数据库）。
func NormalizeAd(in AdInput) (AdInput, string) {
	in.Slot = strings.ToLower(strings.TrimSpace(in.Slot))
	in.Title = strings.TrimSpace(in.Title)
	in.ImageIcon = strings.TrimSpace(in.ImageIcon)
	in.LinkType = strings.ToLower(strings.TrimSpace(in.LinkType))
	in.LinkURL = strings.TrimSpace(in.LinkURL)
	in.OpenMode = strings.ToLower(strings.TrimSpace(in.OpenMode))
	in.Platforms = strings.ToLower(strings.TrimSpace(in.Platforms))

	if in.LinkType == "" {
		in.LinkType = model.AppAdLinkTypeNone
	}
	if in.OpenMode == "" {
		in.OpenMode = model.AppAdOpenModeNew
	}

	switch {
	case !model.AppAdSlots[in.Slot]:
		return in, "广告位不合法"
	case in.Title == "":
		return in, "广告标题必填"
	case !maxRunes(in.Title, adTitleMaxRunes):
		return in, "广告标题不超过 100 个字符"
	case in.ImageIcon == "":
		return in, "请上传广告图片"
	case !model.AppAdPlatforms[in.Platforms]:
		return in, "目标平台只能是 all / web / desktop"
	case !model.AppAdLinkTypes[in.LinkType]:
		return in, "链接类型只能是 none / external / internal"
	case !model.AppAdOpenModes[in.OpenMode]:
		return in, "打开方式只能是 new / same"
	case in.SortOrder < 0 || in.SortOrder > adSortMax:
		return in, "排序值需在 0–9999 之间"
	}

	// 图片宽高只作为客户端 aspect-ratio 预占位的可选提示，不校验、不限制、不归零：
	// 管理员选择什么比例与尺寸的广告图由运营自行负责，服务端不替其做内容判断。
	switch in.LinkType {
	case model.AppAdLinkTypeNone:
		in.LinkURL = ""
		in.OpenMode = model.AppAdOpenModeNew
	case model.AppAdLinkTypeExternal:
		if !validExternalAdURL(in.LinkURL) {
			return in, "外部链接必须是 http(s) 绝对地址且不超过 1024 个字符"
		}
	case model.AppAdLinkTypeInternal:
		if !validInternalAdPath(in.LinkURL) {
			return in, "站内链接只支持 /home、/inspiration、/media-library（可带查询参数）"
		}
	}
	return in, ""
}

func validateAdIcon(ctx context.Context, token string) error {
	if _, err := iconsvc.ValidateForPurpose(ctx, token, iconsvc.PurposeAdBanner); err != nil {
		if errors.Is(err, iconsvc.ErrNotFound) || errors.Is(err, brandicon.ErrInvalid) {
			return &AdInputError{Message: "广告图片无效或用途不符，请重新上传广告图片"}
		}
		return err
	}
	return nil
}

func lockAppForAdMutation(tx *gorm.DB, appID uint64) error {
	var row struct{ ID uint64 }
	err := tx.Table("apps").Clauses(clause.Locking{Strength: "UPDATE"}).
		Select("id").Where("id = ?", appID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	return err
}

// CheckTopBannerConflict 检查顶部通栏同平台冲突：仅 enabled && slot=top 时生效。
func CheckTopBannerConflict(ctx context.Context, tx *gorm.DB, appID uint64, slot, platforms string, enabled bool, excludeID uint64) error {
	if !enabled || slot != model.AppAdSlotTopBanner {
		return nil
	}
	var rows []model.AppAd
	q := tx.WithContext(ctx).Model(&model.AppAd{}).
		Where("app_id = ? AND slot = ? AND enabled = ?", appID, model.AppAdSlotTopBanner, true)
	if excludeID > 0 {
		q = q.Where("id <> ?", excludeID)
	}
	if err := q.Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		if PlatformsOverlap(platforms, row.Platforms) {
			return &AdInputError{Message: "该应用在" + adPlatformLabel(platforms) + "已有启用中的顶部通栏广告，请先停用或仅选择另一平台"}
		}
	}
	return nil
}

// ListAds 分页列出某应用广告（可按 slot 过滤），排序与公开面一致。
func ListAds(ctx context.Context, gdb *gorm.DB, appID uint64, slot string, offset, limit int) ([]model.AppAd, int64, error) {
	q := gdb.WithContext(ctx).Model(&model.AppAd{}).Where("app_id = ?", appID)
	if slot != "" {
		q = q.Where("slot = ?", slot)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	rows := make([]model.AppAd, 0, limit)
	if err := q.Order("sort_order ASC, id ASC").Offset(offset).Limit(limit).Find(&rows).Error; err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

// CreateAd 在事务内锁定应用行 → 图标用途校验 → 顶部冲突校验 → 插入。
func CreateAd(ctx context.Context, gdb *gorm.DB, appID uint64, in AdInput, enabled bool) (*model.AppAd, error) {
	var created *model.AppAd
	err := gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockAppForAdMutation(tx, appID); err != nil {
			return err
		}
		if err := validateAdIcon(ctx, in.ImageIcon); err != nil {
			return err
		}
		if err := CheckTopBannerConflict(ctx, tx, appID, in.Slot, in.Platforms, enabled, 0); err != nil {
			return err
		}
		now := tx.NowFunc()
		row := map[string]any{
			"app_id": appID, "slot": in.Slot, "title": in.Title, "image_icon": in.ImageIcon,
			"image_width": in.ImageWidth, "image_height": in.ImageHeight,
			"link_type": in.LinkType, "link_url": in.LinkURL, "open_mode": in.OpenMode,
			"platforms": in.Platforms, "sort_order": in.SortOrder, "enabled": enabled,
			"created_at": now, "updated_at": now,
		}
		if err := tx.Model(&model.AppAd{}).Create(row).Error; err != nil {
			return err
		}
		created = &model.AppAd{
			ID: idOfInserted(row), AppID: appID, Slot: in.Slot, Title: in.Title,
			ImageIcon: in.ImageIcon, ImageWidth: in.ImageWidth, ImageHeight: in.ImageHeight,
			LinkType: in.LinkType, LinkURL: in.LinkURL, OpenMode: in.OpenMode,
			Platforms: in.Platforms, SortOrder: in.SortOrder, Enabled: enabled,
			CreatedAt: now, UpdatedAt: now,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// UpdateAd 全量更新（不含 enabled）；先读取当前行以 enabled 参与冲突校验。
func UpdateAd(ctx context.Context, gdb *gorm.DB, appID, id uint64, in AdInput) error {
	return gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockAppForAdMutation(tx, appID); err != nil {
			return err
		}
		var cur model.AppAd
		err := tx.Where("id = ? AND app_id = ?", id, appID).Limit(1).Find(&cur).Error
		if err != nil {
			return err
		}
		if cur.ID == 0 {
			return ErrAdNotFound
		}
		if err := validateAdIcon(ctx, in.ImageIcon); err != nil {
			return err
		}
		if err := CheckTopBannerConflict(ctx, tx, appID, in.Slot, in.Platforms, cur.Enabled, id); err != nil {
			return err
		}
		res := tx.Model(&model.AppAd{}).Where("id = ? AND app_id = ?", id, appID).Updates(map[string]any{
			"slot": in.Slot, "title": in.Title, "image_icon": in.ImageIcon,
			"image_width": in.ImageWidth, "image_height": in.ImageHeight,
			"link_type": in.LinkType, "link_url": in.LinkURL, "open_mode": in.OpenMode,
			"platforms": in.Platforms, "sort_order": in.SortOrder,
		})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrAdNotFound
		}
		return nil
	})
}

// SetAdEnabled 只改上下架开关；启用前做顶部冲突校验。
func SetAdEnabled(ctx context.Context, gdb *gorm.DB, appID, id uint64, enabled bool) error {
	return gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockAppForAdMutation(tx, appID); err != nil {
			return err
		}
		var cur model.AppAd
		if err := tx.Where("id = ? AND app_id = ?", id, appID).Limit(1).Find(&cur).Error; err != nil {
			return err
		}
		if cur.ID == 0 {
			return ErrAdNotFound
		}
		if enabled {
			if err := CheckTopBannerConflict(ctx, tx, appID, cur.Slot, cur.Platforms, true, id); err != nil {
				return err
			}
		}
		res := tx.Model(&model.AppAd{}).Where("id = ? AND app_id = ?", id, appID).Update("enabled", enabled)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrAdNotFound
		}
		return nil
	})
}

// DeleteAd 软删除（移入回收站，可由 RestoreAd 恢复）。
func DeleteAd(ctx context.Context, gdb *gorm.DB, appID, id uint64) error {
	res := gdb.WithContext(ctx).Model(&model.AppAd{}).Where("id = ? AND app_id = ?", id, appID).Delete(&model.AppAd{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrAdNotFound
	}
	return nil
}

// ListDeletedAds 分页列出某应用回收站中的广告（按删除时间倒序）。
func ListDeletedAds(ctx context.Context, gdb *gorm.DB, appID uint64, offset, limit int) ([]model.AppAd, int64, error) {
	q := gdb.WithContext(ctx).Unscoped().Model(&model.AppAd{}).
		Where("app_id = ? AND deleted_at IS NOT NULL", appID)
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	rows := make([]model.AppAd, 0, limit)
	if err := q.Order("deleted_at DESC, id DESC").Offset(offset).Limit(limit).Find(&rows).Error; err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

// RestoreAd 从回收站恢复广告：保留原 enabled 状态；若恢复启用中的顶部通栏会冲突则拒绝。
func RestoreAd(ctx context.Context, gdb *gorm.DB, appID, id uint64) (*model.AppAd, error) {
	var restored *model.AppAd
	err := gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockAppForAdMutation(tx, appID); err != nil {
			return err
		}
		var cur model.AppAd
		if err := tx.Unscoped().Where("id = ? AND app_id = ? AND deleted_at IS NOT NULL", id, appID).
			Limit(1).Find(&cur).Error; err != nil {
			return err
		}
		if cur.ID == 0 {
			return ErrAdNotFound
		}
		if err := CheckTopBannerConflict(ctx, tx, appID, cur.Slot, cur.Platforms, cur.Enabled, id); err != nil {
			return err
		}
		now := tx.NowFunc()
		res := tx.Unscoped().Model(&model.AppAd{}).
			Where("id = ? AND app_id = ? AND deleted_at IS NOT NULL", id, appID).
			Updates(map[string]any{"deleted_at": nil, "updated_at": now})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrAdNotFound
		}
		cur.DeletedAt = gorm.DeletedAt{}
		cur.UpdatedAt = now
		restored = &cur
		return nil
	})
	if err != nil {
		return nil, err
	}
	return restored, nil
}

// EffectiveAds 取此刻可下发的广告（enabled=true），按排序与 id ASC。
func EffectiveAds(ctx context.Context, gdb *gorm.DB, appID uint64, limit int) ([]model.AppAd, error) {
	if limit <= 0 || limit > publicAdLimit {
		limit = publicAdLimit
	}
	rows := make([]model.AppAd, 0, limit)
	err := gdb.WithContext(ctx).Model(&model.AppAd{}).
		Where("app_id = ? AND enabled = ?", appID, true).
		Order("sort_order ASC, id ASC").
		Limit(limit).Find(&rows).Error
	return rows, err
}

// AdsOf 组装公开接口返回体（空数据恒返回非 nil 切片）。
func AdsOf(ctx context.Context, gdb *gorm.DB, appID uint64, iconURL func(token string) string) (AdsData, error) {
	rows, err := EffectiveAds(ctx, gdb, appID, publicAdLimit)
	if err != nil {
		return AdsData{}, err
	}
	out := make([]AdView, 0, len(rows))
	for _, r := range rows {
		out = append(out, AdView{
			ID: r.ID, Slot: r.Slot, Title: r.Title,
			ImageURL:   iconURL(r.ImageIcon),
			ImageWidth: r.ImageWidth, ImageHeight: r.ImageHeight,
			LinkType: r.LinkType, LinkURL: r.LinkURL,
			OpenMode: r.OpenMode, Platforms: r.Platforms, SortOrder: r.SortOrder,
		})
	}
	return AdsData{Ads: out}, nil
}
