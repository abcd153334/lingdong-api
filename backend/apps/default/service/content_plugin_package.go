package service

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"gorm.io/gorm"
	"gopkg.in/yaml.v3"

	dm "lingdong-api/apps/default/model"
	"lingdong-api/internal/service/storage"
)

// loadPackageForVersion 读取包体、检测身份，并按目标版本统一「目录版本」与「包内版本」。
//
// 单一真相：目录版本（服务端唯一权威）必须与包内根清单的 version 相等，
// 桌面端安装后是按包内清单展示已安装版本的。因此：
//   - 目标版本与包内一致：直接使用原媒资，不产生新对象；
//   - 目标版本不同：把目标版本写回包内根清单后落一份新媒资（同 sha 幂等复用）。
//
// replacedMediaID 非空表示包体已改写，调用方需在事务成功/失败后清理对应媒资。
func loadPackageForVersion(
	ctx context.Context,
	gdb *gorm.DB,
	appID, createdBy uint64,
	media *dm.Media,
	requestedVersion string,
) (final *dm.Media, detected PackageDetected, version string, replacedMediaID string, err error) {
	body, err := readPackageBody(ctx, media)
	if err != nil {
		return nil, PackageDetected{}, "", "", err
	}
	detected, err = DetectPackage(body)
	if err != nil {
		return nil, PackageDetected{}, "", "", contentPluginDetectError(err)
	}
	version, err = resolvePluginVersion(requestedVersion, detected.Version)
	if err != nil {
		return nil, PackageDetected{}, "", "", err
	}
	if version == detected.Version {
		return media, detected, version, "", nil
	}
	materialized, err := materializePackageVersion(body, version, detected)
	if err != nil {
		return nil, PackageDetected{}, "", "", contentPluginDetectError(err)
	}
	confirmed, err := DetectPackage(materialized)
	if err != nil {
		return nil, PackageDetected{}, "", "", contentPluginDetectError(err)
	}
	if confirmed.Kind != detected.Kind || confirmed.Slug != detected.Slug || confirmed.Version != version {
		return nil, PackageDetected{}, "", "", invalid("version", "版本写入包内清单失败")
	}
	stored, err := persistMedia(ctx, gdb, MediaInput{
		AppID:        appID,
		CreatedBy:    createdBy,
		OriginalName: fmt.Sprintf("%s-%s.zip", confirmed.Slug, version),
		Size:         int64(len(materialized)),
		Reader:       bytes.NewReader(materialized),
	}, materialized, dm.MediaKindPackage, "application/zip", "zip", "app-default/packages")
	if err != nil {
		return nil, PackageDetected{}, "", "", err
	}
	return stored, confirmed, version, media.ID, nil
}

