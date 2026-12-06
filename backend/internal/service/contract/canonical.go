package contract

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"lingdong-api/internal/modelcontract"
)

// canonicalEnvelope 是 contract_hash 的输入：只含 schema_version / shapes / models。
// generated_at 与 contract_hash 自身不参与，避免自包含与“每次生成都变”。
type canonicalEnvelope struct {
	SchemaVersion modelcontract.SchemaVersion  `json:"schema_version"`
	Shapes        []modelcontract.ShapeElement `json:"shapes"`
	Models        []modelcontract.ModelElement `json:"models"`
}

// CanonicalHash 计算 envelope 的 canonical hash（sha256:<hex>）。
func CanonicalHash(c *modelcontract.ModelContract) string {
	if c == nil {
		return hashBytes(nil)
	}
	env := canonicalEnvelope{SchemaVersion: c.SchemaVersion, Shapes: c.Shapes, Models: c.Models}
	return hashBytes(canonicalJSON(env))
}

// ElementHash 计算单个模型对象的 canonical hash，用于 model_contracts.contract_hash。
func ElementHash(m modelcontract.ModelElement) string {
	return hashBytes(canonicalJSON(m))
}

func canonicalJSON(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	// 不转义 < > &：canonical 结果必须只取决于数据，不能随文本内容变形。
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil
	}
	return bytes.TrimRight(buf.Bytes(), "\n")
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}
