package service

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	dm "lingdong-api/apps/default/model"
	"lingdong-api/internal/canvasbuiltin"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/canvasstore"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/pluginpolicy"
	"lingdong-api/internal/pkg/pluginstore"
	"lingdong-api/internal/pluginrunner"
)

// 插件包分发目录与限制（与桌面安装器/发布端同一口径）。
const (
	canvasPluginObjectsDirName  = "canvas-plugins"
	canvasPluginStagingDirName  = "canvas-plugin-staging"
	canvasPluginStagingMetaFile = ".install.json"
	canvasPluginStagingTTL      = 10 * time.Minute
	canvasPluginMaxExtracted    = 100 << 20
	canvasPluginMaxEntries      = 5000
	canvasPluginMaxPerUser      = 200
	canvasPluginObjectTTL       = 24 * time.Hour
	// canvasPluginSourceUpload 标记“用户上传包”（无市场版本行，元数据落在 installs 列）。
	canvasPluginSourceUpload = "upload"
)

var (
	canvasPluginEntryRE = regexp.MustCompile(`^[A-Za-z0-9._-]+\.(js|mjs)$`)
	canvasPluginTokenRE = regexp.MustCompile(`^[a-f0-9]{32}$`)
	canvasPluginKinds   = map[string]struct{}{
		dm.ContentKindSkill: {}, dm.ContentKindAgent: {},
		dm.ContentKindNode: {}, dm.ContentKindTool: {},
	}
)

// CanvasPluginResolve 是 resolve 的结果；Controller 负责转成共享契约 JSON。
type CanvasPluginResolve struct {
	Token           string
	Kind            string
	Slug            string
	Name            string
	DisplayName     string
	Version         string
	Description     string
	Author          string
	EntryRel        string
	Sha256          string
	RequiresConsent bool
	Risk            string
	RiskReasons     []string
	Partial         []string
	Dependencies    []CanvasPluginDependency
	ExistingVersion string
}

// CanvasPluginCatalogItem 是已安装插件列表项。
type CanvasPluginCatalogItem struct {
	Key         string
	Kind        string
	ID          string
	Name        string
	DisplayName string
	Version     string
	Description string
	Author      string
	Sha256      string
	Executable  bool
	EntryURL    string
	Icon        string
	InstalledAt string
}

type canvasPluginStagingMeta struct {
	Token           string    `json:"token"`
	VersionID       string    `json:"versionId"`
	Kind            string    `json:"kind"`
	Slug            string    `json:"slug"`
	Version         string    `json:"version"`
	Sha256          string    `json:"sha256"`
	EntryRel        string    `json:"entryRel"`
	RequiresConsent bool      `json:"requiresConsent"`
	Risk            string    `json:"risk"`
	RiskReasons     []string  `json:"riskReasons"`
	Partial         []string  `json:"partial"`
	CreatedAt       time.Time `json:"createdAt"`
	// 以下字段服务端内部使用：市场安装为空，上传安装携带包元数据。
	Source       string                   `json:"source,omitempty"`
	DisplayName  string                   `json:"displayName,omitempty"`
	Description  string                   `json:"description,omitempty"`
	Author       string                   `json:"author,omitempty"`
	NodeName     string                   `json:"nodeName,omitempty"`
	ToolNames    []string                 `json:"toolNames,omitempty"`
	Dependencies []CanvasPluginDependency `json:"dependencies,omitempty"`
}

// CanvasPluginDependency 是智能体包声明的技能依赖。
type CanvasPluginDependency struct {
	Slug string `json:"slug"`
	Kind string `json:"kind"`
}

func canvasPluginObjectsRoot() string { return pluginstore.ObjectsRoot() }

func canvasPluginStagingRoot() string { return pluginstore.StagingRoot() }

func canvasPluginObjectDir(sha string) string { return pluginstore.ObjectDir(sha) }

func defaultPluginAppID(gdb *gorm.DB) (uint64, error) {
	var app model.App
	if err := gdb.Where("slug = ?", "default").First(&app).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, errs.CanvasPluginNotFound
		}
		return 0, err
	}
	return app.ID, nil
}

// ResolveCanvasPlugin 校验并解压到暂存目录，返回一次性 token 与识别结果。
func ResolveCanvasPlugin(
	ctx context.Context,
	gdb *gorm.DB,
	userID uint64,
	versionID string,
) (CanvasPluginResolve, error) {
	var out CanvasPluginResolve
	versionID = strings.TrimSpace(versionID)
	if versionID == "" {
		return out, errs.CanvasPluginNotFound
	}
	var version dm.ContentPluginVersion
	if err := gdb.WithContext(ctx).Where("id = ?", versionID).First(&version).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return out, errs.CanvasPluginNotFound
		}
		return out, err
	}
	if version.Status != dm.ContentPluginStatusPublished {
		return out, errs.CanvasPluginVersionInvalid
	}
	var group dm.ContentPlugin
	if err := gdb.WithContext(ctx).Where("id = ?", version.PackageID).First(&group).Error; err != nil {
		return out, errs.CanvasPluginNotFound
	}
	appID, err := defaultPluginAppID(gdb.WithContext(ctx))
	if err != nil {
		return out, err
	}
	if group.AppID != appID {
		return out, errs.CanvasPluginNotFound
	}
	if !pluginpolicy.AllowKind(group.Kind) {
		return out, errs.CanvasPluginInstallDisabled
	}
	var media dm.Media
	if err := gdb.WithContext(ctx).Where("id = ?", version.MediaID).First(&media).Error; err != nil {
		return out, errs.CanvasPluginNotFound
	}
	body, err := readPackageBody(ctx, &media)
	if err != nil {
		return out, err
	}
	sum := sha256.Sum256(body)
	sha := hex.EncodeToString(sum[:])
	if media.SHA256 != "" && !strings.EqualFold(media.SHA256, sha) {
		return out, errs.CanvasPluginPackageInvalid
	}
	detected, err := DetectPackage(body)
	if err != nil {
		return out, errs.CanvasPluginPackageInvalid
	}
	if detected.Kind != group.Kind || detected.Slug != group.Slug || detected.Version != version.Version {
		return out, errs.CanvasPluginVersionInvalid
	}

	inspect, err := inspectCanvasPluginEntry(body, detected)
	if err != nil {
		return out, errs.CanvasPluginPackageInvalid
	}
	if err := validateCanvasPluginConflicts(
		gdb.WithContext(ctx), userID, group.Kind, group.Kind+":"+group.Slug, group.Slug,
		inspect.NodeName, inspect.ToolNames,
	); err != nil {
		return out, err
	}

	token, err := newCanvasPluginToken()
	if err != nil {
		return out, err
	}
	staging := filepath.Join(canvasPluginStagingRoot(), token)
	if err := extractCanvasPluginPackage(body, staging); err != nil {
		_ = os.RemoveAll(staging)
		if errors.Is(err, errPackageTooLarge) {
			return out, errs.CanvasPluginTooLarge
		}
		return out, errs.CanvasPluginPackageInvalid
	}

	key := group.Kind + ":" + group.Slug
	existingVersion := ""
	if existing, _ := findCanvasPluginInstall(gdb.WithContext(ctx), userID, key); existing != nil {
		existingVersion = versionTextOf(gdb.WithContext(ctx), existing.VersionID)
	}
	requiresConsent := group.Kind == dm.ContentKindNode || group.Kind == dm.ContentKindTool
	risk := "low"
	riskReasons := []string{}
	if requiresConsent {
		risk = "high"
		riskReasons = append(riskReasons, "安装后在页面内执行插件代码，可访问当前账号数据")
	}
	name := strings.TrimSpace(inspect.Name)
	if name == "" {
		name = group.Slug
	}
	meta := canvasPluginStagingMeta{
		Token: token, VersionID: version.ID, Kind: group.Kind, Slug: group.Slug,
		Version: version.Version, Sha256: sha, EntryRel: inspect.EntryRel,
		RequiresConsent: requiresConsent, Risk: risk, RiskReasons: riskReasons,
		Partial: inspect.Partial, CreatedAt: time.Now(),
		NodeName: inspect.NodeName, ToolNames: inspect.ToolNames,
		Dependencies: inspect.Dependencies,
	}
	if err := writeCanvasPluginStagingMeta(staging, meta); err != nil {
		_ = os.RemoveAll(staging)
		return out, err
	}
	cleanupCanvasPluginStaging()

	out = CanvasPluginResolve{
		Token: token, Kind: group.Kind, Slug: group.Slug, Name: name,
		DisplayName: group.DisplayName, Version: version.Version,
		Description: group.Description, Author: group.Author,
		EntryRel: inspect.EntryRel, Sha256: sha, RequiresConsent: requiresConsent,
		Risk: risk, RiskReasons: riskReasons, Partial: inspect.Partial,
		Dependencies:    inspect.Dependencies,
		ExistingVersion: existingVersion,
	}
	if out.DisplayName == "" {
		out.DisplayName = detected.DisplayName
	}
	return out, nil
}

