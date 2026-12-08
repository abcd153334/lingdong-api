package channel

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/modality"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/modelcfg"
	"lingdong-api/internal/service/schema"
)

// ErrModelListUnsupported 表示上游/适配器没有模型列表能力。
var ErrModelListUnsupported = errors.New("上游没有提供模型列表接口")

const (
	upstreamModelKeyTimeout = 8 * time.Second
	upstreamModelMaxKeys    = 3
	upstreamModelTimeout    = 25 * time.Second
	upstreamModelTotalLimit = 5000
)

// UpstreamModelItem 是管理台“拉取上游模型”列表的一行。
type UpstreamModelItem struct {
	ID                    string `json:"id"`
	Name                  string `json:"name"`
	OwnedBy               string `json:"owned_by"`
	CreatedAt             int64  `json:"created_at"`
	SuggestedModelID      string `json:"suggested_model_id"`
	SuggestedModality     string `json:"suggested_modality"`
	SuggestedBillingMode  string `json:"suggested_billing_mode"`
	SuggestedAdapterID    string `json:"suggested_adapter_id"`
	SuggestedAdapterLabel string `json:"suggested_adapter_label"`
	AdapterFallback       bool   `json:"adapter_fallback"`
	ModelExists           bool   `json:"model_exists"`
	ModelModality         string `json:"model_modality,omitempty"`
	ModelEnabled          bool   `json:"model_enabled"`
	BindingExists         bool   `json:"binding_exists"`
	BindingEnabled        bool   `json:"binding_enabled"`
	Supported             bool   `json:"supported"`
	UnsupportedReason     string `json:"unsupported_reason,omitempty"`
}

// UpstreamModelCatalog 是拉取接口的 data。
type UpstreamModelCatalog struct {
	Items               []UpstreamModelItem `json:"items"`
	Total               int                 `json:"total"`
	Truncated           bool                `json:"truncated"`
	FetchedAt           string              `json:"fetched_at"`
	ViaAdapter          string              `json:"via_adapter"`
	Fallback            bool                `json:"fallback"`
	SupportedModalities []string            `json:"supported_modalities"`
}

// PullUpstreamModels 拉取渠道上游模型并补充本地状态。
func PullUpstreamModels(ctx context.Context, channelID uint64) (*UpstreamModelCatalog, error) {
	c, err := get(channelID)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, upstreamModelTimeout)
	defer cancel()

	list, via, fallback, err := listUpstreamModels(ctx, c)
	if err != nil {
		return nil, err
	}
	items, err := enrichUpstreamModels(ctx, c, list.Models)
	if err != nil {
		return nil, err
	}
	return &UpstreamModelCatalog{
		Items:               items,
		Total:               len(items),
		Truncated:           list.Truncated || len(list.Models) >= upstreamModelTotalLimit,
		FetchedAt:           time.Now().UTC().Format(time.RFC3339),
		ViaAdapter:          via,
		Fallback:            fallback,
		SupportedModalities: supportedModalities(c),
	}, nil
}

// listUpstreamModels 原生优先、OpenAI 兜底。不写健康快照、不冷却密钥。
func listUpstreamModels(ctx context.Context, c *model.Channel) (relay.UpstreamModelList, string, bool, error) {
	var firstErr error
	if _, ok := relay.GetModelLister(c.AdapterID); ok {
		res, err := listWithAdapter(ctx, c, c.AdapterID)
		if err == nil {
			return res, c.AdapterID, false, nil
		}
		firstErr = err
	}
	if c.AdapterID != "openai" {
		if _, ok := relay.GetModelLister("openai"); ok {
			res, err := listWithAdapter(ctx, c, "openai")
			if err == nil {
				return res, "openai", true, nil
			}
			var unsupported *relay.ProbeUnsupportedError
			switch {
			case firstErr == nil:
				firstErr = err
			case errors.As(err, &unsupported):
				// 兜底也明确没有模型列表：保留可识别类型，controller 才能给 400 而不是 502。
				firstErr = err
			default:
				firstErr = fmt.Errorf("%v；OpenAI 兼容兜底也失败：%w", firstErr, err)
			}
		}
	}
	if firstErr == nil {
		return relay.UpstreamModelList{}, "", false, ErrModelListUnsupported
	}
	return relay.UpstreamModelList{}, "", false, firstErr
}

func listWithAdapter(ctx context.Context, c *model.Channel, adapterID string) (relay.UpstreamModelList, error) {
	lister, ok := relay.GetModelLister(adapterID)
	if !ok {
		return relay.UpstreamModelList{}, ErrModelListUnsupported
	}
	usable := usableEntries(c)
	if len(usable) == 0 {
		total, _, broken := keyStats(c)
		switch {
		case total > 0 && broken > 0:
			return relay.UpstreamModelList{}, &relay.ConfigError{Field: "keys", Scope: "渠道", Msg: "全部密钥无法解密（加密主密钥可能已变更），请重新填写 API KEY"}
		case total > 0:
			return relay.UpstreamModelList{}, &relay.ConfigError{Field: "keys", Scope: "渠道", Msg: "全部密钥已被禁用，请至少启用一把"}
		default:
			return relay.UpstreamModelList{}, &relay.ConfigError{Field: "keys", Scope: "渠道", Msg: "密钥池为空，请先填写 API KEY"}
		}
	}
	order := scanEntries(ctx, c.ID, usable, c.MultiKeyMode)
	if len(order) > upstreamModelMaxKeys {
		order = order[:upstreamModelMaxKeys]
	}
	var lastErr error
	for _, e := range order {
		cfg := relay.ChannelConfigFor(c, e.Plain)
		kctx, cancel := context.WithTimeout(ctx, upstreamModelKeyTimeout)
		res, err := lister.ListModels(kctx, cfg)
		cancel()
		if err == nil {
			return res, nil
		}
		lastErr = err
		var unsupported *relay.ProbeUnsupportedError
		if errors.As(err, &unsupported) {
			// 同一路径换 key 也不会变，直接交给上层决定是否用 OpenAI 兜底。
			return relay.UpstreamModelList{}, err
		}
	}
	return relay.UpstreamModelList{}, lastErr
}

