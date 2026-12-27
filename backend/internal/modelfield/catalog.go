// Package modelfield 是「模型参数字段目录」的服务端读侧。
//
// 数据源是 packages/shared/src/ai/model-field-catalog.json，由
// scripts/gen-model-field-catalog.mjs 同步为 catalog.json；本包不手写任何字段，
// 只做：
//   - embed + 哈希（发布体检/管理台都用同一份键集）；
//   - 按模态解析出「这个模型实际能用的字段」（上限来自模型能力）；
//
// 为什么不让服务端自己维护一份字段表：桌面/管理台/服务端三处对同一个参数
// 必须给出一致的 label/控件/值域，任何一处手写都会漂移。
package modelfield

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"
)

//go:embed catalog.json
var catalogFS embed.FS

type ReasoningPreset struct {
	ID             string                    `json:"id"`
	Label          string                    `json:"label"`
	Group          string                    `json:"group"`
	Description    string                    `json:"description"`
	Tip            string                    `json:"tip"`
	Levels         []string                  `json:"levels"`
	Fields         map[string]map[string]any `json:"fields"`
	Off            map[string]any            `json:"off"`
	Target         string                    `json:"target"`
	DefaultLevel   string                    `json:"defaultLevel"`
	DefaultEnabled bool                      `json:"defaultEnabled"`
	ToggleOnly     bool                      `json:"toggleOnly"`
}

// ReasoningModel 是模型级内置思考声明：只引用预设 ID + 覆盖默认值，不复制 fields。
type ReasoningModel struct {
	ID             string   `json:"id"`
	Aliases        []string `json:"aliases,omitempty"`
	Vendors        []string `json:"vendors,omitempty"`
	Preset         string   `json:"preset"`
	Default        string   `json:"default,omitempty"`
	DefaultEnabled *bool    `json:"defaultEnabled,omitempty"`
	Note           string   `json:"note,omitempty"`
}

type reasoningLevelField struct {
	Options []struct {
		Value string `json:"value"`
		Label string `json:"label"`
	} `json:"options"`
}

// TemplateTarget 是模板参数的落位（body/query/form）。
type TemplateTarget struct {
	In       string `json:"in"`
	Name     string `json:"name"`
	Encoding string `json:"encoding,omitempty"`
}

type TemplateOption struct {
	Value string `json:"value"`
	Label string `json:"label,omitempty"`
}

type TemplateItems struct {
	Type   string `json:"type,omitempty"`
	Format string `json:"format,omitempty"`
}

// TemplateParam 是类型模板里的一个调用方可见参数（与契约 ParamElement 同构）。
type TemplateParam struct {
	Key         string           `json:"key"`
	Label       string           `json:"label"`
	Control     string           `json:"control"`
	Type        string           `json:"type"`
	Target      *TemplateTarget  `json:"target,omitempty"`
	Default     any              `json:"default,omitempty"`
	DefaultFrom string           `json:"defaultFrom,omitempty"`
	OptionsFrom string           `json:"optionsFrom,omitempty"`
	Options     []TemplateOption `json:"options,omitempty"`
	Min         *float64         `json:"min,omitempty"`
	Max         *float64         `json:"max,omitempty"`
	Step        *float64         `json:"step,omitempty"`
	MinItems    *int64           `json:"minItems,omitempty"`
	MaxItems    *int64           `json:"maxItems,omitempty"`
	Help        string           `json:"help,omitempty"`
	Tip         string           `json:"tip,omitempty"`
	Advanced    bool             `json:"advanced,omitempty"`
	Required    bool             `json:"required,omitempty"`
	Order       *float64         `json:"order,omitempty"`
	Format      string           `json:"format,omitempty"`
	Items       *TemplateItems   `json:"items,omitempty"`
	MaxFrom     string           `json:"maxFrom,omitempty"`
	FallbackMax *float64         `json:"fallbackMax,omitempty"`
	AppliesTo   []string         `json:"appliesTo,omitempty"`
}

type SpeedRange struct {
	Min float64 `json:"min"`
	Max float64 `json:"max"`
}

type TemplateOptionDefaults struct {
	Aspects         []string    `json:"aspects,omitempty"`
	Resolutions     []string    `json:"resolutions,omitempty"`
	Durations       []float64   `json:"durations,omitempty"`
	Counts          []int64     `json:"counts,omitempty"`
	Formats         []string    `json:"formats,omitempty"`
	Qualities       []string    `json:"qualities,omitempty"`
	ResponseFormats []string    `json:"responseFormats,omitempty"`
	SpeedRange      *SpeedRange `json:"speedRange,omitempty"`
}

