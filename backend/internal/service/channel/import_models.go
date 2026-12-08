package channel

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/modality"
	"lingdong-api/internal/service/modelcfg"
)

// ImportUpstreamModel 是导入请求里的一条模型。
type ImportUpstreamModel struct {
	UpstreamModel string `json:"upstream_model"`
	ModelID       string `json:"model_id"`
	DisplayName   string `json:"display_name"`
	Modality      string `json:"modality"`
}

// ImportedModel 是一条成功结果（新建或新增绑定）。
type ImportedModel struct {
	UpstreamModel string `json:"upstream_model"`
	ModelID       string `json:"model_id"`
	AdapterID     string `json:"adapter_id"`
}

// ImportIssue 是一条跳过/失败原因。
type ImportIssue struct {
	UpstreamModel string `json:"upstream_model"`
	Reason        string `json:"reason"`
}

// ImportUpstreamModelsResult 是批量导入结果。
type ImportUpstreamModelsResult struct {
	Created  []ImportedModel `json:"created"`
	Bound    []ImportedModel `json:"bound"`
	Skipped  []ImportIssue   `json:"skipped"`
	Failed   []ImportIssue   `json:"failed"`
	Warnings []string        `json:"warnings"`
}

// ImportUpstreamModels 逐条导入上游模型。
//
// 每条独立事务：一条 ID 冲突/供应商缺失不应让其它 99 条失败。
// 新模型默认停用、价格为空（草稿），启用前由 PricingReady 闸门兜底。
func ImportUpstreamModels(ctx context.Context, channelID uint64, vendor string, items []ImportUpstreamModel) (*ImportUpstreamModelsResult, error) {
	c, err := get(channelID)
	if err != nil {
		return nil, err
	}
	// 新绑定要求渠道启用（modelcfg.NormalizeReplace 的既有规则）。
	// 在这里整批拒绝，避免“每条都失败”的一百条失败列表；前端同步禁用导入。
	if err := ensureImportChannelEnabled(c); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, &ImportRequestError{Message: "至少选择一个模型"}
	}
	if len(items) > 100 {
		return nil, &ImportRequestError{Message: "单次最多导入 100 条"}
	}
	vendor = strings.TrimSpace(vendor)
	res := &ImportUpstreamModelsResult{
		Created: []ImportedModel{}, Bound: []ImportedModel{}, Skipped: []ImportIssue{}, Failed: []ImportIssue{}, Warnings: []string{},
	}
	seen := map[string]bool{}
	for _, in := range items {
		upstream := strings.TrimSpace(in.UpstreamModel)
		if upstream == "" || utf8.RuneCountInString(upstream) > 128 {
			res.Failed = append(res.Failed, ImportIssue{UpstreamModel: upstream, Reason: "上游模型名为空或超过 128 字符"})
			continue
		}
		modelID := strings.TrimSpace(in.ModelID)
		if modelID == "" {
			modelID = safeModelID(upstream)
		}
		if !validPlatformModelID(modelID) {
			res.Failed = append(res.Failed, ImportIssue{UpstreamModel: upstream, Reason: "平台模型 ID 不合法（非空、≤64、不能含空格或 / \\ ? # %）"})
			continue
		}
		if seen[modelID] {
			res.Failed = append(res.Failed, ImportIssue{UpstreamModel: upstream, Reason: "本次批次平台模型 ID 重复：" + modelID})
			continue
		}
		seen[modelID] = true

		mod := strings.TrimSpace(in.Modality)
		if mod == "" {
			mod = modality.GuessFromName(upstream)
		}
		if err := modelcfg.ValidateModality(mod); err != nil {
			res.Failed = append(res.Failed, ImportIssue{UpstreamModel: upstream, Reason: err.Error()})
			continue
		}
		display := strings.TrimSpace(in.DisplayName)
		if display == "" {
			display = modelID
		}
		if r := []rune(display); len(r) > 128 {
			display = string(r[:128])
		}

		var (
			created  bool
			adapter  string
			skip     string
			bindWarn []modelcfg.BindingNote
		)
		err := db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			cur, gerr := modelcfg.GetTx(tx, modelID)
			switch {
			case gerr == nil:
				existing, berr := hasBindingTx(tx, c.ID, modelID)
				if berr != nil {
					return berr
				}
				if existing {
					skip = "已绑定本渠道"
					return nil
				}
				all, berr := modelcfg.Bindings(tx, modelID)
				if berr != nil {
					return berr
				}
				all = append(all, modelcfg.Binding{
					ChannelID: c.ID, UpstreamModel: upstream, Weight: 1, Priority: 1, Enabled: true,
				})
				out, notes, aerr := modelcfg.ApplyBindingsTx(tx, cur, cur.Version, all)
				if aerr != nil {
					return aerr
				}
				bindWarn = notes
				for _, b := range out {
					if b.ChannelID == c.ID {
						adapter = b.AdapterID
						break
					}
				}
				return nil
			case errors.Is(gerr, modelcfg.ErrNotFound):
				if vendor == "" {
					return fmt.Errorf("新建模型必须选择供应商")
				}
				disabled := false
				inp := modelcfg.Input{
					ID: modelID, DisplayName: &display, Vendor: vendor, Modality: mod,
					BillingMode: defaultBillingMode(mod), BillingModeSet: true,
					Enabled: &disabled, AllowUnpriced: true,
				}
				_, notes, cerr := modelcfg.CreateTxWithNotes(tx, inp, []modelcfg.Binding{{
					ChannelID: c.ID, UpstreamModel: upstream, Weight: 1, Priority: 1, Enabled: true,
				}})
				if cerr != nil {
					return cerr
				}
				bindWarn = notes
				created = true
				rows, berr := modelcfg.Bindings(tx, modelID)
				if berr != nil {
					return berr
				}
				for _, b := range rows {
					if b.ChannelID == c.ID {
						adapter = b.AdapterID
						break
					}
				}
				return nil
			default:
				return gerr
			}
		})
		if err != nil {
			res.Failed = append(res.Failed, ImportIssue{UpstreamModel: upstream, Reason: err.Error()})
			continue
		}
		if skip != "" {
			res.Skipped = append(res.Skipped, ImportIssue{UpstreamModel: upstream, Reason: skip})
			continue
		}
		for _, n := range bindWarn {
			res.Warnings = append(res.Warnings, fmt.Sprintf("%s：%s", upstream, n.Message))
		}
		if created {
			res.Created = append(res.Created, ImportedModel{UpstreamModel: upstream, ModelID: modelID, AdapterID: adapter})
		} else {
			res.Bound = append(res.Bound, ImportedModel{UpstreamModel: upstream, ModelID: modelID, AdapterID: adapter})
		}
	}
	return res, nil
}

