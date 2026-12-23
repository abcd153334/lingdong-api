package webauth

import "testing"

func TestIsToken(t *testing.T) {
	if !IsToken(TokenPrefix + "abc") {
		t.Fatal("lda_ 前缀应被识别为 Web 访问令牌")
	}
	if IsToken("lds_abc") || IsToken("ldc_abc") || IsToken("") {
		t.Fatal("其他前缀不应识别为 Web 访问令牌")
	}
}

func TestPKCES256(t *testing.T) {
	// RFC 7636 附录 B 测试向量。
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	const want = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	if got := pkceS256(verifier); got != want {
		t.Fatalf("PKCE S256 计算错误: got %q want %q", got, want)
	}
}