// ResolveCanvasPluginUpload 校验用户上传的 zip 并落暂存，返回一次性 token。
//
// 与市场 resolve 共用全部安全校验（Zip Slip/条目上限/大小/清单），差异只有两点：
// 无市场版本行；元数据（名称/描述/作者/版本/节点名/工具名）随 staging meta 落库。
func ResolveCanvasPluginUpload(
	ctx context.Context,
	gdb *gorm.DB,
	userID uint64,
	body []byte,
	iconURL string,
) (CanvasPluginResolve, error) {
	var out CanvasPluginResolve
	if len(body) == 0 {
		return out, errs.CanvasPluginPackageInvalid
	}
	if len(body) > canvasPluginMaxExtracted {
		return out, errs.CanvasPluginTooLarge
	}
	detected, err := DetectPackage(body)
	if err != nil {
		return out, errs.CanvasPluginPackageInvalid
	}
	if !pluginpolicy.AllowKind(detected.Kind) {
		return out, errs.CanvasPluginInstallDisabled
	}
	inspect, err := inspectCanvasPluginEntry(body, detected)
	if err != nil {
		return out, errs.CanvasPluginPackageInvalid
	}
	key := detected.Kind + ":" + detected.Slug
	if err := validateCanvasPluginConflicts(
		gdb.WithContext(ctx), userID, detected.Kind, key, detected.Slug,
		inspect.NodeName, inspect.ToolNames,
	); err != nil {
		return out, err
	}
	existingVersion := ""
	if existing, _ := findCanvasPluginInstall(gdb.WithContext(ctx), userID, key); existing != nil {
		existingVersion = existing.Version
		if existingVersion == "" {
			existingVersion = versionTextOf(gdb.WithContext(ctx), existing.VersionID)
		}
	}
	sum := sha256.Sum256(body)
	sha := hex.EncodeToString(sum[:])
	token, err := newCanvasPluginToken()
	if err != nil {
		return out, err
	}
	staging := filepath.Join(canvasPluginStagingRoot(), token)
	if err := extractCanvasPluginPackage(body, staging); err != nil {
		_ = os.RemoveAll(staging)
		if errors.Is(err, errPackageTooLarge) {
			return out, errs.CanvasPluginTooLarge
		}
		return out, errs.CanvasPluginPackageInvalid
	}
	requiresConsent := detected.Kind == dm.ContentKindNode || detected.Kind == dm.ContentKindTool
	risk := "low"
	riskReasons := []string{}
	if requiresConsent {
		risk = "high"
		riskReasons = append(riskReasons, "安装后在页面内执行插件代码，可访问当前账号数据")
	}
	name := strings.TrimSpace(inspect.Name)
	if name == "" {
		name = detected.Slug
	}
	meta := canvasPluginStagingMeta{
		Token: token, Kind: detected.Kind, Slug: detected.Slug, Version: detected.Version,
		Sha256: sha, EntryRel: inspect.EntryRel, RequiresConsent: requiresConsent,
		Risk: risk, RiskReasons: riskReasons, Partial: inspect.Partial, CreatedAt: time.Now(),
		Source: canvasPluginSourceUpload, DisplayName: detected.DisplayName,
		Description: detected.Description, Author: detected.Author,
		NodeName: inspect.NodeName, ToolNames: inspect.ToolNames,
		Dependencies: inspect.Dependencies,
	}
	if err := writeCanvasPluginStagingMeta(staging, meta); err != nil {
		_ = os.RemoveAll(staging)
		return out, err
	}
	cleanupCanvasPluginStaging()
	return CanvasPluginResolve{
		Token: token, Kind: detected.Kind, Slug: detected.Slug, Name: name,
		DisplayName: detected.DisplayName, Version: detected.Version,
		Description: detected.Description, Author: detected.Author,
		EntryRel: inspect.EntryRel, Sha256: sha, RequiresConsent: requiresConsent,
		Risk: risk, RiskReasons: riskReasons, Partial: inspect.Partial,
		Dependencies: inspect.Dependencies, ExistingVersion: existingVersion,
	}, nil
}

