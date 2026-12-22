package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	dm "lingdong-api/apps/default/model"
	coremodel "lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/pgerr"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/service/storage"
)

// ErrContentPluginNotFound 表示插件或版本不存在（或不属于本应用）。
var ErrContentPluginNotFound = errors.New("content plugin: 不存在")

const (
	pluginDescLimit    = 500
	pluginAuthorLimit  = 64
	pluginNameLimit    = 80
	pluginListPageSize = 24
	pluginListMaxSize  = 100
	pluginCatalogLimit = 100
	pluginVersionLimit = 10
)

// PluginVersionInput 是新建插件或发布新版本的请求体。
//
// 身份（kind/slug/名称/描述/作者）由包内根清单派生；version 可由管理端覆写，
// 为空时取包内清单。覆写后的版本会写回包内根清单后再落媒资，
// 保证目录版本与桌面端读取的包内版本始终一致。
type PluginVersionInput struct {
	AssetID     string `json:"asset_id"`
	Platform    string `json:"platform"`
	Version     string `json:"version"`
	IconMediaID string `json:"icon_media_id"`
	Publish     bool   `json:"publish"`
}

// PluginUpdateInput 是组级元数据部分更新体；nil 表示不修改。
type PluginUpdateInput struct {
	DisplayName *string `json:"display_name"`
	Description *string `json:"description"`
	Author      *string `json:"author"`
	IconMediaID *string `json:"icon_media_id"`
}

// PluginListQuery 是管理端组列表筛选与分页。
type PluginListQuery struct {
	Page     int
	PageSize int
	Kind     string
	Status   int
	Q        string
}