// ModelTemplate 是某一类模型的类型模板（唯一默认值来源）。
type ModelTemplate struct {
	Features       []string               `json:"features"`
	Operations     []string               `json:"operations"`
	Mode           string                 `json:"mode"`
	Reasoning      bool                   `json:"reasoning,omitempty"`
	OptionDefaults TemplateOptionDefaults `json:"optionDefaults"`
	Params         []TemplateParam        `json:"params"`
}

type catalogFile struct {
	Version      int              `json:"version"`
	Languages    []TemplateOption `json:"languages"`
	Capabilities struct {
		Groups     json.RawMessage            `json:"groups"`
		Modalities map[string][]string        `json:"modalities"`
		Fields     map[string]json.RawMessage `json:"fields"`
	} `json:"capabilities"`
	Templates        map[string]ModelTemplate `json:"templates"`
	ReasoningPresets []ReasoningPreset        `json:"reasoningPresets"`
	ReasoningModels  []ReasoningModel         `json:"reasoningModels"`
}

// CatalogView 是管理台表单的渲染源：分组、字段、能力路径、类型模板和预设。
type CatalogView struct {
	Groups           json.RawMessage            `json:"groups"`
	Modalities       map[string][]string        `json:"modalities"`
	Fields           map[string]json.RawMessage `json:"fields"`
	Languages        []TemplateOption           `json:"languages"`
	Templates        map[string]ModelTemplate   `json:"templates"`
	ReasoningPresets []ReasoningPreset          `json:"reasoningPresets"`
}

var (
	loadOnce       sync.Once
	loaded         catalogFile
	loadErr        error
	catalogHash    string
	levelLabels    map[string]string
	languageLabels map[string]string
)

func load() (catalogFile, error) {
	loadOnce.Do(func() {
		data, err := catalogFS.ReadFile("catalog.json")
		if err != nil {
			loadErr = fmt.Errorf("读取字段目录失败: %w", err)
			return
		}
		sum := sha256.Sum256(data)
		catalogHash = "sha256:" + hex.EncodeToString(sum[:])
		if err := json.Unmarshal(data, &loaded); err != nil {
			loadErr = fmt.Errorf("解析字段目录失败: %w", err)
			return
		}
		levelLabels = map[string]string{}
		if raw, ok := loaded.Capabilities.Fields["llm.reasoning.levels"]; ok {
			var field reasoningLevelField
			if err := json.Unmarshal(raw, &field); err == nil {
				for _, option := range field.Options {
					if option.Value != "" && option.Label != "" {
						levelLabels[option.Value] = option.Label
					}
				}
			}
		}
		languageLabels = map[string]string{}
		for _, option := range loaded.Languages {
			if option.Value != "" && option.Label != "" {
				languageLabels[option.Value] = option.Label
			}
		}
	})
	return loaded, loadErr
}

// Hash 返回内嵌目录的 sha256；管理台用它判断自己拿到的 schema 是否过期。
func Hash() string {
	_, _ = load()
	return catalogHash
}

// ReasoningPresets 返回内嵌目录里的思考协议预设（已逐档展开，服务端不解析/不推断）。
func ReasoningPresets() []ReasoningPreset {
	c, err := load()
	if err != nil {
		return nil
	}
	return c.ReasoningPresets
}

// ReasoningModels 返回模型级内置思考声明（只引用预设 ID + 覆盖默认值）。
func ReasoningModels() []ReasoningModel {
	c, err := load()
	if err != nil {
		return nil
	}
	return c.ReasoningModels
}

// ReasoningLevelLabels 返回档位中文标签（唯一来源：目录 fields["llm.reasoning.levels"].options）。
func ReasoningLevelLabels() map[string]string {
	_, _ = load()
	return levelLabels
}

// LanguageOptions 返回全链路统一语种目录（唯一来源：目录顶层 languages）。
func LanguageOptions() []TemplateOption {
	c, err := load()
	if err != nil {
		return nil
	}
	return append([]TemplateOption(nil), c.Languages...)
}

// LanguageLabel 返回语种代码对应的规范中文名；未知代码返回空串。
func LanguageLabel(code string) string {
	_, _ = load()
	return languageLabels[code]
}

// Catalog 返回表单渲染目录；服务端不手写字段，管理台只按此渲染。
func Catalog() CatalogView {
	c, err := load()
	if err != nil {
		return CatalogView{}
	}
	return CatalogView{
		Groups: c.Capabilities.Groups, Modalities: c.Capabilities.Modalities,
		Fields: c.Capabilities.Fields, Languages: append([]TemplateOption(nil), c.Languages...),
		Templates: c.Templates, ReasoningPresets: c.ReasoningPresets,
	}
}

// Template 返回某一类模型的类型模板；未知模态返回空模板与 false。
func Template(modality string) (ModelTemplate, bool) {
	c, err := load()
	if err != nil {
		return ModelTemplate{}, false
	}
	t, ok := c.Templates[modality]
	return t, ok
}
