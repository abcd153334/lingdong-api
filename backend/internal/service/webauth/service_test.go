package webauth

import "testing"

func TestIsToken(t *testing.T) {
	if !IsToken("lda_abc") {
		t.Fatal("lda_ 前缀应被识别")
	}
	if IsToken("lds_abc") || IsToken("ldc_abc") || IsToken("") {
		t.Fatal("其他前缀不应识别为 Web 令牌")
	}
}