// PluginVersionView 是管理端版本项；包体信息来自 media。
type PluginVersionView struct {
	ID          string     `json:"id"`
	Version     string     `json:"version"`
	Platform    string     `json:"platform"`
	Size        int64      `json:"size"`
	SHA256      string     `json:"sha256"`
	FileName    string     `json:"file_name"`
	Status      int        `json:"status"`
	PublishedAt *time.Time `json:"published_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	DownloadURL string     `json:"download_url"`
}

// PluginGroupView 是管理端插件组视图；状态、最新版本、版本数均由版本派生。
type PluginGroupView struct {
	Key           string              `json:"key"`
	Kind          string              `json:"kind"`
	Slug          string              `json:"slug"`
	DisplayName   string              `json:"display_name"`
	Description   string              `json:"description"`
	Author        string              `json:"author"`
	IconURL       string              `json:"icon_url"`
	Status        string              `json:"status"`
	LatestVersion string              `json:"latest_version"`
	VersionCount  int                 `json:"version_count"`
	Size          int64               `json:"size"`
	CreatedAt     time.Time           `json:"created_at"`
	UpdatedAt     time.Time           `json:"updated_at"`
	Versions      []PluginVersionView `json:"versions"`
}

// PluginListResult 是管理端组分页响应。
type PluginListResult struct {
	Page     int               `json:"page"`
	PageSize int               `json:"page_size"`
	Total    int64             `json:"total"`
	Groups   []PluginGroupView `json:"groups"`
}

// PublicContentPackageVersion 是公开目录中的单个已发布版本。
type PublicContentPackageVersion struct {
	ID          string     `json:"id"`
	Version     string     `json:"version"`
	Platform    string     `json:"platform"`
	Size        int64      `json:"size"`
	SHA256      string     `json:"sha256"`
	FileName    string     `json:"file_name"`
	DownloadURL string     `json:"download_url"`
	PublishedAt *time.Time `json:"published_at,omitempty"`
}

// PublicContentPackage 是公开目录中的一组（kind + slug）。
type PublicContentPackage struct {
	Key         string                        `json:"key"`
	Kind        string                        `json:"kind"`
	Slug        string                        `json:"slug"`
	DisplayName string                        `json:"display_name"`
	Description string                        `json:"description"`
	Author      string                        `json:"author,omitempty"`
	IconURL     string                        `json:"icon_url,omitempty"`
	Versions    []PublicContentPackageVersion `json:"versions"`
}

// PublicContentPackagesView 是公开目录响应。
type PublicContentPackagesView struct {
	Schema    int                    `json:"schema"`
	App       string                 `json:"app"`
	UpdatedAt *time.Time             `json:"updated_at,omitempty"`
	Packages  []PublicContentPackage `json:"packages"`
}

type pluginVersionRow struct {
	ID          string     `gorm:"column:id"`
	PackageID   string     `gorm:"column:package_id"`
	Version     string     `gorm:"column:version"`
	Platform    string     `gorm:"column:platform"`
	MediaID     string     `gorm:"column:media_id"`
	Status      int        `gorm:"column:status"`
	PublishedAt *time.Time `gorm:"column:published_at"`
	CreatedAt   time.Time  `gorm:"column:created_at"`
	Size        int64      `gorm:"column:size"`
	SHA256      string     `gorm:"column:sha256"`
	FileName    string     `gorm:"column:file_name"`
}

func runeLen(s string) int { return len([]rune(s)) }

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max])
}

func escapeLikePattern(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

func normalizeKind(value string) (string, error) {
	kind := strings.ToLower(strings.TrimSpace(value))
	switch kind {
	case dm.ContentKindSkill, dm.ContentKindAgent, dm.ContentKindNode, dm.ContentKindTool:
		return kind, nil
	}
	return "", invalid("kind", "类型必须是 skill/agent/node/tool")
}

func normalizeSlug(value string) (string, error) {
	slug := strings.ToLower(strings.TrimSpace(value))
	if !pluginSlugRE.MatchString(slug) {
		return "", invalid("slug", "标识必须是小写字母/数字/连字符，且不超过 64 个字符")
	}
	return slug, nil
}

func normalizePluginPlatform(value string) (string, error) {
	platform := strings.ToLower(strings.TrimSpace(value))
	if platform == "" {
		return dm.PlatformAll, nil
	}
	switch platform {
	case dm.PlatformAll, dm.PlatformWin32, dm.PlatformDarwin, dm.PlatformLinux:
		return platform, nil
	}
	return "", invalid("platform", "平台必须是 all/win32/darwin/linux")
}

func cleanMediaID(value string) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(value), "asset:"))
}

func sanitizeName(value string) string {
	return truncateRunes(strings.TrimSpace(value), pluginNameLimit)
}
func sanitizeDesc(value string) string {
	return truncateRunes(strings.TrimSpace(value), pluginDescLimit)
}
func sanitizeAuthor(value string) string {
	return truncateRunes(strings.TrimSpace(value), pluginAuthorLimit)
}

func packageMediaOf(ctx context.Context, gdb *gorm.DB, appID uint64, mediaID string) (*dm.Media, error) {
	media, err := LookupMedia(ctx, gdb, appID, mediaID)
	if err != nil {
		if errors.Is(err, ErrMediaNotFound) {
			return nil, invalid("asset_id", "插件包不存在")
		}
		return nil, err
	}
	if media.Kind != dm.MediaKindPackage || media.MIME != "application/zip" {
		return nil, invalid("asset_id", "插件包必须是 zip")
	}
	return media, nil
}

func iconMediaOf(ctx context.Context, gdb *gorm.DB, appID uint64, mediaID string) error {
	if mediaID == "" {
		return nil
	}
	media, err := LookupMedia(ctx, gdb, appID, mediaID)
	if err != nil {
		if errors.Is(err, ErrMediaNotFound) {
			return invalid("icon_media_id", "图标媒资不存在")
		}
		return err
	}
	if media.Kind != dm.MediaKindImage {
		return invalid("icon_media_id", "图标必须是图片")
	}
	return nil
}

// groupMetaUpdates 生成发布/新建版本时的组级元数据更新：
// 服务端已配置的展示名优先，发布新版本不覆盖管理台/服务端配置，仅空值时用包内 display_name 兜底。
func groupMetaUpdates(group *dm.ContentPlugin, detected PackageDetected, now time.Time) map[string]any {
	updates := map[string]any{
		"description": sanitizeDesc(detected.Description),
		"author":      sanitizeAuthor(detected.Author),
		"updated_at":  now,
	}
	if group == nil || strings.TrimSpace(group.DisplayName) == "" {
		updates["display_name"] = sanitizeName(detected.DisplayName)
	}
	return updates
}

// commitVersion 更新组级元数据并插入一个版本；唯一冲突统一映射为「该版本已存在」。
func commitVersion(
	tx *gorm.DB,
	createdBy uint64,
	group *dm.ContentPlugin,
	detected PackageDetected,
	version, platform, mediaID, iconID string,
	publish bool,
	now time.Time,
) error {
	updates := groupMetaUpdates(group, detected, now)
	if iconID != "" {
		updates["icon_media_id"] = iconID
	}
	if err := tx.Model(&dm.ContentPlugin{}).Where("id = ?", group.ID).Updates(updates).Error; err != nil {
		return err
	}
	status := dm.ContentPluginStatusDraft
	var publishedAt *time.Time
	if publish {
		status = dm.ContentPluginStatusPublished
		publishedAt = &now
	}
	record := &dm.ContentPluginVersion{
		ID: strings.ToLower(ulid.New()), PackageID: group.ID, Version: version,
		Platform: platform, MediaID: mediaID, Status: status, PublishedAt: publishedAt,
		CreatedBy: createdBy, CreatedAt: now, UpdatedAt: now,
	}
	if err := tx.Create(record).Error; err != nil {
		if pgerr.IsUnique(err) {
			return invalid("version", "该版本已存在")
		}
		return err
	}
	return nil
}

// CreateContentPlugin 以包内身份新建插件（组 + 首个版本）；已存在同身份组时追加版本。
func CreateContentPlugin(
	ctx context.Context,
	gdb *gorm.DB,
	appID, createdBy uint64,
	appSlug string,
	in PluginVersionInput,
	base string,
) (*PluginGroupView, error) {
	platform, err := normalizePluginPlatform(in.Platform)
	if err != nil {
		return nil, err
	}
	media, err := packageMediaOf(ctx, gdb, appID, cleanMediaID(in.AssetID))
	if err != nil {
		return nil, err
	}
	finalMedia, detected, version, replacedMediaID, err := loadPackageForVersion(
		ctx, gdb, appID, createdBy, media, in.Version,
	)
	if err != nil {
		return nil, err
	}
	if detected.Kind == dm.ContentKindAgent {
		if verifyErr := validateAgentPackageForPublish(ctx, gdb, appID, finalMedia, detected); verifyErr != nil {
			if replacedMediaID != "" {
				cleanupOrphanPackageMedia(ctx, gdb, appID, finalMedia.ID)
			}
			return nil, verifyErr
		}
	}
	// 包体被改写成目标版本后，原/新媒资的清理都推迟到事务结果确定之后。
	committed := false
	if replacedMediaID != "" {
		defer func() {
			if !committed {
				cleanupOrphanPackageMedia(ctx, gdb, appID, finalMedia.ID)
				return
			}
			cleanupOrphanPackageMedia(ctx, gdb, appID, replacedMediaID)
		}()
	}
	iconID := cleanMediaID(in.IconMediaID)
	if err := iconMediaOf(ctx, gdb, appID, iconID); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	var group dm.ContentPlugin
	err = gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("app_id = ? AND kind = ? AND slug = ?", appID, detected.Kind, detected.Slug).
			Limit(1).Find(&group).Error; err != nil {
			return err
		}
		if group.ID == "" {
			group = dm.ContentPlugin{
				ID: strings.ToLower(ulid.New()), AppID: appID, Kind: detected.Kind, Slug: detected.Slug,
				DisplayName: sanitizeName(detected.DisplayName), Description: sanitizeDesc(detected.Description),
				Author: sanitizeAuthor(detected.Author), IconMediaID: iconID,
				CreatedBy: createdBy, CreatedAt: now, UpdatedAt: now,
			}
			if err := tx.Create(&group).Error; err != nil {
				if pgerr.IsUnique(err) {
					return invalid("kind", "该插件已存在，请在插件下发布新版本")
				}
				return err
			}
		}
		return commitVersion(tx, createdBy, &group, detected, version, platform, finalMedia.ID, iconID, in.Publish, now)
	})
	if err != nil {
		return nil, err
	}
	committed = true
	return getPluginGroupView(ctx, gdb, appID, appSlug, group.Kind, group.Slug, base)
}

// CreateContentPluginVersion 在指定插件下发布新版本；包内身份必须与路径一致。
func CreateContentPluginVersion(
	ctx context.Context,
	gdb *gorm.DB,
	appID, createdBy uint64,
	appSlug, kindParam, slugParam string,
	in PluginVersionInput,
	base string,
) (*PluginGroupView, error) {
	kind, err := normalizeKind(kindParam)
	if err != nil {
		return nil, err
	}
	slug, err := normalizeSlug(slugParam)
	if err != nil {
		return nil, err
	}
	platform, err := normalizePluginPlatform(in.Platform)
	if err != nil {
		return nil, err
	}
	group, err := findPluginGroup(ctx, gdb, appID, kind, slug)
	if err != nil {
		return nil, err
	}
	media, err := packageMediaOf(ctx, gdb, appID, cleanMediaID(in.AssetID))
	if err != nil {
		return nil, err
	}
	finalMedia, detected, version, replacedMediaID, err := loadPackageForVersion(
		ctx, gdb, appID, createdBy, media, in.Version,
	)
	if err != nil {
		return nil, err
	}
	if detected.Kind != kind || detected.Slug != slug {
		if replacedMediaID != "" {
			cleanupOrphanPackageMedia(ctx, gdb, appID, finalMedia.ID)
		}
		return nil, invalid("asset_id", "包内标识与当前插件不一致")
	}
	if detected.Kind == dm.ContentKindAgent {
		if verifyErr := validateAgentPackageForPublish(ctx, gdb, appID, finalMedia, detected); verifyErr != nil {
			if replacedMediaID != "" {
				cleanupOrphanPackageMedia(ctx, gdb, appID, finalMedia.ID)
			}
			return nil, verifyErr
		}
	}
	committed := false
	if replacedMediaID != "" {
		defer func() {
			if !committed {
				cleanupOrphanPackageMedia(ctx, gdb, appID, finalMedia.ID)
				return
			}
			cleanupOrphanPackageMedia(ctx, gdb, appID, replacedMediaID)
		}()
	}
	iconID := cleanMediaID(in.IconMediaID)
	if err := iconMediaOf(ctx, gdb, appID, iconID); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if err := gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return commitVersion(tx, createdBy, group, detected, version, platform, finalMedia.ID, iconID, in.Publish, now)
	}); err != nil {
		return nil, err
	}
	committed = true
	return getPluginGroupView(ctx, gdb, appID, appSlug, kind, slug, base)
}

// UpdateContentPlugin 修改组级元数据与图标；身份不可改。
func UpdateContentPlugin(
	ctx context.Context,
	gdb *gorm.DB,
	appID uint64,
	appSlug, kindParam, slugParam string,
	in PluginUpdateInput,
	base string,
) (*PluginGroupView, error) {
	kind, err := normalizeKind(kindParam)
	if err != nil {
		return nil, err
	}
	slug, err := normalizeSlug(slugParam)
	if err != nil {
		return nil, err
	}
	group, err := findPluginGroup(ctx, gdb, appID, kind, slug)
	if err != nil {
		return nil, err
	}
	updates := map[string]any{"updated_at": time.Now().UTC()}
	if in.DisplayName != nil {
		name := strings.TrimSpace(*in.DisplayName)
		if n := runeLen(name); n < 1 || n > pluginNameLimit {
			return nil, invalid("display_name", "名称必须是 1-80 个字符")
		}
		updates["display_name"] = name
	}
	if in.Description != nil {
		desc := strings.TrimSpace(*in.Description)
		if runeLen(desc) > pluginDescLimit {
			return nil, invalid("description", "描述不能超过 500 个字符")
		}
		updates["description"] = desc
	}
	if in.Author != nil {
		author := strings.TrimSpace(*in.Author)
		if runeLen(author) > pluginAuthorLimit {
			return nil, invalid("author", "作者不能超过 64 个字符")
		}
		updates["author"] = author
	}
	newIcon := group.IconMediaID
	if in.IconMediaID != nil {
		iconID := cleanMediaID(*in.IconMediaID)
		if err := iconMediaOf(ctx, gdb, appID, iconID); err != nil {
			return nil, err
		}
		newIcon = iconID
		updates["icon_media_id"] = iconID
	}
	if err := gdb.WithContext(ctx).Model(&dm.ContentPlugin{}).
		Where("id = ? AND app_id = ?", group.ID, appID).Updates(updates).Error; err != nil {
		return nil, err
	}
	if group.IconMediaID != "" && group.IconMediaID != newIcon {
		cleanupOrphanIconMedia(ctx, gdb, appID, group.IconMediaID)
	}
	return getPluginGroupView(ctx, gdb, appID, appSlug, kind, slug, base)
}

// DeleteContentPlugin 删除插件及其全部版本，并清理无引用的包体与图标媒资。
func DeleteContentPlugin(ctx context.Context, gdb *gorm.DB, appID uint64, kindParam, slugParam string) (int, error) {
	kind, err := normalizeKind(kindParam)
	if err != nil {
		return 0, err
	}
	slug, err := normalizeSlug(slugParam)
	if err != nil {
		return 0, err
	}
	group, err := findPluginGroup(ctx, gdb, appID, kind, slug)
	if err != nil {
		return 0, err
	}
	var versions []dm.ContentPluginVersion
	if err := gdb.WithContext(ctx).Where("package_id = ?", group.ID).Find(&versions).Error; err != nil {
		return 0, err
	}
	if err := gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("package_id = ?", group.ID).Delete(&dm.ContentPluginVersion{}).Error; err != nil {
			return err
		}
		return tx.Where("id = ? AND app_id = ?", group.ID, appID).Delete(&dm.ContentPlugin{}).Error
	}); err != nil {
		return 0, err
	}
	for _, version := range versions {
		cleanupOrphanPackageMedia(ctx, gdb, appID, version.MediaID)
	}
	if group.IconMediaID != "" {
		cleanupOrphanIconMedia(ctx, gdb, appID, group.IconMediaID)
	}
	return len(versions), nil
}

// SetContentPluginVersionStatus 用 CAS 发布或撤回单个版本。
func SetContentPluginVersionStatus(
	ctx context.Context,
	gdb *gorm.DB,
	appID uint64,
	appSlug, pid string,
	status int,
	base string,
) (*PluginGroupView, error) {
	version, err := findPluginVersion(ctx, gdb, appID, pid)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	var res *gorm.DB
	switch status {
	case dm.ContentPluginStatusPublished:
		res = gdb.WithContext(ctx).Model(&dm.ContentPluginVersion{}).
			Where("id = ? AND status IN (?, ?)", version.ID,
				dm.ContentPluginStatusDraft, dm.ContentPluginStatusWithdrawn).
			Updates(map[string]any{
				"status":       dm.ContentPluginStatusPublished,
				"published_at": now,
				"updated_at":   now,
			})
	case dm.ContentPluginStatusWithdrawn:
		res = gdb.WithContext(ctx).Model(&dm.ContentPluginVersion{}).
			Where("id = ? AND status = ?", version.ID, dm.ContentPluginStatusPublished).
			Updates(map[string]any{
				"status":     dm.ContentPluginStatusWithdrawn,
				"updated_at": now,
			})
	default:
		return nil, invalid("status", "状态必须是 2（发布）或 3（撤回）")
	}
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, invalid("status", "当前状态已变化，请刷新后重试")
	}
	return groupViewOf(ctx, gdb, appID, appSlug, version.PackageID, base)
}

// DeleteContentPluginVersion 删除草稿版本；包体无引用时清理。返回被删版本的组身份与版本号用于审计。
func DeleteContentPluginVersion(ctx context.Context, gdb *gorm.DB, appID uint64, pid string) (kind, slug, version string, err error) {
	row, err := findPluginVersion(ctx, gdb, appID, pid)
	if err != nil {
		return "", "", "", err
	}
	if row.Status != dm.ContentPluginStatusDraft {
		return "", "", "", invalid("status", "仅草稿版本可删除")
	}
	var group dm.ContentPlugin
	if err := gdb.WithContext(ctx).Where("id = ? AND app_id = ?", row.PackageID, appID).Limit(1).Find(&group).Error; err != nil {
		return "", "", "", err
	}
	res := gdb.WithContext(ctx).
		Where("id = ? AND status = ?", row.ID, dm.ContentPluginStatusDraft).
		Delete(&dm.ContentPluginVersion{})
	if res.Error != nil {
		return "", "", "", res.Error
	}
	if res.RowsAffected == 0 {
		return "", "", "", ErrContentPluginNotFound
	}
	cleanupOrphanPackageMedia(ctx, gdb, appID, row.MediaID)
	return group.Kind, group.Slug, row.Version, nil
}

// ListContentPlugins 返回组分页列表；状态、最新版本、版本数均由版本派生。
func ListContentPlugins(
	ctx context.Context,
	gdb *gorm.DB,
	appID uint64,
	appSlug string,
	q PluginListQuery,
	base string,
) (PluginListResult, error) {
	page := q.Page
	if page < 1 {
		page = 1
	}
	pageSize := q.PageSize
	if pageSize < 1 {
		pageSize = pluginListPageSize
	}
	if pageSize > pluginListMaxSize {
		pageSize = pluginListMaxSize
	}
	where := []string{"p.app_id = ?"}
	args := []any{appID}
	if kind := strings.ToLower(strings.TrimSpace(q.Kind)); kind != "" {
		where = append(where, "p.kind = ?")
		args = append(args, kind)
	}
	if keyword := strings.TrimSpace(q.Q); keyword != "" {
		pattern := "%" + escapeLikePattern(keyword) + "%"
		where = append(where, `(p.slug ILIKE ? ESCAPE '\' OR p.display_name ILIKE ? ESCAPE '\')`)
		args = append(args, pattern, pattern)
	}
	switch q.Status {
	case dm.ContentPluginStatusPublished:
		where = append(where, `EXISTS (SELECT 1 FROM app_default_content_plugin_versions v WHERE v.package_id = p.id AND v.status = 2)`)
	case dm.ContentPluginStatusDraft:
		where = append(where,
			`NOT EXISTS (SELECT 1 FROM app_default_content_plugin_versions v WHERE v.package_id = p.id AND v.status = 2)`,
			`EXISTS (SELECT 1 FROM app_default_content_plugin_versions v WHERE v.package_id = p.id AND v.status = 1)`,
		)
	case dm.ContentPluginStatusWithdrawn:
		where = append(where,
			`NOT EXISTS (SELECT 1 FROM app_default_content_plugin_versions v WHERE v.package_id = p.id AND v.status = 2)`,
			`NOT EXISTS (SELECT 1 FROM app_default_content_plugin_versions v WHERE v.package_id = p.id AND v.status = 1)`,
		)
	}
	clause := strings.Join(where, " AND ")
	build := func() *gorm.DB {
		return gdb.WithContext(ctx).Table("app_default_content_plugins AS p").Where(clause, args...)
	}
	var total int64
	if err := build().Count(&total).Error; err != nil {
		return PluginListResult{}, err
	}
	var rows []dm.ContentPlugin
	if err := build().Select("p.*").
		Order("p.updated_at DESC, p.id DESC").
		Limit(pageSize).Offset((page - 1) * pageSize).
		Scan(&rows).Error; err != nil {
		return PluginListResult{}, err
	}
	result := PluginListResult{Page: page, PageSize: pageSize, Total: total, Groups: make([]PluginGroupView, 0, len(rows))}
	if len(rows) == 0 {
		return result, nil
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	versions, err := loadVersionRows(ctx, gdb, appID, "v.package_id IN ?", ids)
	if err != nil {
		return PluginListResult{}, err
	}
	byGroup := map[string][]pluginVersionRow{}
	for _, version := range versions {
		byGroup[version.PackageID] = append(byGroup[version.PackageID], version)
	}
	for _, row := range rows {
		result.Groups = append(result.Groups, groupViewOfRows(row, byGroup[row.ID], base, appSlug))
	}
	return result, nil
}

// PublicContentPluginsOf 构建公开目录：只含有已发布版本的组，每组最多 10 个已发布版本。
func PublicContentPluginsOf(
	ctx context.Context,
	gdb *gorm.DB,
	a *coremodel.App,
	base string,
) (PublicContentPackagesView, error) {
	sql := `
SELECT * FROM (
  SELECT p.id AS group_id, p.kind, p.slug, p.display_name, p.description, p.author, p.icon_media_id,
         v.id AS id, v.version, v.platform, v.media_id, v.published_at,
         COALESCE(m.size, 0) AS size, COALESCE(m.sha256, '') AS sha256, COALESCE(m.original_name, '') AS file_name,
         ROW_NUMBER() OVER (PARTITION BY p.id ORDER BY v.published_at DESC, v.id DESC) AS rn,
         MAX(v.published_at) OVER (PARTITION BY p.id) AS group_at
  FROM app_default_content_plugins p
  JOIN app_default_content_plugin_versions v ON v.package_id = p.id AND v.status = 2 AND v.published_at IS NOT NULL
  LEFT JOIN app_default_media m ON m.app_id = p.app_id AND m.id = v.media_id
  WHERE p.app_id = ?
) t
WHERE t.rn <= ?
ORDER BY t.group_at DESC, t.kind, t.slug, t.published_at DESC
LIMIT ?`
	var rows []publicContentRow
	if err := gdb.WithContext(ctx).Raw(sql, a.ID, pluginVersionLimit, pluginCatalogLimit*pluginVersionLimit).Scan(&rows).Error; err != nil {
		return PublicContentPackagesView{}, err
	}
	view := PublicContentPackagesView{Schema: 1, App: a.Slug, Packages: make([]PublicContentPackage, 0)}
	index := map[string]int{}
	for _, row := range rows {
		key := row.Kind + ":" + row.Slug
		pos, ok := index[key]
		if !ok {
			if len(view.Packages) >= pluginCatalogLimit {
				continue
			}
			pos = len(view.Packages)
			index[key] = pos
			view.Packages = append(view.Packages, PublicContentPackage{
				Key: key, Kind: row.Kind, Slug: row.Slug,
				DisplayName: row.DisplayName,
				Description: truncateRunes(row.Description, pluginDescLimit),
				Author:      row.Author,
				IconURL:     contentAssetURL(base, a.Slug, row.IconMediaID),
				Versions:    make([]PublicContentPackageVersion, 0, pluginVersionLimit),
			})
		}
		pkg := &view.Packages[pos]
		pkg.Versions = append(pkg.Versions, PublicContentPackageVersion{
			ID: row.ID, Version: row.Version, Platform: row.Platform,
			Size: row.Size, SHA256: row.SHA256,
			FileName:    fileNameOrFallback(row.Slug, row.Version, row.FileName),
			DownloadURL: contentAssetURL(base, a.Slug, row.MediaID),
			PublishedAt: row.PublishedAt,
		})
		if row.GroupAt != nil && (view.UpdatedAt == nil || row.GroupAt.After(*view.UpdatedAt)) {
			t := *row.GroupAt
			view.UpdatedAt = &t
		}
	}
	return view, nil
}

type publicContentRow struct {
	Kind        string     `gorm:"column:kind"`
	Slug        string     `gorm:"column:slug"`
	DisplayName string     `gorm:"column:display_name"`
	Description string     `gorm:"column:description"`
	Author      string     `gorm:"column:author"`
	IconMediaID string     `gorm:"column:icon_media_id"`
	ID          string     `gorm:"column:id"`
	Version     string     `gorm:"column:version"`
	Platform    string     `gorm:"column:platform"`
	MediaID     string     `gorm:"column:media_id"`
	PublishedAt *time.Time `gorm:"column:published_at"`
	Size        int64      `gorm:"column:size"`
	SHA256      string     `gorm:"column:sha256"`
	FileName    string     `gorm:"column:file_name"`
	GroupAt     *time.Time `gorm:"column:group_at"`
}

func loadVersionRows(ctx context.Context, gdb *gorm.DB, appID uint64, where string, args ...any) ([]pluginVersionRow, error) {
	var rows []pluginVersionRow
	err := gdb.WithContext(ctx).Table("app_default_content_plugin_versions AS v").
		Select(`v.id, v.package_id, v.version, v.platform, v.media_id, v.status, v.published_at, v.created_at,
		        COALESCE(m.size, 0) AS size, COALESCE(m.sha256, '') AS sha256, COALESCE(m.original_name, '') AS file_name`).
		Joins("LEFT JOIN app_default_media m ON m.app_id = ? AND m.id = v.media_id", appID).
		Where(where, args...).
		Order("v.created_at DESC, v.id DESC").
		Scan(&rows).Error
	return rows, err
}

func findPluginGroup(ctx context.Context, gdb *gorm.DB, appID uint64, kind, slug string) (*dm.ContentPlugin, error) {
	var row dm.ContentPlugin
	if err := gdb.WithContext(ctx).
		Where("app_id = ? AND kind = ? AND slug = ?", appID, kind, slug).
		Limit(1).Find(&row).Error; err != nil {
		return nil, err
	}
	if row.ID == "" {
		return nil, ErrContentPluginNotFound
	}
	return &row, nil
}

func findPluginVersion(ctx context.Context, gdb *gorm.DB, appID uint64, pid string) (*dm.ContentPluginVersion, error) {
	var row dm.ContentPluginVersion
	if err := gdb.WithContext(ctx).Table("app_default_content_plugin_versions AS v").
		Select("v.*").
		Joins("JOIN app_default_content_plugins AS p ON p.id = v.package_id").
		Where("v.id = ? AND p.app_id = ?", strings.TrimSpace(pid), appID).
		Limit(1).Scan(&row).Error; err != nil {
		return nil, err
	}
	if row.ID == "" {
		return nil, ErrContentPluginNotFound
	}
	return &row, nil
}

func getPluginGroupView(
	ctx context.Context,
	gdb *gorm.DB,
	appID uint64,
	appSlug, kind, slug string,
	base string,
) (*PluginGroupView, error) {
	group, err := findPluginGroup(ctx, gdb, appID, kind, slug)
	if err != nil {
		return nil, err
	}
	return groupViewOf(ctx, gdb, appID, appSlug, group.ID, base)
}

func groupViewOf(
	ctx context.Context,
	gdb *gorm.DB,
	appID uint64,
	appSlug, packageID string,
	base string,
) (*PluginGroupView, error) {
	var group dm.ContentPlugin
	if err := gdb.WithContext(ctx).
		Where("id = ? AND app_id = ?", packageID, appID).
		Limit(1).Find(&group).Error; err != nil {
		return nil, err
	}
	if group.ID == "" {
		return nil, ErrContentPluginNotFound
	}
	versions, err := loadVersionRows(ctx, gdb, appID, "v.package_id = ?", group.ID)
	if err != nil {
		return nil, err
	}
	view := groupViewOfRows(group, versions, base, appSlug)
	return &view, nil
}

func groupViewOfRows(group dm.ContentPlugin, versions []pluginVersionRow, base, appSlug string) PluginGroupView {
	view := PluginGroupView{
		Key: group.Kind + ":" + group.Slug, Kind: group.Kind, Slug: group.Slug,
		DisplayName: group.DisplayName, Description: group.Description, Author: group.Author,
		IconURL:   contentAssetURL(base, appSlug, group.IconMediaID),
		Status:    pluginStatusOf(versions),
		CreatedAt: group.CreatedAt, UpdatedAt: group.UpdatedAt,
		Versions: make([]PluginVersionView, 0, len(versions)),
	}
	for index, version := range versions {
		if index == 0 {
			view.LatestVersion = version.Version
			view.Size = version.Size
		}
		view.Versions = append(view.Versions, PluginVersionView{
			ID: version.ID, Version: version.Version, Platform: version.Platform,
			Size: version.Size, SHA256: version.SHA256, Status: version.Status,
			FileName:    fileNameOrFallback(group.Slug, version.Version, version.FileName),
			PublishedAt: version.PublishedAt, CreatedAt: version.CreatedAt,
			DownloadURL: contentAssetURL(base, appSlug, version.MediaID),
		})
	}
	view.VersionCount = len(versions)
	return view
}

// pluginStatusOf 按 published > draft > withdrawn 派生组状态。
func pluginStatusOf(versions []pluginVersionRow) string {
	hasDraft := false
	for _, version := range versions {
		if version.Status == dm.ContentPluginStatusPublished {
			return "published"
		}
		if version.Status == dm.ContentPluginStatusDraft {
			hasDraft = true
		}
	}
	if hasDraft {
		return "draft"
	}
	return "withdrawn"
}

// cleanupOrphanPackageMedia 只清理不再被任何版本引用的 package 媒资；失败只告警。
func cleanupOrphanPackageMedia(ctx context.Context, gdb *gorm.DB, appID uint64, mediaID string) {
	if mediaID == "" {
		return
	}
	var refs int64
	if err := gdb.WithContext(ctx).Model(&dm.ContentPluginVersion{}).
		Where("media_id = ?", mediaID).Count(&refs).Error; err != nil {
		logger.L().Warn("插件包媒资引用统计失败", zap.Error(err))
		return
	}
	if refs > 0 {
		return
	}
	cleanupMediaIfKind(ctx, gdb, appID, mediaID, dm.MediaKindPackage)
}

// cleanupOrphanIconMedia 只清理不再被任何插件组引用的 image 媒资；失败只告警。
func cleanupOrphanIconMedia(ctx context.Context, gdb *gorm.DB, appID uint64, mediaID string) {
	if mediaID == "" {
		return
	}
	var refs int64
	if err := gdb.WithContext(ctx).Model(&dm.ContentPlugin{}).
		Where("app_id = ? AND icon_media_id = ?", appID, mediaID).Count(&refs).Error; err != nil {
		logger.L().Warn("插件图标媒资引用统计失败", zap.Error(err))
		return
	}
	if refs > 0 {
		return
	}
	cleanupMediaIfKind(ctx, gdb, appID, mediaID, dm.MediaKindImage)
}

func cleanupMediaIfKind(ctx context.Context, gdb *gorm.DB, appID uint64, mediaID, kind string) {
	media, err := LookupMedia(ctx, gdb, appID, mediaID)
	if err != nil {
		if !errors.Is(err, ErrMediaNotFound) {
			logger.L().Warn("插件媒资读取失败", zap.Error(err))
		}
		return
	}
	if media.Kind != kind {
		return
	}
	outcome, err := storage.DeleteRefVerified(ctx, RefOf(media))
	if err != nil || outcome != storage.DeleteGone {
		logger.L().Warn("插件媒资删除未能复核", zap.Error(err))
		return
	}
	if err := gdb.WithContext(ctx).Where("app_id = ? AND id = ?", appID, media.ID).Delete(&dm.Media{}).Error; err != nil {
		logger.L().Warn("插件媒资行删除失败", zap.Error(err))
	}
}

func contentPluginDetectError(err error) error {
	if errors.Is(err, ErrPackageUnsupported) {
		return invalid("asset_id", err.Error())
	}
	return err
}

func fileNameOrFallback(slug, version, fileName string) string {
	if strings.TrimSpace(fileName) != "" {
		return fileName
	}
	return fmt.Sprintf("%s-%s.zip", slug, version)
}

func contentAssetURL(base, appSlug, mediaID string) string {
	if mediaID == "" {
		return ""
	}
	path := "/api/apps/" + appSlug + "/assets/" + mediaID
	if base == "" {
		return path
	}
	return strings.TrimRight(base, "/") + path
}
