package controller

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/apikey"
	"lingdong-api/internal/service/contract"
)

// 可在测试中替换的注入点，避免控制器用例必须连库。
var (
	contractPublic  = contract.Public
	contractAuth    = apikey.AuthenticateWithUser
	contractEnabled = conf.CloudManifestEnabled
)

// ModelContracts 直接返回 Schema 的完整 envelope。
//
// ETag = contract_hash；按 API key 过滤模型后重新计算 hash，保证 ETag 与 body 一致。
func ModelContracts(c *gin.Context) {
	if !contractEnabled() {
		response.FailDef(c, errs.NotFound)
		return
	}
	key, ok := contractRequestKey(c)
	if !ok {
		return
	}
	snap, err := contractPublic(db.DB)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	catalog := snap.Contract
	private := key != nil
	if key != nil {
		filtered := make([]modelcontract.ModelElement, 0, len(catalog.Models))
		for _, item := range catalog.Models {
			if apikey.AllowsModel(key, item.Model, snap.Modalities[item.Model]) {
				filtered = append(filtered, item)
			}
		}
		catalog.Models = filtered
		catalog.ContractHash = contract.CanonicalHash(&catalog)
	}
	body, err := json.Marshal(catalog)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	writeContractJSON(c, catalog.ContractHash, body, private)
}

// ModelContractByModel 返回 envelope.models[] 中的单个模型对象。
func ModelContractByModel(c *gin.Context) {
	if !contractEnabled() {
		response.FailDef(c, errs.NotFound)
		return
	}
	key, ok := contractRequestKey(c)
	if !ok {
		return
	}
	modelID := strings.TrimSpace(c.Param("model"))
	if modelID == "" {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	snap, err := contractPublic(db.DB)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	var found *modelcontract.ModelElement
	for i := range snap.Contract.Models {
		if snap.Contract.Models[i].Model == modelID {
			found = &snap.Contract.Models[i]
			break
		}
	}
	if found == nil {
		response.FailDef(c, errs.NotFound)
		return
	}
	if key != nil && !apikey.AllowsModel(key, found.Model, snap.Modalities[found.Model]) {
		response.FailDef(c, errs.NotFound)
		return
	}
	body, err := json.Marshal(found)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	writeContractJSON(c, contract.ElementHash(*found), body, key != nil)
}

// ModelContractStream 只发 changed 信号；客户端据此带 ETag 重取。
func ModelContractStream(c *gin.Context) {
	if !contractEnabled() {
		response.FailDef(c, errs.NotFound)
		return
	}
	ch, unsubscribe := contract.Subscribe()
	defer unsubscribe()
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.SSEvent("ready", gin.H{})
	c.Writer.Flush()

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-c.Request.Context().Done():
			return
		case <-ch:
			c.SSEvent("changed", gin.H{})
			c.Writer.Flush()
		case <-ticker.C:
			c.SSEvent("ping", gin.H{})
			c.Writer.Flush()
		}
	}
}

// bearerOrAPIKey 读取调用方凭证：优先 X-API-Key，其次 Authorization: Bearer。
func bearerOrAPIKey(c *gin.Context) string {
	if raw := strings.TrimSpace(c.GetHeader("X-API-Key")); raw != "" {
		return raw
	}
	auth := strings.TrimSpace(c.GetHeader("Authorization"))
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return ""
}

// contractRequestKey 认证可选的 API key；返回 false 表示已写出错误响应。
func contractRequestKey(c *gin.Context) (*model.APIKey, bool) {
	token := bearerOrAPIKey(c)
	if token == "" {
		return nil, true
	}
	key, _, err := contractAuth(token)
	if err != nil {
		response.FailDef(c, apikey.DefOr(err, errs.InvalidAPIKey))
		return nil, false
	}
	return key, true
}

func writeContractJSON(c *gin.Context, tag string, body []byte, private bool) {
	if private {
		c.Header("Vary", "Authorization")
		c.Header("Cache-Control", "private, no-cache")
	} else {
		c.Header("Cache-Control", "no-cache")
	}
	if tag != "" {
		c.Header("ETag", tag)
		if inm := strings.TrimSpace(c.Request.Header.Get("If-None-Match")); inm != "" && etagHit(inm, tag) {
			c.Status(http.StatusNotModified)
			c.Writer.WriteHeaderNow()
			return
		}
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", body)
}
