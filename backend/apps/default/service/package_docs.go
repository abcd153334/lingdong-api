package service

import (
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// AgentPackageDoc 是 AGENT.md 根清单的受控解析结果（与桌面 agent-file.ts 同一受控子集）。
type AgentPackageDoc struct {
	Name        string
	Description string
	Metadata    struct {
		DisplayName string
		Version     string
	}
	Skills       []string
	Delegates    []string
	Instructions string
}

// SkillDoc 是 SKILL.md frontmatter 的统一解析结果：标准顶层字段优先、旧 metadata.* 兼容。
type SkillDoc struct {
	Name        string
	Description string
	DisplayName string
	Version     string
	Author      string
	Category    string
	Kind        string
	Tags        []string
	Agents      []string
}

// splitFrontmatter 拆出 YAML frontmatter 与正文（统一按 LF 处理，正文 TrimSpace）。
func splitFrontmatter(raw []byte) (front string, body string, err error) {
	text := strings.TrimPrefix(string(raw), "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if !strings.HasPrefix(text, "---") {
		return "", "", errors.New("缺少 YAML frontmatter")
	}
	rest := strings.TrimPrefix(text, "---")
	rest = strings.TrimPrefix(rest, "\n")
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return "", "", errors.New("frontmatter 未闭合")
	}
	return rest[:end], strings.TrimSpace(rest[end+len("\n---"):]), nil
}

func parseYAMLRoot(front string) (*yaml.Node, error) {
	var document yaml.Node
	if err := yaml.Unmarshal([]byte(front), &document); err != nil {
		return nil, errors.New("不是有效 YAML")
	}
	if len(document.Content) == 0 || document.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("不是有效的 YAML 映射")
	}
	return document.Content[0], nil
}

func mapFind(mapping *yaml.Node, key string) *yaml.Node {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	for index := 0; index+1 < len(mapping.Content); index += 2 {
		if mapping.Content[index].Value == key {
			return mapping.Content[index+1]
		}
	}
	return nil
}

func scalarText(node *yaml.Node) string {
	if node == nil || node.Kind != yaml.ScalarNode {
		return ""
	}
	return strings.TrimSpace(node.Value)
}

func yamlStringList(node *yaml.Node) ([]string, error) {
	if node == nil {
		return nil, nil
	}
	switch node.Kind {
	case yaml.SequenceNode:
		out := make([]string, 0, len(node.Content))
		for _, item := range node.Content {
			if item.Kind != yaml.ScalarNode {
				return nil, errors.New("列表只允许标量")
			}
			if value := strings.TrimSpace(item.Value); value != "" {
				out = append(out, value)
			}
		}
		return out, nil
	case yaml.ScalarNode:
		// 与桌面受控解析 asList 一致：非数组按空列表处理。
		return nil, nil
	default:
		return nil, errors.New("列表格式不支持")
	}
}

// validateControlledAgentYAML 拒绝桌面受控子集不支持的 YAML 结构（锚点/别名/块标量）。
func validateControlledAgentYAML(node *yaml.Node) error {
	if node == nil {
		return nil
	}
	if node.Anchor != "" {
		return errors.New("不支持 YAML 锚点")
	}
	if node.Kind == yaml.AliasNode {
		return errors.New("不支持 YAML 别名")
	}
	if node.Kind == yaml.ScalarNode && node.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		return errors.New("不支持多行块标量")
	}
	for _, child := range node.Content {
		if err := validateControlledAgentYAML(child); err != nil {
			return err
		}
	}
	return nil
}

