package controller

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelfield"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/contract"
	"lingdong-api/internal/service/contractderive"
)

// AdminModelFields 返回能力表单的字段目录（label/控件/候选值/思考预设）。
func AdminModelFields(c *gin.Context) {
	response.OK(c, modelfield.Catalog())
}

// AdminGetModelCapabilities 返回管理员规则 + 建议 + 编译预览。
func AdminGetModelCapabilities(c *gin.Context) {
	modelID := strings.TrimSpace(c.Param("model"))
	if modelID == "" {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	var m model.Model
	if err := db.DB.First(&m, "id = ?", modelID).Error; err != nil {
		response.FailDef(c, errs.ModelNotFound)
		return
	}
	rules, extraRaw, version, err := contractderive.LoadConfig(db.DB, modelID)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	facts, err := contractderive.Collect(db.DB, modelID)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	suggestions := contractderive.NormalizeLanguageLabels(contractderive.NormalizeRuleKind(m, contractderive.SuggestRules(m, facts)))
	effective := contractderive.NormalizeLanguageLabels(contractderive.NormalizeRuleKind(m, rules))
	configured := version > 0
	if !configured {
		effective = suggestions
	}
	derived, issues := contractderive.Compile(m, effective, extraRaw, facts)
	if issues == nil {
		issues = []contract.Issue{}
	}
	element, contractVersion, err := contract.RenderContract(db.DB, m)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	var extra any = []any{}
	if len(extraRaw) > 0 {
		_ = json.Unmarshal(extraRaw, &extra)
	}
	response.OK(c, gin.H{
		"model":            modelID,
		"version":          version,
		"configured":       configured,
		"rules":            effective,
		"suggestions":      suggestions,
		"extra_params":     extra,
		"issues":           issues,
		"derived":          derived,
		"contract":         element,
		"contract_version": contractVersion,
	})
}

type saveCapabilityReq struct {
	Rules       json.RawMessage `json:"rules"`
	ExtraParams json.RawMessage `json:"extra_params"`
	BaseVersion *uint64         `json:"base_version"`
}

// AdminSaveModelCapabilities 保存完整能力规则并重新编译契约。
func AdminSaveModelCapabilities(c *gin.Context) {
	modelID := strings.TrimSpace(c.Param("model"))
	if modelID == "" {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	var req saveCapabilityReq
	if err := c.ShouldBindJSON(&req); err != nil || len(req.Rules) == 0 {
		response.FailDef(c, errs.InvalidParam.WithMessage("rules 不能为空"))
		return
	}
	profile, err := contractderive.SaveConfig(db.DB, modelID, req.Rules, req.ExtraParams, c.GetUint64("user_id"), req.BaseVersion)
	if err != nil {
		var conflict *contract.ErrVersionConflict
		if errors.As(err, &conflict) {
			response.FailDefData(c, errs.ModelConflict, gin.H{"current_version": conflict.Current})
			return
		}
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.FailDef(c, errs.ModelNotFound)
			return
		}
		response.FailDef(c, errs.InvalidParam.WithMessage(err.Error()))
		return
	}
	row, issues, err := contractderive.Rebuild(db.DB, modelID, c.GetUint64("user_id"))
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if issues == nil {
		issues = []contract.Issue{}
	}
	data := gin.H{"model": modelID, "version": profile.Version, "issues": issues, "contract_hash": ""}
	if row != nil {
		data["contract_hash"] = row.ContractHash
	}
	response.OK(c, data)
}