// ensureImportChannelEnabled 把“停用渠道不能新增绑定”的规则前置成整批拒绝。
func ensureImportChannelEnabled(c *model.Channel) error {
	if c.Status != model.ChannelStatusEnabled {
		return &ImportRequestError{Message: "渠道已停用，请先启用渠道再导入模型"}
	}
	return nil
}

func hasBindingTx(tx *gorm.DB, channelID uint64, modelID string) (bool, error) {
	var n int64
	err := tx.Model(&model.ModelBinding{}).
		Where("channel_id = ? AND model_id = ?", channelID, modelID).
		Count(&n).Error
	return n > 0, err
}

func validPlatformModelID(id string) bool {
	if id == "" || utf8.RuneCountInString(id) > 64 {
		return false
	}
	for _, r := range id {
		if forbiddenModelIDRune(r) {
			return false
		}
	}
	return true
}

// forbiddenModelIDRune 是平台模型 ID 的唯一字符集判据。
//
// 建议值清洗（safeModelID）与写入校验（validPlatformModelID）共用这一份，
// 避免出现“建议值带着 \r、校验必拒”这种两侧分叉。
func forbiddenModelIDRune(r rune) bool {
	if r == '/' || r == '\\' || r == '?' || r == '#' || r == '%' {
		return true
	}
	return unicode.IsSpace(r) || unicode.IsControl(r)
}

// ImportRequestError 是导入请求本身的错误（空列表/超上限）。
type ImportRequestError struct{ Message string }

func (e *ImportRequestError) Error() string { return e.Message }
