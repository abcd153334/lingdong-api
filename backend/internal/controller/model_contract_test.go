package controller

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/service/contract"
)

func fakeContractSnapshot() *contract.Snapshot {
	element := modelcontract.ModelElement{
		Model:      "m1",
		Capability: modelcontract.ModelCapabilityImage,
		Capabilities: modelcontract.Capabilities{
			Features: []modelcontract.Feature{modelcontract.T2I},
		},
		Params:     []modelcontract.ParamElement{},
		Operations: []modelcontract.OperationElement{{Shape: modelcontract.ImageGenerate}},
		Billing: modelcontract.Billing{
			Currency: modelcontract.Cny, Scale: 1000000, Source: "remote",
			Image: &modelcontract.BillingImage{PerImageMicros: map[string]int64{"1K": 100000}},
		},
		Display: modelcontract.Display{Name: "M1"},
	}
	c := modelcontract.ModelContract{
		SchemaVersion: modelcontract.ModelContract1,
		Shapes:        contract.Shapes(),
		Models:        []modelcontract.ModelElement{element},
	}
	c.ContractHash = contract.CanonicalHash(&c)
	return &contract.Snapshot{Contract: c, Modalities: map[string]string{"m1": "image"}}
}

func stubContract(t *testing.T, snap *contract.Snapshot) {
	t.Helper()
	oldPublic, oldAuth := contractPublic, contractAuth
	t.Cleanup(func() {
		contractPublic, contractAuth = oldPublic, oldAuth
	})
	contractPublic = func(*gorm.DB) (*contract.Snapshot, error) { return snap, nil }
	contractAuth = func(string) (*model.APIKey, *model.User, error) {
		return nil, nil, errors.New("invalid")
	}
}

func newContractContext(method, target string) (*gin.Context, *httptest.ResponseRecorder) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, target, nil)
	return c, w
}

func TestWriteContractJSON304(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, w := newContractContext(http.MethodGet, "/x")
	c.Request.Header.Set("If-None-Match", "abc")
	writeContractJSON(c, "abc", []byte(`{"x":1}`), false)
	if w.Code != http.StatusNotModified {
		t.Fatalf("writeContractJSON code = %d, body=%s", w.Code, w.Body.String())
	}
}

func TestModelContractsETagAnd304(t *testing.T) {
	gin.SetMode(gin.TestMode)
	snap := fakeContractSnapshot()
	stubContract(t, snap)

	c, w := newContractContext(http.MethodGet, "/api/model-contracts")
	ModelContracts(c)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("ETag"); got != snap.Contract.ContractHash {
		t.Fatalf("ETag = %q, want %q", got, snap.Contract.ContractHash)
	}
	var envelope modelcontract.ModelContract
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	if envelope.SchemaVersion != modelcontract.ModelContract1 || len(envelope.Shapes) != 8 || len(envelope.Models) != 1 {
		t.Fatalf("envelope 形状错误: %+v", envelope)
	}

	c2, w2 := newContractContext(http.MethodGet, "/api/model-contracts")
	c2.Request.Header.Set("If-None-Match", snap.Contract.ContractHash)
	ModelContracts(c2)
	if w2.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match 命中应回 304，实际 %d", w2.Code)
	}
}

func TestModelContractByModel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stubContract(t, fakeContractSnapshot())

	c, w := newContractContext(http.MethodGet, "/api/model-contracts/models/m1")
	c.Params = gin.Params{{Key: "model", Value: "m1"}}
	ModelContractByModel(c)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var element modelcontract.ModelElement
	if err := json.Unmarshal(w.Body.Bytes(), &element); err != nil {
		t.Fatalf("decode element: %v", err)
	}
	if element.Model != "m1" {
		t.Fatalf("model = %q", element.Model)
	}

	c2, w2 := newContractContext(http.MethodGet, "/api/model-contracts/models/nope")
	c2.Params = gin.Params{{Key: "model", Value: "nope"}}
	ModelContractByModel(c2)
	if w2.Code != http.StatusNotFound {
		t.Fatalf("未知模型应 404，实际 %d", w2.Code)
	}
}

func TestModelContractsIgnoresSessionBearer(t *testing.T) {
	gin.SetMode(gin.TestMode)
	snap := fakeContractSnapshot()
	stubContract(t, snap)

	for _, token := range []string{"lda_web-token", "lds_session-ticket"} {
		c, w := newContractContext(http.MethodGet, "/api/model-contracts")
		c.Request.Header.Set("Authorization", "Bearer "+token)
		ModelContracts(c)
		if w.Code != http.StatusOK {
			t.Fatalf("会话类 Bearer %q 不应被当作 API KEY 拒绝，实际 %d body=%s", token, w.Code, w.Body.String())
		}
		var envelope modelcontract.ModelContract
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("decode envelope: %v", err)
		}
		if len(envelope.Models) != 1 || envelope.Models[0].Model != "m1" {
			t.Fatalf("应返回完整公开目录，实际 %+v", envelope.Models)
		}
	}
}

func TestModelContractsInvalidKey401(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stubContract(t, fakeContractSnapshot())

	c, w := newContractContext(http.MethodGet, "/api/model-contracts")
	c.Request.Header.Set("Authorization", "Bearer bad-key")
	ModelContracts(c)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("无效 KEY 应 401，实际 %d body=%s", w.Code, w.Body.String())
	}
	var body struct {
		Code string `json:"error_code"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if body.Code == "" {
		t.Fatalf("401 必须带错误码: %s", w.Body.String())
	}
}

func TestModelContractsFiltersByKey(t *testing.T) {
	gin.SetMode(gin.TestMode)
	snap := fakeContractSnapshot()
	stubContract(t, snap)
	contractAuth = func(string) (*model.APIKey, *model.User, error) {
		return &model.APIKey{ModelsAllowed: model.JSON(`["other"]`)}, &model.User{}, nil
	}

	c, w := newContractContext(http.MethodGet, "/api/model-contracts")
	c.Request.Header.Set("Authorization", "Bearer some-key")
	ModelContracts(c)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var envelope modelcontract.ModelContract
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(envelope.Models) != 0 {
		t.Fatalf("key 白名单应过滤掉 m1，实际 %+v", envelope.Models)
	}
	if got := w.Header().Get("ETag"); got != envelope.ContractHash {
		t.Fatalf("ETag 必须等于过滤后的 contract_hash: %q != %q", got, envelope.ContractHash)
	}
}
