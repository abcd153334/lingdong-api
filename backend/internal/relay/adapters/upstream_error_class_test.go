package adapters

import (
	"errors"
	"testing"

	"lingdong-api/internal/relay"
)

// TestQuota400NotCallerParam 锁定余额不足的 400 不能再被归为参数错（否则会短路 failover）。
func TestQuota400NotCallerParam(t *testing.T) {
	cases := []struct {
		name string
		run  func() error
	}{
		{"grsai", func() error { return grsaiHTTPError(400, []byte(`{"error":"insufficient credits"}`)) }},
		{"metaso", func() error { return metasoHTTPError(400, []byte(`{"message":"insufficient credits"}`)) }},
		{"duomi", func() error { return duomiHTTPError(400, []byte(`{"msg":"insufficient credits"}`)) }},
		{"autodl", func() error { return autodlHTTPError(400, []byte(`{"msg":"quota exhausted"}`)) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.run()
			if !relay.IsQuotaError(err) {
				t.Fatalf("应识别为额度错误：%v", err)
			}
			if errors.Is(err, relay.ErrCallerParam) {
				t.Fatal("额度错误不能是 ErrCallerParam")
			}
		})
	}
}
