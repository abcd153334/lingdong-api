package service

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"strings"

	"lingdong-api/internal/canvasbuiltin"
)

// ErrPackageUnsupported 表示包内根清单缺失或非法（上传拒绝）。
var ErrPackageUnsupported = errors.New("插件包无法识别")

const (
	detectMaxEntries       = 5000
	detectMaxManifestBytes = 256 << 10
	detectMaxVersionLen    = 32
)

var (
	pluginSlugRE    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	pluginVersionRE = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	driveLetterRE   = regexp.MustCompile(`^[a-zA-Z]:`)
)

// PackageDetected 是从 zip 根清单派生的身份与组级元数据。
type PackageDetected struct {
	Kind         string
	Slug         string
	Version      string
	DisplayName  string
	Description  string
	Author       string
	Dependencies []CanvasPluginDependency
}

func unsupported(format string, args ...any) error {
	return fmt.Errorf("%w：%s", ErrPackageUnsupported, fmt.Sprintf(format, args...))
}

// DetectPackage 只读 zip 根清单（SKILL.md / AGENT.md / plugin.json），不落盘解压。
//
// 身份唯一来源：技能取 SKILL.md frontmatter 的 name 归一化；节点/工具取 plugin.json 的 id；
// 智能体取 AGENT.md frontmatter 的 name。所有类型必须声明 version。
func DetectPackage(body []byte) (PackageDetected, error) {
	if len(body) == 0 {
		return PackageDetected{}, unsupported("文件内容为空")
	}
	reader, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return PackageDetected{}, unsupported("不是有效的 zip")
	}
	if len(reader.File) > detectMaxEntries {
		return PackageDetected{}, unsupported("条目超过 %d 个", detectMaxEntries)
	}

	entries := make(map[string]*zip.File, len(reader.File))
	for _, file := range reader.File {
		name, ok := cleanZipEntryName(file.Name)
		if !ok {
			return PackageDetected{}, unsupported("包含不安全的路径 %q", file.Name)
		}
		if name == "" {
			continue
		}
		if file.Mode()&fs.ModeSymlink != 0 {
			return PackageDetected{}, unsupported("包含符号链接 %q", file.Name)
		}
		entries[name] = file
	}
	if len(entries) == 0 {
		return PackageDetected{}, unsupported("压缩包为空")
	}

	root := commonRoot(entries)
	if file := entries[root+"plugin.json"]; file != nil {
		return detectPluginJSON(file)
	}
	if file := entries[root+"SKILL.md"]; file != nil {
		return detectSkillMarkdown(file)
	}
	if file := entries[root+"AGENT.md"]; file != nil {
		return detectAgentMD(file, entries, root)
	}
	if entries[root+"team.json"] != nil {
		return PackageDetected{}, unsupported("不再支持 team.json 团队包，请改用 AGENT.md 智能体包")
	}
	return PackageDetected{}, unsupported("根目录缺少 plugin.json / SKILL.md / AGENT.md")
}

// cleanZipEntryName 归一化路径并拒绝绝对路径、`..`；忽略 __MACOSX 与点目录。
//
// 返回空串表示该条目被忽略；第二个返回值为 false 表示路径非法。
func cleanZipEntryName(raw string) (string, bool) {
	name := strings.ReplaceAll(raw, "\\", "/")
	if strings.HasPrefix(name, "/") || driveLetterRE.MatchString(name) {
		return "", false
	}
	segments := make([]string, 0, 4)
	for _, segment := range strings.Split(name, "/") {
		switch segment {
		case "", ".":
			continue
		case "..":
			return "", false
		}
		if strings.HasPrefix(segment, ".") {
			return "", true
		}
		segments = append(segments, segment)
	}
	if len(segments) == 0 {
		return "", true
	}
	return strings.Join(segments, "/"), true
}

// commonRoot 判断所有条目是否在同一一级目录下，返回带斜杠的根前缀（否则空串）。
func commonRoot(entries map[string]*zip.File) string {
	var first string
	hasNested := false
	for name := range entries {
		index := strings.IndexByte(name, '/')
		if index < 0 {
			segment := name
			if first == "" {
				first = segment
			} else if first != segment {
				return ""
			}
			continue
		}
		segment := name[:index]
		if first == "" {
			first = segment
		} else if first != segment {
			return ""
		}
		hasNested = true
	}
	if first == "" || !hasNested {
		return ""
	}
	return first + "/"
}

