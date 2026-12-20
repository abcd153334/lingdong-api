package canvasapi

import (
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/canvasbuiltin"
	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/pluginstore"
	"lingdong-api/internal/pkg/response"
)

// 技能包只读取这些上限；与安装器的 20MB/5000 条目不是同一口径。
const (
	skillFileMaxBytes = 256 << 10
	skillFilesMax     = 2000
)

type installedSkillRow struct {
	PluginKey   string    `gorm:"column:plugin_key"`
	Sha256      string    `gorm:"column:sha256"`
	EntryRel    string    `gorm:"column:entry_rel"`
	CreatedAt   time.Time `gorm:"column:created_at"`
	DisplayName string    `gorm:"column:display_name"`
	Description string    `gorm:"column:description"`
	Author      string    `gorm:"column:author"`
	Version     string    `gorm:"column:version"`
}

// listSkills GET /api/canvas/skills —— 内置技能 + 当前用户市场安装的技能。
//
// 服务端内置资源由 `internal/canvasbuiltin` 提供（与桌面同一份生成物）；
// 市场安装项来自 `canvas_plugin_installs`。两者顺序：内置在前，已装在后。
func listSkills(c *gin.Context) {
	userID := c.GetUint64("user_id")
	out := make([]gin.H, 0, 8)
	builtin, builtinErr := canvasbuiltin.Skills()
	if builtinErr == nil {
		for _, item := range builtin {
			out = append(out, gin.H{
				"slug": item.Slug, "displayName": item.DisplayName, "description": item.Description,
				"version": item.Version, "source": "builtin", "agents": item.Agents,
				"category": item.Category, "tags": item.Tags,
				"installedAt": "", "sha256": "",
			})
		}
	}
	rows, err := loadInstalledSkills(db.DB, userID)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	for _, row := range rows {
		slug := strings.TrimPrefix(row.PluginKey, "skill:")
		out = append(out, gin.H{
			"slug": slug, "displayName": row.DisplayName, "description": row.Description,
			"author": row.Author, "version": row.Version, "sha256": row.Sha256,
			"source": "market", "installedAt": row.CreatedAt.UTC().Format(time.RFC3339),
		})
	}
	response.OK(c, out)
}