// parseAgentPackage 统一解析 AGENT.md（含正文），替代原两套宽松 yaml.Unmarshal 解析。
func parseAgentPackage(raw []byte) (AgentPackageDoc, error) {
	var doc AgentPackageDoc
	front, body, err := splitFrontmatter(raw)
	if err != nil {
		return doc, err
	}
	var document yaml.Node
	if err := yaml.Unmarshal([]byte(front), &document); err != nil {
		return doc, errors.New("frontmatter 不是有效 YAML")
	}
	if err := validateControlledAgentYAML(&document); err != nil {
		return doc, err
	}
	if len(document.Content) == 0 || document.Content[0].Kind != yaml.MappingNode {
		return doc, errors.New("frontmatter 不是有效的 YAML 映射")
	}
	root := document.Content[0]
	for index := 0; index+1 < len(root.Content); index += 2 {
		key := root.Content[index].Value
		value := root.Content[index+1]
		switch key {
		case "name":
			if value.Kind != yaml.ScalarNode {
				return doc, errors.New("name 必须是标量")
			}
			doc.Name = scalarText(value)
		case "description":
			if value.Kind != yaml.ScalarNode {
				return doc, errors.New("description 必须是标量")
			}
			doc.Description = scalarText(value)
		case "metadata":
			if value.Kind != yaml.MappingNode {
				return doc, errors.New("metadata 必须是映射")
			}
			for metaIndex := 0; metaIndex+1 < len(value.Content); metaIndex += 2 {
				metaKey := value.Content[metaIndex].Value
				metaValue := value.Content[metaIndex+1]
				if metaValue.Kind != yaml.ScalarNode || strings.TrimSpace(metaValue.Value) == "" {
					return doc, errors.New("metadata 只允许非空标量")
				}
				switch metaKey {
				case "displayName":
					doc.Metadata.DisplayName = strings.TrimSpace(metaValue.Value)
				case "version":
					doc.Metadata.Version = strings.TrimSpace(metaValue.Value)
				}
			}
		case "skills":
			list, listErr := yamlStringList(value)
			if listErr != nil {
				return doc, fmt.Errorf("skills %s", listErr.Error())
			}
			doc.Skills = list
		case "delegates":
			list, listErr := yamlStringList(value)
			if listErr != nil {
				return doc, fmt.Errorf("delegates %s", listErr.Error())
			}
			doc.Delegates = list
		default:
			if value.Kind == yaml.MappingNode {
				return doc, errors.New("不支持的嵌套映射")
			}
			if value.Kind == yaml.SequenceNode {
				if _, listErr := yamlStringList(value); listErr != nil {
					return doc, listErr
				}
			}
		}
	}
	doc.Instructions = body
	return doc, nil
}

// ParseSkillDoc 统一解析 SKILL.md frontmatter：标准顶层字段优先，旧 metadata.* 字段兼容。
func ParseSkillDoc(raw []byte) (SkillDoc, error) {
	var doc SkillDoc
	front, _, err := splitFrontmatter(raw)
	if err != nil {
		return doc, err
	}
	root, err := parseYAMLRoot(front)
	if err != nil {
		return doc, err
	}
	metadata := mapFind(root, "metadata")
	if metadata != nil && metadata.Kind != yaml.MappingNode {
		metadata = nil
	}
	doc.Name = scalarText(mapFind(root, "name"))
	doc.Description = scalarText(mapFind(root, "description"))
	if doc.Description == "" {
		doc.Description = scalarText(mapFind(metadata, "description"))
	}
	doc.Version = scalarText(mapFind(root, "version"))
	if doc.Version == "" {
		doc.Version = scalarText(mapFind(metadata, "version"))
	}
	doc.DisplayName = scalarText(mapFind(root, "display_name"))
	if doc.DisplayName == "" {
		doc.DisplayName = scalarText(mapFind(root, "displayName"))
	}
	if doc.DisplayName == "" {
		doc.DisplayName = scalarText(mapFind(metadata, "display_name"))
	}
	if doc.DisplayName == "" {
		doc.DisplayName = scalarText(mapFind(metadata, "displayName"))
	}
	doc.Author = scalarText(mapFind(root, "author"))
	if doc.Author == "" {
		doc.Author = scalarText(mapFind(metadata, "author"))
	}
	doc.Kind = scalarText(mapFind(metadata, "kind"))
	if doc.Kind == "" {
		doc.Kind = scalarText(mapFind(root, "kind"))
	}
	doc.Category = scalarText(mapFind(metadata, "category"))
	if doc.Category == "" {
		doc.Category = scalarText(mapFind(root, "category"))
	}
	tags, tagErr := yamlStringList(mapFind(metadata, "tags"))
	if tagErr != nil || len(tags) == 0 {
		tags, tagErr = yamlStringList(mapFind(root, "tags"))
	}
	if tagErr != nil {
		return doc, tagErr
	}
	doc.Tags = tags
	agents, agentErr := yamlStringList(mapFind(metadata, "agents"))
	if agentErr != nil || len(agents) == 0 {
		agents, agentErr = yamlStringList(mapFind(root, "agents"))
	}
	if agentErr != nil {
		return doc, agentErr
	}
	doc.Agents = agents
	return doc, nil
}