// CommitCanvasPlugin 复核 token 后落盘对象目录并写安装记录。
func CommitCanvasPlugin(
	ctx context.Context,
	gdb *gorm.DB,
	userID uint64,
	token string,
	confirm bool,
	force bool,
	iconURL string,
) (key string, replaced bool, err error) {
	token = strings.TrimSpace(token)
	if !canvasPluginTokenRE.MatchString(token) {
		return "", false, errs.CanvasPluginStagingExpired
	}
	staging := filepath.Join(canvasPluginStagingRoot(), token)
	meta, err := readCanvasPluginStagingMeta(staging)
	if err != nil {
		return "", false, errs.CanvasPluginStagingExpired
	}
	if time.Since(meta.CreatedAt) > canvasPluginStagingTTL {
		_ = os.RemoveAll(staging)
		return "", false, errs.CanvasPluginStagingExpired
	}
	// A14/A22：提交前重查版本与包体摘要，防 resolve 后目录被替换/撤回。
	// 上传包没有市场版本行，只信任 staging meta（resolve 阶段已完成校验）。
	versionID := ""
	if meta.Source != canvasPluginSourceUpload {
		var version dm.ContentPluginVersion
		if err := gdb.WithContext(ctx).Where("id = ?", meta.VersionID).First(&version).Error; err != nil {
			return "", false, errs.CanvasPluginVersionInvalid
		}
		if version.Status != dm.ContentPluginStatusPublished || version.Version != meta.Version {
			return "", false, errs.CanvasPluginVersionInvalid
		}
		var group dm.ContentPlugin
		if err := gdb.WithContext(ctx).Where("id = ?", version.PackageID).First(&group).Error; err != nil {
			return "", false, errs.CanvasPluginVersionInvalid
		}
		if group.Kind != meta.Kind || group.Slug != meta.Slug {
			return "", false, errs.CanvasPluginVersionInvalid
		}
		appID, err := defaultPluginAppID(gdb.WithContext(ctx))
		if err != nil {
			return "", false, err
		}
		if group.AppID != appID {
			return "", false, errs.CanvasPluginVersionInvalid
		}
		var media dm.Media
		if err := gdb.WithContext(ctx).Where("id = ?", version.MediaID).First(&media).Error; err != nil {
			return "", false, errs.CanvasPluginVersionInvalid
		}
		if media.SHA256 != "" && !strings.EqualFold(media.SHA256, meta.Sha256) {
			return "", false, errs.CanvasPluginVersionInvalid
		}
		versionID = version.ID
	}
	if meta.RequiresConsent && !confirm {
		return "", false, errs.CanvasPluginConsentRequired
	}
	if !pluginpolicy.AllowKind(meta.Kind) {
		return "", false, errs.CanvasPluginInstallDisabled
	}

	key = meta.Kind + ":" + meta.Slug
	if err := validateCanvasPluginConflicts(
		gdb.WithContext(ctx), userID, meta.Kind, key, meta.Slug,
		meta.NodeName, meta.ToolNames,
	); err != nil {
		return "", false, err
	}
	existing, err := findCanvasPluginInstall(gdb.WithContext(ctx), userID, key)
	if err != nil {
		return "", false, err
	}
	if existing != nil {
		installedVersion := existing.Version
		if installedVersion == "" {
			installedVersion = versionTextOf(gdb.WithContext(ctx), existing.VersionID)
		}
		if !force && compareCanvasPluginVersion(installedVersion, meta.Version) >= 0 {
			return "", false, errs.CanvasPluginConflict
		}
	} else {
		var count int64
		if err := gdb.WithContext(ctx).Model(&model.CanvasPluginInstall{}).
			Where("user_id = ? AND app_id = 0", userID).Count(&count).Error; err != nil {
			return "", false, err
		}
		if count >= canvasPluginMaxPerUser {
			return "", false, errs.CanvasPluginQuotaExceeded
		}
	}

	objectDir := canvasPluginObjectDir(meta.Sha256)
	if _, statErr := os.Stat(objectDir); statErr == nil {
		_ = os.RemoveAll(staging)
	} else {
		_ = os.Remove(filepath.Join(staging, canvasPluginStagingMetaFile))
		if err := os.MkdirAll(canvasPluginObjectsRoot(), 0o755); err != nil {
			return "", false, err
		}
		if err := os.Rename(staging, objectDir); err != nil {
			return "", false, err
		}
	}

	// 智能体包在写安装记录前先物化为 AgentManifest（依赖缺失/与内置或本地智能体冲突即拒绝）。
	var agentID string
	var agentBody []byte
	if meta.Kind == dm.ContentKindAgent {
		agentID, agentBody, err = buildInstalledAgent(gdb.WithContext(ctx), userID, meta, objectDir, force)
		if err != nil {
			return "", false, err
		}
	}

	now := time.Now()
	row := model.CanvasPluginInstall{
		UserID: userID, AppID: 0, PluginKey: key, VersionID: versionID,
		Sha256: meta.Sha256, EntryRel: meta.EntryRel, CreatedAt: now,
		IconURL: strings.TrimSpace(iconURL), NodeName: meta.NodeName,
		ToolNames: strings.Join(meta.ToolNames, ","),
	}
	if meta.Source == canvasPluginSourceUpload {
		row.DisplayName = meta.DisplayName
		row.Description = meta.Description
		row.Author = meta.Author
		row.Version = meta.Version
	}
	updateColumns := []string{
		"version_id", "sha256", "entry_rel", "display_name", "description",
		"author", "version", "node_name", "tool_names", "created_at",
	}
	// 市场重装未传图标时保留旧图标；显式传了才覆盖。
	if row.IconURL != "" {
		updateColumns = append(updateColumns, "icon_url")
	}
	if err := gdb.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}, {Name: "app_id"}, {Name: "plugin_key"}},
		DoUpdates: clause.AssignmentColumns(updateColumns),
	}).Create(&row).Error; err != nil {
		return "", false, err
	}
	if agentBody != nil {
		if err := canvasstore.WriteAgent(userID, agentID, agentBody); err != nil {
			// 智能体投影写失败时回滚安装记录，避免“装了但智能体页看不到”。
			_ = gdb.WithContext(ctx).
				Where("user_id = ? AND app_id = 0 AND plugin_key = ?", userID, key).
				Delete(&model.CanvasPluginInstall{}).Error
			return "", false, err
		}
	}
	// 覆盖安装后旧 Worker 仍持有旧代码，必须让 runner 卸载重建。
	if meta.Kind == dm.ContentKindTool {
		pluginrunner.DisposeAsync(key)
	}
	return key, existing != nil, nil
}

// ResolveCanvasPluginTool 按安装记录解析工具入口（管理端诊断调用 runner 用）。
//
// 只返回已安装记录的 sha256 + entry_rel；调用方再映射成容器内路径，
// 不接受任何来自客户端的文件路径。
func ResolveCanvasPluginTool(ctx context.Context, gdb *gorm.DB, userID uint64, id string) (string, string, error) {
	install, err := findCanvasPluginInstall(gdb.WithContext(ctx), userID, dm.ContentKindTool+":"+id)
	if err != nil {
		return "", "", err
	}
	if install == nil || install.EntryRel == "" {
		return "", "", errs.CanvasPluginNotFound
	}
	return install.Sha256, install.EntryRel, nil
}

// DiscardCanvasPlugin 删除一次 resolve 产生的暂存目录。
func DiscardCanvasPlugin(token string) {
	if !canvasPluginTokenRE.MatchString(strings.TrimSpace(token)) {
		return
	}
	_ = os.RemoveAll(filepath.Join(canvasPluginStagingRoot(), token))
}