// listSkillFiles GET /api/canvas/skills/:slug/files —— 技能包文件树。
func listSkillFiles(c *gin.Context) {
	userID := c.GetUint64("user_id")
	slug := strings.TrimSpace(c.Param("slug"))
	if files, ok := canvasbuiltin.ListSkillFiles(slug); ok {
		out := make([]gin.H, 0, len(files))
		for _, file := range files {
			out = append(out, gin.H{"path": file.Path, "size": file.Size, "kind": file.Kind})
		}
		response.OK(c, out)
		return
	}
	root, ok := installedSkillRoot(userID, slug)
	if !ok {
		response.FailDef(c, errs.CanvasPluginNotFound)
		return
	}
	out := make([]gin.H, 0, 16)
	_ = filepath.WalkDir(root, func(full string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if full == root {
			return nil
		}
		rel, relErr := filepath.Rel(root, full)
		if relErr != nil {
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return nil
		}
		kind := "file"
		if info.Mode()&os.ModeSymlink != 0 {
			kind = "symlink"
		}
		out = append(out, gin.H{
			"path": filepath.ToSlash(rel), "size": info.Size(), "kind": kind,
		})
		if len(out) >= skillFilesMax {
			return filepath.SkipAll
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool {
		return out[i]["path"].(string) < out[j]["path"].(string)
	})
	response.OK(c, out)
}

// readSkillFile GET /api/canvas/skills/:slug/file?path=SKILL.md —— 读取技能文本文件。
func readSkillFile(c *gin.Context) {
	userID := c.GetUint64("user_id")
	slug := strings.TrimSpace(c.Param("slug"))
	clean, err := normalizeRel(c.Query("path"))
	if err != nil || clean == "" {
		response.FailDef(c, errs.CanvasPathInvalid)
		return
	}
	text, readErr := readSkillText(userID, slug, clean)
	switch readErr {
	case nil:
		response.OK(c, text)
	case errSkillPathInvalid:
		response.FailDef(c, errs.CanvasPathInvalid)
	case errSkillTooLarge:
		response.FailDef(c, errs.CanvasFileTooLarge)
	default:
		response.FailDef(c, errs.CanvasPluginNotFound)
	}
}

// 技能读取的失败原因（调用方各自映射成端点语义）。
var (
	errSkillNotFound    = errors.New("canvas: skill not found")
	errSkillTooLarge    = errors.New("canvas: skill too large")
	errSkillPathInvalid = errors.New("canvas: skill path invalid")
)

// readSkillText 读取技能包内的文本文件（内置优先，其次市场安装）。
//
// 画布技能端点与白模预演端点共用这一份：路径校验、大小上限与回退顺序只有一处真相。
func readSkillText(userID uint64, slug, clean string) (string, error) {
	if body, ok := canvasbuiltin.ReadSkillFile(slug, clean); ok {
		if len(body) > skillFileMaxBytes {
			return "", errSkillTooLarge
		}
		return string(body), nil
	}
	root, ok := installedSkillRoot(userID, slug)
	if !ok {
		return "", errSkillNotFound
	}
	full := filepath.Join(root, filepath.FromSlash(clean))
	rel, relErr := filepath.Rel(root, full)
	if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errSkillPathInvalid
	}
	info, statErr := os.Stat(full)
	if statErr != nil || info.IsDir() {
		return "", errSkillNotFound
	}
	if info.Size() > skillFileMaxBytes {
		return "", errSkillTooLarge
	}
	body, readErr := os.ReadFile(full)
	if readErr != nil {
		return "", errSkillNotFound
	}
	return string(body), nil
}

// installedSkillMeta 是市场技能 SKILL.md frontmatter 中与作用域/检索相关的字段。
type installedSkillMeta struct {
	Agents   []string
	Kind     string
	Category string
	Tags     []string
}

// readInstalledSkillMeta 读取市场安装包 SKILL.md 的真实 frontmatter；读不到返回空（按缺省全可见）。
func readInstalledSkillMeta(row installedSkillRow) installedSkillMeta {
	if strings.TrimSpace(row.Sha256) == "" {
		return installedSkillMeta{}
	}
	rootRel := path.Dir(filepath.ToSlash(row.EntryRel))
	if rootRel == "." || rootRel == "/" {
		rootRel = ""
	}
	full := filepath.Join(pluginstore.ObjectDir(row.Sha256), filepath.FromSlash(rootRel), "SKILL.md")
	raw, err := os.ReadFile(full)
	if err != nil {
		return installedSkillMeta{}
	}
	return parseSkillFrontmatter(string(raw))
}

func parseSkillFrontmatter(text string) installedSkillMeta {
	var meta installedSkillMeta
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return meta
	}
	rest := normalized[len("---\n"):]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return meta
	}
	top := map[string]any{}
	nested := map[string]any{}
	section := ""
	for _, line := range strings.Split(rest[:end], "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indented := line[0] == ' ' || line[0] == '\t'
		if !indented {
			section = ""
			key, value, ok := splitYAMLKey(trimmed)
			if !ok {
				continue
			}
			if key == "metadata" {
				if value != "" {
					parseFlowMap(value, nested)
				} else {
					section = "metadata"
				}
				continue
			}
			if value == "" {
				if key == "tags" || key == "agents" {
					top[key] = []any{}
					section = "list:" + key
				}
				continue
			}
			top[key] = parseYAMLValue(value)
			continue
		}
		if strings.HasPrefix(trimmed, "- ") {
			item := strings.Trim(strings.TrimSpace(strings.TrimPrefix(trimmed, "- ")), `"'`)
			if strings.HasPrefix(section, "list:") {
				key := strings.TrimPrefix(section, "list:")
				list, _ := top[key].([]any)
				top[key] = append(list, item)
			} else if strings.HasPrefix(section, "mdlist:") {
				key := strings.TrimPrefix(section, "mdlist:")
				list, _ := nested[key].([]any)
				nested[key] = append(list, item)
			}
			continue
		}
		if section == "metadata" || strings.HasPrefix(section, "mdlist:") {
			key, value, ok := splitYAMLKey(trimmed)
			if !ok {
				continue
			}
			if value == "" {
				if key == "tags" || key == "agents" {
					nested[key] = []any{}
					section = "mdlist:" + key
				}
				continue
			}
			nested[key] = parseYAMLValue(value)
			section = "metadata"
		}
	}
	meta.Agents = firstStringList(nested["agents"], top["agents"])
	meta.Kind = firstStringValue(nested["kind"], top["kind"])
	meta.Category = firstStringValue(nested["category"], top["category"])
	meta.Tags = firstStringList(nested["tags"], top["tags"])
	return meta
}

func splitYAMLKey(line string) (string, string, bool) {
	index := strings.Index(line, ":")
	if index <= 0 {
		return "", "", false
	}
	return strings.TrimSpace(line[:index]), strings.TrimSpace(line[index+1:]), true
}