func readManifest(file *zip.File) ([]byte, error) {
	rc, err := file.Open()
	if err != nil {
		return nil, unsupported("读取 %s 失败", file.Name)
	}
	defer rc.Close()
	body, err := io.ReadAll(io.LimitReader(rc, detectMaxManifestBytes+1))
	if err != nil {
		return nil, unsupported("读取 %s 失败", file.Name)
	}
	if len(body) > detectMaxManifestBytes {
		return nil, unsupported("%s 不能超过 256KB", path.Base(file.Name))
	}
	return body, nil
}

func validSlug(slug string) bool { return pluginSlugRE.MatchString(slug) }

func validVersion(version string) error {
	if len(version) > detectMaxVersionLen || !pluginVersionRE.MatchString(version) {
		return unsupported("版本号必须是 x.y.z（当前 %q）", version)
	}
	return nil
}

func detectPluginJSON(file *zip.File) (PackageDetected, error) {
	body, err := readManifest(file)
	if err != nil {
		return PackageDetected{}, err
	}
	var manifest struct {
		Schema      int    `json:"schema"`
		Kind        string `json:"kind"`
		ID          string `json:"id"`
		Name        string `json:"name"`
		DisplayName string `json:"displayName"`
		Version     string `json:"version"`
		Description string `json:"description"`
		Author      string `json:"author"`
	}
	if err := json.Unmarshal(body, &manifest); err != nil {
		return PackageDetected{}, unsupported("plugin.json 不是有效 JSON")
	}
	if manifest.Schema != 1 {
		return PackageDetected{}, unsupported("plugin.json schema 必须是 1")
	}
	kind := strings.ToLower(strings.TrimSpace(manifest.Kind))
	if kind != "node" && kind != "tool" {
		return PackageDetected{}, unsupported("plugin.json kind 必须是 node 或 tool")
	}
	id := strings.ToLower(strings.TrimSpace(manifest.ID))
	if !validSlug(id) {
		return PackageDetected{}, unsupported("plugin.json id 不合法")
	}
	version := strings.TrimSpace(manifest.Version)
	if err := validVersion(version); err != nil {
		return PackageDetected{}, err
	}
	name := strings.TrimSpace(manifest.DisplayName)
	if name == "" {
		name = strings.TrimSpace(manifest.Name)
	}
	if name == "" {
		name = id
	}
	return PackageDetected{
		Kind: kind, Slug: id, Version: version,
		DisplayName: name, Description: strings.TrimSpace(manifest.Description),
		Author: strings.TrimSpace(manifest.Author),
	}, nil
}

func detectSkillMarkdown(file *zip.File) (PackageDetected, error) {
	body, err := readManifest(file)
	if err != nil {
		return PackageDetected{}, err
	}
	doc, err := ParseSkillDoc(body)
	if err != nil {
		return PackageDetected{}, unsupported("SKILL.md %s", err.Error())
	}
	name := strings.TrimSpace(doc.Name)
	if name == "" {
		return PackageDetected{}, unsupported("SKILL.md 缺少 name")
	}
	version := strings.TrimSpace(doc.Version)
	if version == "" {
		return PackageDetected{}, unsupported("SKILL.md 缺少 version")
	}
	if err := validVersion(version); err != nil {
		return PackageDetected{}, err
	}
	slug := normalizeSkillSlug(name)
	if !validSlug(slug) {
		return PackageDetected{}, unsupported("SKILL.md name 无法归一化为合法标识")
	}
	displayName := strings.TrimSpace(doc.DisplayName)
	if displayName == "" {
		displayName = name
	}
	return PackageDetected{
		Kind: "skill", Slug: slug, Version: version,
		DisplayName: displayName, Description: strings.TrimSpace(doc.Description),
		Author: strings.TrimSpace(doc.Author),
	}, nil
}

func detectAgentMD(file *zip.File, entries map[string]*zip.File, root string) (PackageDetected, error) {
	body, err := readManifest(file)
	if err != nil {
		return PackageDetected{}, err
	}
	doc, err := parseAgentPackage(body)
	if err != nil {
		return PackageDetected{}, unsupported("AGENT.md %s", err.Error())
	}
	name := strings.TrimSpace(doc.Name)
	if !validSlug(name) {
		return PackageDetected{}, unsupported("AGENT.md name 不合法")
	}
	description := strings.TrimSpace(doc.Description)
	if description == "" {
		return PackageDetected{}, unsupported("AGENT.md 缺少 description")
	}
	version := strings.TrimSpace(doc.Metadata.Version)
	if version == "" {
		return PackageDetected{}, unsupported("AGENT.md 缺少 metadata.version")
	}
	if err := validVersion(version); err != nil {
		return PackageDetected{}, err
	}
	bundles, err := scanZipBundledSkills(entries, root, doc.Skills)
	if err != nil {
		return PackageDetected{}, err
	}
	dependencies, err := agentDependenciesFromDoc(doc, bundles)
	if err != nil {
		return PackageDetected{}, err
	}
	displayName := strings.TrimSpace(doc.Metadata.DisplayName)
	if displayName == "" {
		displayName = name
	}
	return PackageDetected{
		Kind: "agent", Slug: name, Version: version,
		DisplayName: displayName, Description: description,
		Dependencies: dependencies,
	}, nil
}

