package apidoc

import "testing"

// TestNoDuplicateEndpointDocs 保证按协议域拆分的字段契约表合并后没有 Kind 被静默覆盖。
func TestNoDuplicateEndpointDocs(t *testing.T) {
	groups := []map[Kind]EndpointDoc{
		endpointDocsLLM,
		endpointDocsMediaFiles,
		endpointDocsTasks,
		endpointDocsMeta,
	}
	sum := 0
	for _, g := range groups {
		sum += len(g)
	}
	if len(endpointDocs) != sum {
		t.Fatalf("endpointDocs 合并存在重复 Kind：合并后 %d，分组之和 %d", len(endpointDocs), sum)
	}
}