func parseYAMLValue(value string) any {
	text := strings.TrimSpace(value)
	if strings.HasPrefix(text, "{") && strings.HasSuffix(text, "}") {
		return text
	}
	if strings.HasPrefix(text, "[") && strings.HasSuffix(text, "]") {
		inner := strings.TrimSpace(text[1 : len(text)-1])
		if inner == "" {
			return []any{}
		}
		parts := splitFlowItems(inner)
		out := make([]any, 0, len(parts))
		for _, part := range parts {
			out = append(out, unquoteYAML(part))
		}
		return out
	}
	return unquoteYAML(text)
}

func parseFlowMap(value string, dst map[string]any) {
	text := strings.TrimSpace(value)
	if !strings.HasPrefix(text, "{") || !strings.HasSuffix(text, "}") {
		return
	}
	for _, part := range splitFlowItems(text[1 : len(text)-1]) {
		key, val, ok := splitYAMLKey(part)
		if !ok || key == "" {
			continue
		}
		dst[key] = parseYAMLValue(val)
	}
}

func splitFlowItems(inner string) []string {
	out := []string{}
	var builder strings.Builder
	quote := byte(0)
	for index := 0; index < len(inner); index++ {
		ch := inner[index]
		if quote != 0 {
			builder.WriteByte(ch)
			if ch == '\\' && quote == '"' && index+1 < len(inner) {
				index++
				builder.WriteByte(inner[index])
				continue
			}
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			quote = ch
			builder.WriteByte(ch)
			continue
		}
		if ch == ',' {
			out = append(out, builder.String())
			builder.Reset()
			continue
		}
		builder.WriteByte(ch)
	}
	if strings.TrimSpace(builder.String()) != "" {
		out = append(out, builder.String())
	}
	return out
}

func unquoteYAML(text string) string {
	trimmed := strings.TrimSpace(text)
	if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
		var decoded string
		if json.Unmarshal([]byte(trimmed), &decoded) == nil {
			return decoded
		}
		return trimmed[1 : len(trimmed)-1]
	}
	if len(trimmed) >= 2 && trimmed[0] == '\'' && trimmed[len(trimmed)-1] == '\'' {
		return strings.ReplaceAll(trimmed[1:len(trimmed)-1], "''", "'")
	}
	return trimmed
}

func firstStringValue(values ...any) string {
	for _, value := range values {
		if text, ok := value.(string); ok && strings.TrimSpace(text) != "" {
			return strings.TrimSpace(text)
		}
	}
	return ""
}

func firstStringList(values ...any) []string {
	for _, value := range values {
		list, ok := value.([]any)
		if !ok || len(list) == 0 {
			continue
		}
		out := make([]string, 0, len(list))
		for _, item := range list {
			if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
				out = append(out, strings.TrimSpace(text))
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

func loadInstalledSkills(gdb *gorm.DB, userID uint64) ([]installedSkillRow, error) {
	var rows []installedSkillRow
	err := gdb.Table("canvas_plugin_installs AS i").
		Select(`i.plugin_key, i.sha256, i.entry_rel, i.created_at,
			COALESCE(i.display_name, p.display_name) AS display_name,
			COALESCE(i.description, p.description) AS description,
			COALESCE(i.author, p.author) AS author,
			COALESCE(i.version, v.version) AS version`).
		Joins(`LEFT JOIN app_default_content_plugins AS p
			ON p.app_id = (SELECT id FROM apps WHERE slug = 'default' LIMIT 1)
			AND p.kind = 'skill'
			AND p.slug = split_part(i.plugin_key, ':', 2)`).
		Joins("LEFT JOIN app_default_content_plugin_versions AS v ON v.id = i.version_id AND v.package_id = p.id").
		Where("i.user_id = ? AND i.app_id = 0 AND i.plugin_key LIKE 'skill:%'", userID).
		Order("i.created_at DESC").
		Scan(&rows).Error
	return rows, err
}

// installedSkillRoot 返回市场安装技能的根目录（entry_rel 的父目录）。
func installedSkillRoot(userID uint64, slug string) (string, bool) {
	var row struct {
		Sha256   string `gorm:"column:sha256"`
		EntryRel string `gorm:"column:entry_rel"`
	}
	err := db.DB.Table("canvas_plugin_installs").
		Select("sha256, entry_rel").
		Where("user_id = ? AND app_id = 0 AND plugin_key = ?", userID, "skill:"+slug).
		Scan(&row).Error
	if err != nil || row.Sha256 == "" || row.EntryRel == "" {
		return "", false
	}
	rootRel := path.Dir(filepath.ToSlash(row.EntryRel))
	if rootRel == "." || rootRel == "/" {
		rootRel = ""
	}
	return filepath.Join(pluginstore.ObjectDir(row.Sha256), filepath.FromSlash(rootRel)), true
}
