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

	"gopkg.in/yaml.v3"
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
	Kind        string
	Slug        string
	Version     string
	DisplayName string
	Description string
	Author      string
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
		return detectAgentMD(file)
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
	source := string(body)
	if !strings.HasPrefix(source, "---") {
		return PackageDetected{}, unsupported("SKILL.md 缺少 YAML frontmatter")
	}
	rest := strings.TrimPrefix(source, "---")
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return PackageDetected{}, unsupported("SKILL.md frontmatter 未闭合")
	}
	var meta struct {
		Name        string `yaml:"name"`
		Version     string `yaml:"version"`
		Description string `yaml:"description"`
		DisplayName string `yaml:"display_name"`
		Author      string `yaml:"author"`
	}
	if err := yaml.Unmarshal([]byte(rest[:end]), &meta); err != nil {
		return PackageDetected{}, unsupported("SKILL.md frontmatter 不是有效 YAML")
	}
	name := strings.TrimSpace(meta.Name)
	if name == "" {
		return PackageDetected{}, unsupported("SKILL.md 缺少 name")
	}
	version := strings.TrimSpace(meta.Version)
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
	displayName := strings.TrimSpace(meta.DisplayName)
	if displayName == "" {
		displayName = name
	}
	return PackageDetected{
		Kind: "skill", Slug: slug, Version: version,
		DisplayName: displayName, Description: strings.TrimSpace(meta.Description),
		Author: strings.TrimSpace(meta.Author),
	}, nil
}

func detectAgentMD(file *zip.File) (PackageDetected, error) {
	body, err := readManifest(file)
	if err != nil {
		return PackageDetected{}, err
	}
	meta, _, err := parseAgentMarkdown(body)
	if err != nil {
		return PackageDetected{}, unsupported("AGENT.md %s", err.Error())
	}
	name := strings.TrimSpace(meta.Name)
	if !validSlug(name) {
		return PackageDetected{}, unsupported("AGENT.md name 不合法")
	}
	description := strings.TrimSpace(meta.Description)
	if description == "" {
		return PackageDetected{}, unsupported("AGENT.md 缺少 description")
	}
	version := strings.TrimSpace(meta.Metadata.Version)
	if version == "" {
		return PackageDetected{}, unsupported("AGENT.md 缺少 metadata.version")
	}
	if err := validVersion(version); err != nil {
		return PackageDetected{}, err
	}
	displayName := strings.TrimSpace(meta.Metadata.DisplayName)
	if displayName == "" {
		displayName = name
	}
	return PackageDetected{
		Kind: "agent", Slug: name, Version: version,
		DisplayName: displayName, Description: description,
	}, nil
}

var skillSlugBadRE = regexp.MustCompile(`[^a-z0-9-]+`)

// agentMarkdownMeta 是 AGENT.md frontmatter 的受控字段。
type agentMarkdownMeta struct {
	Name        string   `yaml:"name"`
	Description string   `yaml:"description"`
	Metadata    struct {
		DisplayName string `yaml:"displayName"`
		Version     string `yaml:"version"`
	} `yaml:"metadata"`
	Skills    []string `yaml:"skills"`
	Delegates []string `yaml:"delegates"`
}

// parseAgentMarkdown 拆分 AGENT.md 的 frontmatter 与职责正文。
func parseAgentMarkdown(body []byte) (agentMarkdownMeta, string, error) {
	var meta agentMarkdownMeta
	source := strings.TrimPrefix(string(body), "\ufeff")
	if !strings.HasPrefix(source, "---") {
		return meta, "", errors.New("缺少 YAML frontmatter")
	}
	rest := strings.TrimPrefix(source, "---")
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return meta, "", errors.New("frontmatter 未闭合")
	}
	if err := yaml.Unmarshal([]byte(rest[:end]), &meta); err != nil {
		return meta, "", errors.New("frontmatter 不是有效 YAML")
	}
	bodyText := strings.TrimSpace(rest[end+len("\n---"):])
	return meta, bodyText, nil
}

// normalizeSkillSlug 与桌面 slugOf 完全等价：
// 小写、非 [a-z0-9-] 的连续片段替换为单个 '-'、去首尾 '-'（保留原有连续 '-'）。
func normalizeSkillSlug(name string) string {
	lowered := strings.ToLower(strings.TrimSpace(name))
	return strings.Trim(skillSlugBadRE.ReplaceAllString(lowered, "-"), "-")
}