// readPackageBody 从存储读回包体（20MB 上限，与上传口径一致）。
func readPackageBody(ctx context.Context, media *dm.Media) ([]byte, error) {
	rc, _, err := storage.OpenRef(ctx, RefOf(media))
	if err != nil {
		if errors.Is(err, storage.ErrNotConfigured) {
			return nil, ErrStorageNotReady
		}
		return nil, fmt.Errorf("%w: %v", ErrStorageUnhealthy, err)
	}
	defer rc.Close()
	body, err := io.ReadAll(io.LimitReader(rc, MaxPackageBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > MaxPackageBytes {
		return nil, ErrPackageTooLarge
	}
	return body, nil
}

// materializePackageVersion 把目标版本写进包内根清单，返回与目录版本一致的包体。
//
// 只替换 version 一个字段：plugin.json 用 JSON 覆盖后重新序列化；
// SKILL.md 替换 frontmatter 顶层 version，AGENT.md 替换 metadata.version，
// 正文与其它字段保持原样。
func materializePackageVersion(body []byte, target string, detected PackageDetected) ([]byte, error) {
	if target == detected.Version {
		return body, nil
	}
	reader, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return nil, unsupported("不是有效的 zip")
	}
	entries := make(map[string]*zip.File, len(reader.File))
	for _, file := range reader.File {
		name, ok := cleanZipEntryName(file.Name)
		if !ok {
			return nil, unsupported("包含不安全的路径 %q", file.Name)
		}
		if name == "" {
			continue
		}
		entries[name] = file
	}
	root := commonRoot(entries)
	manifestName := root + "plugin.json"
	if entries[manifestName] == nil {
		manifestName = root + "SKILL.md"
	}
	if entries[manifestName] == nil {
		manifestName = root + "AGENT.md"
	}
	manifestFile := entries[manifestName]
	if manifestFile == nil {
		return nil, unsupported("根目录缺少 plugin.json / SKILL.md / AGENT.md")
	}
	source, err := readManifest(manifestFile)
	if err != nil {
		return nil, err
	}
	var updated []byte
	switch manifestBase(manifestName) {
	case "plugin.json":
		updated, err = rewriteJSONVersion(source, target)
	case "agent.md":
		updated, err = rewriteAgentVersion(source, target)
	case "skill.md":
		updated, err = rewriteSkillVersion(source, target)
	default:
		return nil, unsupported("无法识别的根清单")
	}
	if err != nil {
		return nil, err
	}
	out, err := rewriteZipWithEntry(reader, manifestFile, updated)
	if err != nil {
		return nil, err
	}
	if len(out) > MaxPackageBytes {
		return nil, ErrPackageTooLarge
	}
	return out, nil
}

func manifestBase(name string) string {
	lower := strings.ToLower(name)
	if index := strings.LastIndexByte(lower, '/'); index >= 0 {
		lower = lower[index+1:]
	}
	return lower
}

// rewriteZipWithEntry 保留原压缩方式与其余条目，仅替换根清单内容。
func rewriteZipWithEntry(reader *zip.Reader, target *zip.File, content []byte) ([]byte, error) {
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for _, file := range reader.File {
		if file == target {
			header := file.FileHeader
			entry, err := writer.CreateHeader(&header)
			if err != nil {
				return nil, err
			}
			if _, err := entry.Write(content); err != nil {
				return nil, err
			}
			continue
		}
		if err := writer.Copy(file); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func rewriteJSONVersion(source []byte, version string) ([]byte, error) {
	var doc map[string]any
	if err := json.Unmarshal(source, &doc); err != nil {
		return nil, unsupported("根清单不是有效 JSON")
	}
	doc["version"] = version
	return json.MarshalIndent(doc, "", "  ")
}

// rewriteSkillVersion 改写 SKILL.md 的版本：优先顶层 version（标准），兼容旧 metadata.version。
// 块级写法保持原排版逐行替换；内联 flow metadata 回退到 YAML 节点改写。
func rewriteSkillVersion(source []byte, version string) ([]byte, error) {
	text := strings.TrimPrefix(string(source), "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if !strings.HasPrefix(text, "---") {
		return nil, unsupported("SKILL.md 缺少 YAML frontmatter")
	}
	rest := strings.TrimPrefix(text, "---")
	rest = strings.TrimPrefix(rest, "\n")
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return nil, unsupported("SKILL.md frontmatter 未闭合")
	}
	lines := strings.Split(rest[:end], "\n")
	replaced := false
	inMetadata := false
	metadataIndent := 0
	for index, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indentLen := len(line) - len(strings.TrimLeft(line, " \t"))
		if inMetadata && indentLen <= metadataIndent {
			inMetadata = false
		}
		if indentLen == 0 && strings.HasPrefix(trimmed, "metadata:") {
			after := strings.TrimSpace(strings.TrimPrefix(trimmed, "metadata:"))
			inMetadata = after == ""
			metadataIndent = indentLen
			continue
		}
		if inMetadata && indentLen > metadataIndent && strings.HasPrefix(trimmed, "version:") {
			lines[index] = line[:indentLen] + fmt.Sprintf("version: %q", version)
			replaced = true
			continue
		}
		if indentLen == 0 && strings.HasPrefix(trimmed, "version:") {
			lines[index] = fmt.Sprintf("version: %q", version)
			replaced = true
		}
	}
	if !replaced {
		return rewriteSkillVersionNode(source, version)
	}
	return []byte("---" + strings.Join(lines, "\n") + "\n---" + rest[end+len("\n---"):]), nil
}

// rewriteSkillVersionNode 处理内联 flow metadata / 顶层 version 的节点级改写。
func rewriteSkillVersionNode(source []byte, version string) ([]byte, error) {
	text := strings.TrimPrefix(string(source), "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if !strings.HasPrefix(text, "---") {
		return nil, unsupported("SKILL.md 缺少 YAML frontmatter")
	}
	rest := strings.TrimPrefix(text, "---")
	rest = strings.TrimPrefix(rest, "\n")
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return nil, unsupported("SKILL.md frontmatter 未闭合")
	}
	var document yaml.Node
	if err := yaml.Unmarshal([]byte(rest[:end]), &document); err != nil {
		return nil, unsupported("SKILL.md frontmatter 不是有效 YAML")
	}
	if len(document.Content) == 0 || document.Content[0].Kind != yaml.MappingNode {
		return nil, unsupported("SKILL.md 缺少 version")
	}
	root := document.Content[0]
	var target *yaml.Node
	target = yamlMappingValue(root, "version")
	if target == nil {
		if metadata := yamlMappingValue(root, "metadata"); metadata != nil && metadata.Kind == yaml.MappingNode {
			target = yamlMappingValue(metadata, "version")
		}
	}
	if target == nil {
		return nil, unsupported("SKILL.md 缺少 version")
	}
	target.Kind = yaml.ScalarNode
	target.Tag = "!!str"
	target.Value = version
	target.Style = 0
	encoded, err := yaml.Marshal(&document)
	if err != nil {
		return nil, unsupported("SKILL.md frontmatter 写回失败")
	}
	return []byte("---\n" + strings.TrimRight(string(encoded), "\r\n") + "\n---" + rest[end+len("\n---"):]), nil
}