// ListCanvasPlugins 返回当前用户已安装插件（第三方）。
// toolExecutionAvailable 是 runner 基质的可替换点（单测注入用）。
var toolExecutionAvailable = pluginrunner.ToolExecutionAvailable

// canvasPluginExecutable 判断某类插件在当前部署是否可执行。
//
// 工具插件依赖 runner；节点/技能/智能体走同源脚本或数据分发，恒可执行。
// 该判据与 host-capabilities 的 `plugins.ToolExecution`（再 ∧ agent 在线）共用同一原始函数。
func canvasPluginExecutable(kind string) bool {
	return kind != dm.ContentKindTool || toolExecutionAvailable()
}

func ListCanvasPlugins(ctx context.Context, gdb *gorm.DB, userID uint64) ([]CanvasPluginCatalogItem, error) {
	appID, err := defaultPluginAppID(gdb.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	type row struct {
		PluginKey   string    `gorm:"column:plugin_key"`
		VersionID   string    `gorm:"column:version_id"`
		Sha256      string    `gorm:"column:sha256"`
		EntryRel    string    `gorm:"column:entry_rel"`
		CreatedAt   time.Time `gorm:"column:created_at"`
		DisplayName string    `gorm:"column:display_name"`
		Description string    `gorm:"column:description"`
		Author      string    `gorm:"column:author"`
		Version     string    `gorm:"column:version"`
		IconURL     string    `gorm:"column:icon_url"`
	}
	var rows []row
	// LEFT JOIN：市场包从内容包/版本联表取元数据；上传包没有版本行，用 installs 自身列兜底。
	err = gdb.WithContext(ctx).Table("canvas_plugin_installs AS i").
		Select(`i.plugin_key, i.version_id, i.sha256, i.entry_rel, i.created_at,
			COALESCE(NULLIF(i.display_name, ''), p.display_name, '') AS display_name,
			COALESCE(NULLIF(i.description, ''), p.description, '') AS description,
			COALESCE(NULLIF(i.author, ''), p.author, '') AS author,
			COALESCE(NULLIF(i.version, ''), v.version, '') AS version,
			COALESCE(i.icon_url, '') AS icon_url`).
		Joins(`LEFT JOIN app_default_content_plugins AS p ON p.app_id = ?
			AND p.kind = split_part(i.plugin_key, ':', 1)
			AND p.slug = split_part(i.plugin_key, ':', 2)`, appID).
		Joins("LEFT JOIN app_default_content_plugin_versions AS v ON v.id = i.version_id AND v.package_id = p.id").
		Where("i.user_id = ? AND i.app_id = 0", userID).
		Order("i.created_at DESC").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]CanvasPluginCatalogItem, 0, len(rows))
	for _, item := range rows {
		kind, id := splitPluginKey(item.PluginKey)
		if kind == "" || id == "" {
			continue
		}
		name := installedCanvasPluginName(item.Sha256, item.EntryRel, id)
		executable := canvasPluginExecutable(kind)
		catalog := CanvasPluginCatalogItem{
			Key: item.PluginKey, Kind: kind, ID: id, Name: name,
			DisplayName: item.DisplayName, Version: item.Version,
			Description: item.Description, Author: item.Author,
			Sha256: item.Sha256, Executable: executable, Icon: item.IconURL,
			InstalledAt: item.CreatedAt.UTC().Format(time.RFC3339),
		}
		if (kind == dm.ContentKindNode || kind == dm.ContentKindTool) && item.EntryRel != "" {
			catalog.EntryURL = fmt.Sprintf("/api/canvas/plugin-packages/%s/%s/entry?v=%s",
				kind, id, shortSHA(item.Sha256))
		}
		out = append(out, catalog)
	}
	return out, nil
}

// CanvasPluginEntry 是入口脚本的只读句柄与元信息。
type CanvasPluginEntry struct {
	Reader  io.ReadCloser
	Size    int64
	ModTime time.Time
}

// OpenCanvasPluginEntry 打开已安装节点/工具入口（只读）。
func OpenCanvasPluginEntry(
	ctx context.Context,
	gdb *gorm.DB,
	userID uint64,
	kind string,
	id string,
) (CanvasPluginEntry, error) {
	if _, ok := canvasPluginKinds[kind]; !ok {
		return CanvasPluginEntry{}, errs.CanvasPluginNotFound
	}
	if kind != dm.ContentKindNode && kind != dm.ContentKindTool {
		return CanvasPluginEntry{}, errs.CanvasPluginNotFound
	}
	install, err := findCanvasPluginInstall(gdb.WithContext(ctx), userID, kind+":"+id)
	if err != nil || install == nil || install.EntryRel == "" {
		return CanvasPluginEntry{}, errs.CanvasPluginNotFound
	}
	dir := canvasPluginObjectDir(install.Sha256)
	full := filepath.Join(dir, filepath.FromSlash(install.EntryRel))
	rel, relErr := filepath.Rel(dir, full)
	if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return CanvasPluginEntry{}, errs.CanvasPluginNotFound
	}
	info, statErr := os.Stat(full)
	if statErr != nil || info.IsDir() {
		return CanvasPluginEntry{}, errs.CanvasPluginNotFound
	}
	file, err := os.Open(full)
	if err != nil {
		return CanvasPluginEntry{}, errs.CanvasPluginNotFound
	}
	return CanvasPluginEntry{Reader: file, Size: info.Size(), ModTime: info.ModTime()}, nil
}

type installedAgentManifest struct {
	ID           string   `json:"id"`
	DisplayName  string   `json:"displayName"`
	Description  string   `json:"description"`
	Version      string   `json:"version,omitempty"`
	Skills       []string `json:"skills"`
	Delegates    []string `json:"delegates"`
	Instructions string   `json:"instructions"`
	Source       string   `json:"source"`
}

type agentFrontmatterDoc struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	Metadata    struct {
		DisplayName string `yaml:"displayName"`
		Version     string `yaml:"version"`
	} `yaml:"metadata"`
	Skills    []string `yaml:"skills"`
	Delegates []string `yaml:"delegates"`
}

func parseAgentPackageFile(raw []byte) (agentFrontmatterDoc, string, error) {
	var meta agentFrontmatterDoc
	text := strings.TrimPrefix(string(raw), "\ufeff")
	if !strings.HasPrefix(text, "---") {
		return meta, "", errors.New("AGENT.md 缺少 YAML frontmatter")
	}
	rest := strings.TrimPrefix(text, "---")
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return meta, "", errors.New("AGENT.md frontmatter 未闭合")
	}
	if err := yaml.Unmarshal([]byte(rest[:end]), &meta); err != nil {
		return meta, "", errors.New("AGENT.md frontmatter 不是有效 YAML")
	}
	return meta, strings.TrimSpace(rest[end+len("\n---"):]), nil
}