// scanZipBundledSkills 扫描并与 AGENT.md#skills 对齐包内 skills/<slug>/SKILL.md。
func scanZipBundledSkills(entries map[string]*zip.File, root string, declared []string) (map[string]bool, error) {
	prefix := root + "skills/"
	dirs := map[string]bool{}
	for name := range entries {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		rest := strings.TrimPrefix(name, prefix)
		if rest == "" {
			continue
		}
		segment := rest
		if index := strings.IndexByte(rest, '/'); index >= 0 {
			segment = rest[:index]
		}
		if segment != "" {
			dirs[segment] = true
		}
	}
	declaredSet := map[string]bool{}
	for _, item := range declared {
		if slug := strings.TrimSpace(item); slug != "" {
			declaredSet[slug] = true
		}
	}
	for slug := range dirs {
		if !declaredSet[slug] {
			return nil, unsupported("智能体包包含未声明的技能：skills/%s", slug)
		}
		skillFile := entries[prefix+slug+"/SKILL.md"]
		if skillFile == nil {
			return nil, unsupported("智能体包技能缺少 SKILL.md：skills/%s", slug)
		}
		raw, readErr := readManifest(skillFile)
		if readErr != nil {
			return nil, readErr
		}
		doc, parseErr := ParseSkillDoc(raw)
		if parseErr != nil {
			return nil, unsupported("智能体包技能无效（%s）：%s", slug, parseErr.Error())
		}
		if strings.TrimSpace(doc.Name) == "" {
			return nil, unsupported("智能体包技能缺少 name：skills/%s", slug)
		}
		if normalizeSkillSlug(doc.Name) != slug {
			return nil, unsupported("技能目录名与 SKILL.md name 不一致：skills/%s", slug)
		}
		if strings.TrimSpace(doc.Version) == "" {
			return nil, unsupported("智能体包技能缺少 version：skills/%s", slug)
		}
		if versionErr := validVersion(strings.TrimSpace(doc.Version)); versionErr != nil {
			return nil, unsupported("智能体包技能 %s：%s", slug, versionErr.Error())
		}
		if _, builtin := canvasbuiltin.Skill(slug); builtin {
			return nil, unsupported("内置技能不能随包携带：%s", slug)
		}
		if strings.EqualFold(strings.TrimSpace(doc.Kind), "framework") {
			return nil, unsupported("框架技能不能随包携带：%s", slug)
		}
	}
	return dirs, nil
}

// agentDependenciesFromDoc 产出依赖列表（builtin / bundled / user），按声明顺序去重。
func agentDependenciesFromDoc(doc AgentPackageDoc, bundles map[string]bool) ([]CanvasPluginDependency, error) {
	seen := map[string]struct{}{}
	out := make([]CanvasPluginDependency, 0, len(doc.Skills))
	for _, item := range doc.Skills {
		slug := strings.TrimSpace(item)
		if slug == "" {
			continue
		}
		if !validSlug(slug) {
			return nil, unsupported("智能体技能标识不合法：%s", slug)
		}
		if _, dup := seen[slug]; dup {
			continue
		}
		seen[slug] = struct{}{}
		kind := "user"
		if _, builtin := canvasbuiltin.Skill(slug); builtin {
			kind = "builtin"
		} else if bundles[slug] {
			kind = "bundled"
		}
		out = append(out, CanvasPluginDependency{Slug: slug, Kind: kind})
	}
	if len(out) > 20 {
		return nil, unsupported("智能体依赖技能数量超过 20")
	}
	return out, nil
}

var skillSlugBadRE = regexp.MustCompile(`[^a-z0-9-]+`)

// normalizeSkillSlug 与桌面 slugOf 完全等价：
// 小写、非 [a-z0-9-] 的连续片段替换为单个 '-'、去首尾 '-'（保留原有连续 '-'）。
func normalizeSkillSlug(name string) string {
	lowered := strings.ToLower(strings.TrimSpace(name))
	return strings.Trim(skillSlugBadRE.ReplaceAllString(lowered, "-"), "-")
}