func enrichUpstreamModels(ctx context.Context, c *model.Channel, models []relay.UpstreamModel) ([]UpstreamModelItem, error) {
	if len(models) == 0 {
		return []UpstreamModelItem{}, nil
	}
	gdb := db.DB.WithContext(ctx)
	ids := make([]string, 0, len(models)*2)
	suggested := make([]string, len(models))
	for i, m := range models {
		mid := safeModelID(m.ID)
		suggested[i] = mid
		ids = append(ids, m.ID)
		if mid != "" && mid != m.ID {
			ids = append(ids, mid)
		}
	}
	exists := map[string]model.Model{}
	for start := 0; start < len(ids); start += 500 {
		end := start + 500
		if end > len(ids) {
			end = len(ids)
		}
		var rows []model.Model
		if err := gdb.Select("id", "modality", "enabled").
			Where("id IN ?", ids[start:end]).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			exists[row.ID] = row
		}
	}
	binding := map[string]model.ModelBinding{}
	for start := 0; start < len(ids); start += 1000 {
		end := start + 1000
		if end > len(ids) {
			end = len(ids)
		}
		var rows []model.ModelBinding
		if err := gdb.Where("channel_id = ? AND model_id IN ?", c.ID, ids[start:end]).
			Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			binding[row.ModelID] = row
		}
	}

	// 绑定适配器只与「渠道 + 模态」有关：按模态缓存一次，
	// 避免规格适配器渠道对每个模型都查一次 adapter_specs（5000 条 = 5000 次）。
	type resolvedAdapter struct{ adapterID, warn string }
	resolved := make(map[string]resolvedAdapter, len(modality.All))
	resolve := func(mod string) (resolvedAdapter, error) {
		if r, ok := resolved[mod]; ok {
			return r, nil
		}
		adapterID, warn, err := modelcfg.ResolveBindingAdapter(gdb, c.AdapterID, "", mod)
		if err != nil {
			return resolvedAdapter{}, err
		}
		r := resolvedAdapter{adapterID: adapterID, warn: warn}
		resolved[mod] = r
		return r, nil
	}

	out := make([]UpstreamModelItem, 0, len(models))
	for i, m := range models {
		mod := modality.GuessFromName(m.ID)
		ra, err := resolve(mod)
		if err != nil {
			return nil, err
		}
		adapterID, warn := ra.adapterID, ra.warn
		modelRow, hasModel := exists[m.ID]
		if !hasModel && suggested[i] != "" {
			modelRow, hasModel = exists[suggested[i]]
		}
		b, hasBinding := binding[m.ID]
		if !hasBinding && suggested[i] != "" {
			b, hasBinding = binding[suggested[i]]
		}
		out = append(out, UpstreamModelItem{
			ID: m.ID, Name: m.Name, OwnedBy: m.OwnedBy, CreatedAt: m.CreatedAt,
			SuggestedModelID:      suggested[i],
			SuggestedModality:     mod,
			SuggestedBillingMode:  defaultBillingMode(mod),
			SuggestedAdapterID:    adapterID,
			SuggestedAdapterLabel: adapterLabel(adapterID),
			AdapterFallback:       adapterID != "" && adapterID != c.AdapterID,
			ModelExists:           hasModel,
			ModelModality:         modelRow.Modality,
			ModelEnabled:          modelRow.Enabled,
			BindingExists:         hasBinding,
			BindingEnabled:        b.Enabled,
			Supported:             warn == "",
			UnsupportedReason:     warn,
		})
	}
	return out, nil
}

func supportedModalities(c *model.Channel) []string {
	out := make([]string, 0, len(modality.All))
	for _, m := range modality.All {
		if modelcfg.AdapterSatisfiesModality(db.DB, c.AdapterID, m) ||
			(c.AdapterID != "openai" && modelcfg.AdapterSatisfiesModality(db.DB, "openai", m)) {
			out = append(out, m)
		}
	}
	return out
}

func defaultBillingMode(modalityName string) string {
	// 与 schema.modalityRules 同源：新增/调整模态时不再维护第二份 switch。
	if modes := schema.AllowedBillingModes(modalityName); len(modes) > 0 {
		return modes[0]
	}
	return model.BillingModeTokens
}

func adapterLabel(adapterID string) string {
	if adapterID == "" {
		return ""
	}
	// 渠道包不引 controller；这里只做最小展示名。
	if adapterID == "openai" {
		return "OpenAI 兼容"
	}
	return adapterID
}

// safeModelID 把上游 ID 变成可被管理台路由寻址的平台 ID 建议值。
//
// 不做“同名映射”之外的任何业务判断；最终仍由导入接口校验。
func safeModelID(upstream string) string {
	id := strings.TrimSpace(upstream)
	// 与 validPlatformModelID 共用同一份字符集：空格/控制字符（含 \r）一并替换。
	id = strings.Map(func(r rune) rune {
		if forbiddenModelIDRune(r) {
			return '-'
		}
		return r
	}, id)
	for strings.Contains(id, "--") {
		id = strings.ReplaceAll(id, "--", "-")
	}
	id = strings.Trim(id, "-")
	if id == "" {
		return ""
	}
	if utf8.RuneCountInString(id) > 64 {
		r := []rune(id)
		id = string(r[:64])
	}
	return id
}