// buildInstalledAgent 把 AGENT.md 包物化为用户智能体：skills 校验并保持 slug，instructions 内联。
func buildInstalledAgent(
	gdb *gorm.DB,
	userID uint64,
	meta canvasPluginStagingMeta,
	objectDir string,
	force bool,
) (string, []byte, error) {
	raw, err := os.ReadFile(filepath.Join(objectDir, filepath.FromSlash(meta.EntryRel)))
	if err != nil {
		return "", nil, errs.CanvasPluginPackageInvalid
	}
	front, instructions, err := parseAgentPackageFile(raw)
	if err != nil {
		return "", nil, errs.CanvasPluginPackageInvalid
	}
	id := strings.TrimSpace(front.Name)
	if id == "" {
		id = strings.TrimSpace(meta.Slug)
	}
	if _, err := canvasstore.AgentPath(userID, id); err != nil {
		return "", nil, errs.CanvasPluginPackageInvalid
	}
	// 内置智能体 ID 属于出厂模板：只能由用户手动覆盖/恢复，不接受包安装占用。
	if canvasbuiltin.IsBuiltinAgentID(id) {
		return "", nil, errs.CanvasPluginConflict.WithMessage("智能体 ID 与内置智能体冲突")
	}
	// 同名本地智能体不允许被市场包静默覆盖；force 与安装记录语义一致。
	if existing, readErr := canvasstore.ReadAgent(userID, id); readErr == nil {
		var current struct {
			Source string `json:"source"`
		}
		if json.Unmarshal(existing, &current) == nil && current.Source != "server" && !force {
			return "", nil, errs.CanvasPluginConflict
		}
	}

	installed, installErr := installedSkillScopes(gdb, userID)
	if installErr != nil {
		return "", nil, installErr
	}
	if len(front.Skills) > 64 {
		return "", nil, errs.CanvasPluginPackageInvalid.WithMessage("智能体技能数量超过 64")
	}
	skills := make([]string, 0, len(front.Skills))
	seenSkill := map[string]struct{}{}
	missing := map[string]struct{}{}
	for _, item := range front.Skills {
		slug := strings.TrimSpace(item)
		if slug == "" || !validSlug(slug) {
			return "", nil, errs.CanvasPluginPackageInvalid.WithMessage("智能体技能标识不合法：" + slug)
		}
		if _, dup := seenSkill[slug]; dup {
			return "", nil, errs.CanvasPluginPackageInvalid.WithMessage("智能体技能引用不能重复：" + slug)
		}
		seenSkill[slug] = struct{}{}
		if meta, ok := canvasbuiltin.Skill(slug); ok {
			if strings.TrimSpace(meta.Kind) == "framework" {
				return "", nil, errs.CanvasPluginPackageInvalid.WithMessage("框架技能不能绑定：" + slug)
			}
			if !pluginSkillVisibleForCanvas(true, meta.Kind, meta.Agents) {
				return "", nil, errs.CanvasPluginPackageInvalid.WithMessage("技能当前不可用（未作用于画布）：" + slug)
			}
			skills = append(skills, slug)
			continue
		}
		if scope, ok := installed[slug]; ok {
			if !pluginSkillVisibleForCanvas(scope.enabled, scope.kind, scope.agents) {
				return "", nil, errs.CanvasPluginPackageInvalid.WithMessage("技能当前不可用（已停用或未作用于画布）：" + slug)
			}
			skills = append(skills, slug)
			continue
		}
		missing[slug] = struct{}{}
	}
	if len(missing) > 0 {
		names := make([]string, 0, len(missing))
		for slug := range missing {
			names = append(names, slug)
		}
		sort.Strings(names)
		return "", nil, errs.CanvasPluginDependencyMissing.WithMessage("智能体依赖技能未安装：" + strings.Join(names, "、"))
	}

	knownAgents := map[string]struct{}{}
	if builtin, err := canvasbuiltin.Agents(); err == nil {
		for _, item := range builtin {
			var probe struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(item, &probe) == nil && strings.TrimSpace(probe.ID) != "" {
				knownAgents[strings.TrimSpace(probe.ID)] = struct{}{}
			}
		}
	}
	if rows, err := canvasstore.ListAgents(userID); err == nil {
		for _, item := range rows {
			var probe struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(item, &probe) == nil && strings.TrimSpace(probe.ID) != "" {
				knownAgents[strings.TrimSpace(probe.ID)] = struct{}{}
			}
		}
	}
	delegates := make([]string, 0, len(front.Delegates))
	seenDelegate := map[string]struct{}{}
	for _, item := range front.Delegates {
		target := strings.TrimSpace(item)
		if target == "" {
			continue
		}
		if len(delegates) >= 32 {
			return "", nil, errs.CanvasPluginPackageInvalid.WithMessage("智能体可委派数量超过 32")
		}
		if target == id {
			return "", nil, errs.CanvasPluginPackageInvalid.WithMessage("智能体不能委派给自己")
		}
		if _, dup := seenDelegate[target]; dup {
			return "", nil, errs.CanvasPluginPackageInvalid.WithMessage("可委派智能体不能重复：" + target)
		}
		if _, exists := knownAgents[target]; !exists {
			return "", nil, errs.CanvasPluginPackageInvalid.WithMessage("可委派智能体不存在：" + target)
		}
		seenDelegate[target] = struct{}{}
		delegates = append(delegates, target)
	}

	displayName := strings.TrimSpace(front.Metadata.DisplayName)
	if displayName == "" {
		displayName = id
	}
	if len([]rune(displayName)) > 80 {
		return "", nil, errs.CanvasPluginPackageInvalid.WithMessage("智能体名称超过 80 字")
	}
	description := strings.TrimSpace(front.Description)
	if description == "" {
		return "", nil, errs.CanvasPluginPackageInvalid.WithMessage("智能体描述不能为空")
	}
	if len([]rune(description)) > 500 {
		return "", nil, errs.CanvasPluginPackageInvalid.WithMessage("智能体描述超过 500 字")
	}
	if instructions == "" {
		return "", nil, errs.CanvasPluginPackageInvalid.WithMessage("智能体职责指令不能为空")
	}
	if len([]rune(instructions)) > 40000 {
		return "", nil, errs.CanvasPluginPackageInvalid.WithMessage("智能体职责指令超过 40000 字")
	}
	version := strings.TrimSpace(front.Metadata.Version)
	if version == "" {
		version = strings.TrimSpace(meta.Version)
	}
	if version == "" {
		return "", nil, errs.CanvasPluginPackageInvalid.WithMessage("智能体缺少 metadata.version")
	}
	if len([]rune(version)) > 32 {
		return "", nil, errs.CanvasPluginPackageInvalid.WithMessage("智能体版本超过 32 字")
	}
	manifest := installedAgentManifest{
		ID: id, DisplayName: displayName, Description: description, Version: version,
		Skills: skills, Delegates: delegates, Instructions: instructions, Source: "server",
	}
	body, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", nil, err
	}
	return id, body, nil
}

