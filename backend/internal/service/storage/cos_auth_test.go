package storage

import "testing"

func TestNewCOSStoreWiresCredentials(t *testing.T) {
	st, err := newCOSStore("cos", map[string]interface{}{
		"region":     "ap-guangzhou",
		"bucket":     "example-bucket",
		"secret_id":  "AKIDtest",
		"secret_key": "secret-test",
	})
	if err != nil {
		t.Fatalf("构建 cos store 失败: %v", err)
	}
	cs, ok := st.(*cosStore)
	if !ok {
		t.Fatalf("类型不符: %T", st)
	}
	cred := cs.client.GetCredential()
	if cred == nil || cred.SecretID != "AKIDtest" || cred.SecretKey != "secret-test" {
		t.Fatalf("COS 客户端未装配签名凭据（会退化为匿名请求）: %+v", cred)
	}
}

func TestGCShapeBlobsAllowsGenerationKey(t *testing.T) {
	sha := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	gen := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	for _, key := range []string{"blobs/" + sha, "blobs/" + sha + "/" + gen} {
		if !gcShapeOK(key) {
			t.Fatalf("受管 blob key 被拒绝: %s", key)
		}
	}
	for _, key := range []string{
		"blobs/" + sha + "/short",
		"blobs/not-a-sha",
	} {
		if gcShapeOK(key) {
			t.Fatalf("非法 blob key 不应放行: %s", key)
		}
	}
}