// rewriteAgentVersion 解析 AGENT.md frontmatter（支持任意缩进与流式 metadata），
// 只修改 metadata.version 节点后写回；正文保持原样。
func rewriteAgentVersion(source []byte, version string) ([]byte, error) {
	text := string(source)
	if !strings.HasPrefix(text, "---") {
		return nil, unsupported("AGENT.md 缺少 YAML frontmatter")
	}
	rest := strings.TrimPrefix(text, "---")
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return nil, unsupported("AGENT.md frontmatter 未闭合")
	}
	var document yaml.Node
	if err := yaml.Unmarshal([]byte(rest[:end]), &document); err != nil {
		return nil, unsupported("AGENT.md frontmatter 不是有效 YAML")
	}
	if len(document.Content) == 0 || document.Content[0].Kind != yaml.MappingNode {
		return nil, unsupported("AGENT.md frontmatter 不是有效 YAML")
	}
	root := document.Content[0]
	metadata := yamlMappingValue(root, "metadata")
	if metadata == nil || metadata.Kind != yaml.MappingNode {
		return nil, unsupported("AGENT.md 缺少 metadata.version")
	}
	versionNode := yamlMappingValue(metadata, "version")
	if versionNode == nil {
		return nil, unsupported("AGENT.md 缺少 metadata.version")
	}
	versionNode.Kind = yaml.ScalarNode
	versionNode.Tag = "!!str"
	versionNode.Value = version
	versionNode.Style = 0
	encoded, err := yaml.Marshal(&document)
	if err != nil {
		return nil, unsupported("AGENT.md frontmatter 写回失败")
	}
	frontmatter := strings.TrimRight(string(encoded), "\r\n")
	return []byte("---\n" + frontmatter + rest[end:]), nil
}

func yamlMappingValue(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		if node.Content[index].Value == key {
			return node.Content[index+1]
		}
	}
	return nil
}