type installedSkillScope struct {
	enabled bool
	kind    string
	agents  []string
}

// installedSkillScopes 读取已安装市场技能的真实 frontmatter 作用域（agents/kind）与启停状态。
func installedSkillScopes(gdb *gorm.DB, userID uint64) (map[string]installedSkillScope, error) {
	var rows []struct {
		PluginKey string `gorm:"column:plugin_key"`
		Sha256    string `gorm:"column:sha256"`
		EntryRel  string `gorm:"column:entry_rel"`
	}
	if err := gdb.Model(&model.CanvasPluginInstall{}).
		Select("plugin_key, sha256, entry_rel").
		Where("user_id = ? AND app_id = 0 AND plugin_key LIKE 'skill:%'", userID).
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	states := map[string]bool{}
	var stateRows []struct {
		ItemKey string `gorm:"column:item_key"`
		Value   []byte `gorm:"column:value"`
	}
	_ = gdb.Table("user_data").
		Select("item_key, value").
		Where("user_id = ? AND app_id = 0 AND namespace = 'plugin.state'", userID).
		Scan(&stateRows).Error
	for _, state := range stateRows {
		var value struct {
			Enabled *bool `json:"enabled"`
		}
		if json.Unmarshal(state.Value, &value) == nil && value.Enabled != nil {
			states[state.ItemKey] = *value.Enabled
		}
	}
	out := make(map[string]installedSkillScope, len(rows))
	for _, row := range rows {
		_, slug, ok := strings.Cut(row.PluginKey, ":")
		if !ok || slug == "" {
			continue
		}
		enabled := true
		if value, exists := states["skill:"+slug]; exists {
			enabled = value
		}
		rootRel := path.Dir(filepath.ToSlash(row.EntryRel))
		if rootRel == "." || rootRel == "/" {
			rootRel = ""
		}
		raw, readErr := os.ReadFile(filepath.Join(canvasPluginObjectDir(row.Sha256), filepath.FromSlash(rootRel), "SKILL.md"))
		if readErr != nil {
			out[slug] = installedSkillScope{enabled: enabled}
			continue
		}
		var meta struct {
			Metadata struct {
				Agents []string `yaml:"agents"`
				Kind   string   `yaml:"kind"`
			} `yaml:"metadata"`
			Agents []string `yaml:"agents"`
			Kind   string   `yaml:"kind"`
		}
		text := strings.TrimPrefix(string(raw), "\ufeff")
		if strings.HasPrefix(text, "---") {
			rest := strings.TrimPrefix(text, "---")
			if end := strings.Index(rest, "\n---"); end >= 0 {
				_ = yaml.Unmarshal([]byte(rest[:end]), &meta)
			}
		}
		agents := meta.Metadata.Agents
		if len(agents) == 0 {
			agents = meta.Agents
		}
		kind := strings.TrimSpace(meta.Metadata.Kind)
		if kind == "" {
			kind = strings.TrimSpace(meta.Kind)
		}
		out[slug] = installedSkillScope{enabled: enabled, kind: kind, agents: agents}
	}
	return out, nil
}

// pluginSkillVisibleForCanvas 与桌面/画布运行时同一判据：启用、非框架且 agents 为空或包含 canvas。
func pluginSkillVisibleForCanvas(enabled bool, kind string, agents []string) bool {
	if !enabled {
		return false
	}
	if strings.TrimSpace(kind) == "framework" {
		return false
	}
	if len(agents) == 0 {
		return true
	}
	for _, agent := range agents {
		if strings.TrimSpace(agent) == "canvas" {
			return true
		}
	}
	return false
}

// canvasAgentsReferencingSkill 返回引用某服务端技能的智能体 id 列表。
func canvasAgentsReferencingSkill(userID uint64, slug string) ([]string, error) {
	agents, err := canvasstore.ListAgents(userID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, raw := range agents {
		var agent installedAgentManifest
		if json.Unmarshal(raw, &agent) != nil {
			continue
		}
		for _, item := range agent.Skills {
			if item == slug {
				out = append(out, agent.ID)
				break
			}
		}
	}
	return out, nil
}

// canvasAgentsReferencingAgent 返回委派目标包含 id 的其他智能体名称（排除自身）。
func canvasAgentsReferencingAgent(userID uint64, id string) ([]string, error) {
	agents, err := canvasstore.ListAgents(userID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, raw := range agents {
		var agent installedAgentManifest
		if json.Unmarshal(raw, &agent) != nil || strings.TrimSpace(agent.ID) == id {
			continue
		}
		for _, target := range agent.Delegates {
			if strings.TrimSpace(target) != id {
				continue
			}
			name := strings.TrimSpace(agent.DisplayName)
			if name == "" {
				name = strings.TrimSpace(agent.ID)
			}
			out = append(out, name)
			break
		}
	}
	sort.Strings(out)
	return out, nil
}

// RemoveCanvasPlugin 删除安装记录；智能体投影与技能引用一并校验。
func RemoveCanvasPlugin(ctx context.Context, gdb *gorm.DB, userID uint64, kind, id string) (bool, error) {
	if _, ok := canvasPluginKinds[kind]; !ok {
		return false, errs.CanvasPluginNotFound
	}
	if kind == dm.ContentKindSkill {
		agents, err := canvasAgentsReferencingSkill(userID, id)
		if err != nil {
			return false, err
		}
		if len(agents) > 0 {
			return false, errs.CanvasPluginReferenced.WithMessage("技能仍被智能体引用：" + strings.Join(agents, "、"))
		}
	}
	if kind == dm.ContentKindAgent {
		if referrers, err := canvasAgentsReferencingAgent(userID, id); err != nil {
			return false, err
		} else if len(referrers) > 0 {
			return false, errs.CanvasPluginReferenced.WithMessage("智能体仍被委派引用：" + strings.Join(referrers, "、"))
		}
		if raw, readErr := canvasstore.ReadAgent(userID, id); readErr == nil {
			var current struct {
				Source string `json:"source"`
			}
			if json.Unmarshal(raw, &current) == nil && current.Source == "server" {
				_ = canvasstore.RemoveAgent(userID, id)
			}
		}
	}
	res := gdb.WithContext(ctx).
		Where("user_id = ? AND app_id = 0 AND plugin_key = ?", userID, kind+":"+id).
		Delete(&model.CanvasPluginInstall{})
	if res.Error != nil {
		return false, res.Error
	}
	if kind == dm.ContentKindTool {
		pluginrunner.DisposeAsync(kind + ":" + id)
	}
	return res.RowsAffected > 0, nil
}

// GCCanvasPlugins 清理过期暂存与无引用的对象目录（worker 每日调用）。
func GCCanvasPlugins(gdb *gorm.DB) error {
	cleanupCanvasPluginStaging()
	root := canvasPluginObjectsRoot()
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || len(entry.Name()) != 64 {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil || time.Since(info.ModTime()) < canvasPluginObjectTTL {
			continue
		}
		var count int64
		if err := gdb.Model(&model.CanvasPluginInstall{}).Where("sha256 = ?", entry.Name()).Count(&count).Error; err != nil {
			return err
		}
		if count == 0 {
			_ = os.RemoveAll(filepath.Join(root, entry.Name()))
		}
	}
	return nil
}

/* ------------------------------------------------------------------ 内部 */

var errPackageTooLarge = errors.New("canvas plugin: package too large")

func newCanvasPluginToken() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func findCanvasPluginInstall(gdb *gorm.DB, userID uint64, key string) (*model.CanvasPluginInstall, error) {
	var row model.CanvasPluginInstall
	err := gdb.Where("user_id = ? AND app_id = 0 AND plugin_key = ?", userID, key).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func versionTextOf(gdb *gorm.DB, versionID string) string {
	var version dm.ContentPluginVersion
	if err := gdb.Where("id = ?", versionID).First(&version).Error; err != nil {
		return ""
	}
	return version.Version
}

func splitPluginKey(key string) (string, string) {
	index := strings.IndexByte(key, ':')
	if index <= 0 || index == len(key)-1 {
		return "", ""
	}
	return key[:index], key[index+1:]
}

func shortSHA(sha string) string {
	if len(sha) <= 8 {
		return sha
	}
	return sha[:8]
}

func compareCanvasPluginVersion(left, right string) int {
	parse := func(value string) [3]int {
		var out [3]int
		parts := strings.Split(strings.TrimSpace(value), ".")
		for index := 0; index < 3 && index < len(parts); index++ {
			number, _ := strconv.Atoi(parts[index])
			out[index] = number
		}
		return out
	}
	a, b := parse(left), parse(right)
	for index := 0; index < 3; index++ {
		if a[index] != b[index] {
			if a[index] > b[index] {
				return 1
			}
			return -1
		}
	}
	return 0
}

// canvasPluginInspect 是一次清单解析的全部结果（单点解析，供 resolve 写 staging meta）。
type canvasPluginInspect struct {
	EntryRel     string
	Name         string
	Partial      []string
	NodeName     string
	ToolNames    []string
	Dependencies []CanvasPluginDependency
}

// canvasPluginNodeNameRE 与共享契约 `NODE_NAME_RE` 完全一致。
var canvasPluginNodeNameRE = regexp.MustCompile(`^[a-z][a-zA-Z0-9]{0,63}$`)

// canvasPluginToolNameRE 只允许安全标识（宿主统一加 `plugin_<id>_` 前缀）。
var canvasPluginToolNameRE = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// inspectCanvasPluginEntry 读取包内清单并做校验（入口、节点名、工具名、智能体依赖）。
//
// 这里是节点名/工具名/智能体依赖的唯一解析点：DetectPackage 只负责身份，
// 不再重复解析 contributes，避免同一清单两份规则。
func inspectCanvasPluginEntry(body []byte, detected PackageDetected) (canvasPluginInspect, error) {
	out := canvasPluginInspect{Partial: []string{}}
	reader, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return out, err
	}
	entries := make(map[string]*zip.File, len(reader.File))
	for _, file := range reader.File {
		entryName, ok := cleanZipEntryName(file.Name)
		if !ok {
			return out, fmt.Errorf("unsafe entry %q", file.Name)
		}
		if entryName == "" || file.FileInfo().IsDir() {
			continue
		}
		entries[entryName] = file
	}
	root := commonRoot(entries)
	if detected.Kind == dm.ContentKindSkill {
		if entries[root+"SKILL.md"] == nil {
			return out, errors.New("SKILL.md missing")
		}
		out.EntryRel = root + "SKILL.md"
		out.Name = detected.Slug
		return out, nil
	}
	if detected.Kind == dm.ContentKindAgent {
		file := entries[root+"AGENT.md"]
		if file == nil {
			return out, errors.New("AGENT.md missing")
		}
		out.EntryRel = root + "AGENT.md"
		out.Name = detected.DisplayName
		raw, readErr := readManifest(file)
		if readErr != nil {
			return out, readErr
		}
		deps, depErr := agentPackageDependencies(raw)
		if depErr != nil {
			return out, depErr
		}
		out.Dependencies = deps
		return out, nil
	}
	manifestFile := entries[root+"plugin.json"]
	if manifestFile == nil {
		return out, errors.New("plugin.json missing")
	}
	raw, err := readManifest(manifestFile)
	if err != nil {
		return out, err
	}
	var manifest struct {
		Compatibility struct {
			Partial []string `json:"partial"`
		} `json:"compatibility"`
		Contributes struct {
			Node *struct {
				Name  string `json:"name"`
				Entry string `json:"entry"`
			} `json:"node"`
			Tool *struct {
				Entry string   `json:"entry"`
				Names []string `json:"names"`
			} `json:"tool"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return out, err
	}
	for _, item := range manifest.Compatibility.Partial {
		if value := strings.TrimSpace(item); value != "" {
			out.Partial = append(out.Partial, value)
		}
	}
	entry := ""
	if detected.Kind == dm.ContentKindNode && manifest.Contributes.Node != nil {
		entry = strings.TrimSpace(manifest.Contributes.Node.Entry)
		out.NodeName = strings.TrimSpace(manifest.Contributes.Node.Name)
		if !canvasPluginNodeNameRE.MatchString(out.NodeName) {
			return out, errors.New("contributes.node.name invalid")
		}
		out.Name = out.NodeName
	}
	if detected.Kind == dm.ContentKindTool && manifest.Contributes.Tool != nil {
		entry = strings.TrimSpace(manifest.Contributes.Tool.Entry)
		for _, name := range manifest.Contributes.Tool.Names {
			value := strings.TrimSpace(name)
			if value == "" {
				continue
			}
			if !canvasPluginToolNameRE.MatchString(value) {
				return out, errors.New("contributes.tool.names invalid")
			}
			out.ToolNames = append(out.ToolNames, value)
		}
		if len(out.ToolNames) > 0 {
			out.Name = out.ToolNames[0]
		}
	}
	if !canvasPluginEntryRE.MatchString(entry) {
		return out, errors.New("entry invalid")
	}
	entryFile := entries[root+entry]
	if entryFile == nil {
		return out, errors.New("entry missing")
	}
	if detected.Kind == dm.ContentKindNode {
		if source, readErr := readManifest(entryFile); readErr == nil {
			if bytes.Contains(source, []byte(".ai.runAgentLoop")) {
				out.Partial = append(out.Partial, "依赖 Toonflow 智能体运行时，部分能力不可用")
			}
		}
	}
	out.EntryRel = root + entry
	return out, nil
}

// agentPackageDependencies 解析 AGENT.md 声明的技能依赖（去重，上限 20）。
func agentPackageDependencies(raw []byte) ([]CanvasPluginDependency, error) {
	front, _, err := parseAgentPackageFile(raw)
	if err != nil {
		return nil, err
	}
	seen := map[string]struct{}{}
	out := make([]CanvasPluginDependency, 0, len(front.Skills))
	for _, item := range front.Skills {
		slug := strings.TrimSpace(item)
		if slug == "" {
			continue
		}
		if !validSlug(slug) {
			return nil, errors.New("agent skill slug invalid")
		}
		kind := "user"
		if _, ok := canvasbuiltin.Skill(slug); ok {
			kind = "builtin"
		}
		key := kind + ":" + slug
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, CanvasPluginDependency{Slug: slug, Kind: kind})
	}
	if len(out) > 20 {
		return nil, errors.New("agent dependencies exceed 20")
	}
	return out, nil
}

// extractCanvasPluginPackage 安全解压：拒绝穿越/符号链接，限制条目与解压总量。
func extractCanvasPluginPackage(body []byte, target string) error {
	reader, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return err
	}
	if len(reader.File) > canvasPluginMaxEntries {
		return errors.New("too many entries")
	}
	var total uint64
	for _, file := range reader.File {
		name, ok := cleanZipEntryName(file.Name)
		if !ok {
			return fmt.Errorf("unsafe entry %q", file.Name)
		}
		if name == "" {
			continue
		}
		if file.Mode()&fs.ModeSymlink != 0 {
			return errors.New("symlink entry")
		}
		total += file.UncompressedSize64
		if total > canvasPluginMaxExtracted {
			return errPackageTooLarge
		}
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return err
	}
	for _, file := range reader.File {
		name, ok := cleanZipEntryName(file.Name)
		if !ok || name == "" {
			continue
		}
		dest := filepath.Join(target, filepath.FromSlash(name))
		rel, relErr := filepath.Rel(target, dest)
		if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return errors.New("entry escapes package")
		}
		if file.FileInfo().IsDir() {
			if err := os.MkdirAll(dest, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		source, err := file.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			source.Close()
			return err
		}
		_, copyErr := io.Copy(out, io.LimitReader(source, int64(file.UncompressedSize64)+1))
		source.Close()
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func writeCanvasPluginStagingMeta(staging string, meta canvasPluginStagingMeta) error {
	body, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(staging, canvasPluginStagingMetaFile), body, 0o644)
}

func readCanvasPluginStagingMeta(staging string) (canvasPluginStagingMeta, error) {
	var meta canvasPluginStagingMeta
	body, err := os.ReadFile(filepath.Join(staging, canvasPluginStagingMetaFile))
	if err != nil {
		return meta, err
	}
	if err := json.Unmarshal(body, &meta); err != nil {
		return meta, err
	}
	return meta, nil
}

func cleanupCanvasPluginStaging() {
	root := canvasPluginStagingRoot()
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr == nil && time.Since(info.ModTime()) > canvasPluginStagingTTL {
			_ = os.RemoveAll(filepath.Join(root, entry.Name()))
		}
	}
}

// validateCanvasPluginConflicts 校验节点名/工具名占用（与桌面安装器同一组硬规则）。
//
// 服务端是 Web 安装的唯一写入点：这里不拦，用户会装出两个 `remote-<name>`，
// 画布取哪个取决于注册顺序，属于不可解释故障。
func validateCanvasPluginConflicts(
	gdb *gorm.DB,
	userID uint64,
	kind, key, slug, nodeName string,
	toolNames []string,
) error {
	switch kind {
	case dm.ContentKindNode:
		name := strings.TrimSpace(nodeName)
		if !canvasPluginNodeNameRE.MatchString(name) {
			return errs.CanvasPluginPackageInvalid.WithMessage("节点清单缺少合法的 contributes.node.name")
		}
		if canvasbuiltin.IsBuiltinNodeName(name) {
			return errs.CanvasPluginConflict.WithMessage("节点名与内置节点冲突：" + name)
		}
		if canvasbuiltin.IsBuiltinNodePluginID(slug) {
			return errs.CanvasPluginConflict.WithMessage("插件 id 与内置节点冲突：" + slug)
		}
	case dm.ContentKindTool:
		if _, clash := canvasbuiltin.BuiltinToolPluginIDs()[slug]; clash {
			return errs.CanvasPluginConflict.WithMessage("插件 id 与内置工具冲突：" + slug)
		}
		if len(toolNames) == 0 {
			return errs.CanvasPluginPackageInvalid.WithMessage("工具清单缺少 contributes.tool.names")
		}
	}
	var rows []struct {
		PluginKey string `gorm:"column:plugin_key"`
		NodeName  string `gorm:"column:node_name"`
		ToolNames string `gorm:"column:tool_names"`
	}
	if err := gdb.Table("canvas_plugin_installs").
		Select("plugin_key, node_name, tool_names").
		Where("user_id = ? AND app_id = 0 AND plugin_key LIKE ? AND plugin_key <> ?",
			userID, kind+":%", key).
		Scan(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		if kind == dm.ContentKindNode && strings.TrimSpace(row.NodeName) == strings.TrimSpace(nodeName) {
			_, owner := splitPluginKey(row.PluginKey)
			return errs.CanvasPluginConflict.WithMessage("节点名已被插件 " + owner + " 占用")
		}
		if kind != dm.ContentKindTool || row.ToolNames == "" {
			continue
		}
		owned := strings.Split(row.ToolNames, ",")
		for _, name := range toolNames {
			for _, existing := range owned {
				if strings.TrimSpace(existing) == strings.TrimSpace(name) {
					_, owner := splitPluginKey(row.PluginKey)
					return errs.CanvasPluginConflict.WithMessage("工具名 " + name + " 已被插件 " + owner + " 占用")
				}
			}
		}
	}
	return nil
}

// installedCanvasPluginName 从对象目录的 plugin.json 读取节点名/工具名。
func installedCanvasPluginName(sha, entryRel, fallback string) string {
	if entryRel == "" {
		return fallback
	}
	raw, err := os.ReadFile(filepath.Join(canvasPluginObjectDir(sha), "plugin.json"))
	if err != nil {
		// 兼容包内有一层根目录：入口路径的第一段就是根。
		root := strings.SplitN(entryRel, "/", 2)[0]
		if root != "" && root != filepath.Base(entryRel) {
			raw, err = os.ReadFile(filepath.Join(canvasPluginObjectDir(sha), root, "plugin.json"))
		}
		if err != nil {
			return fallback
		}
	}
	var manifest struct {
		Contributes struct {
			Node *struct {
				Name string `json:"name"`
			} `json:"node"`
			Tool *struct {
				Names []string `json:"names"`
			} `json:"tool"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return fallback
	}
	if manifest.Contributes.Node != nil && strings.TrimSpace(manifest.Contributes.Node.Name) != "" {
		return strings.TrimSpace(manifest.Contributes.Node.Name)
	}
	if manifest.Contributes.Tool != nil && len(manifest.Contributes.Tool.Names) > 0 {
		return manifest.Contributes.Tool.Names[0]
	}
	return fallback
}
