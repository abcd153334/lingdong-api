package middleware

import (
	"testing"
	"time"
)

func TestRetryAfterSeconds(t *testing.T) {
	cases := []struct {
		unix int64
		want int
	}{
		{0, 60},
		{1, 59},
		{59, 1},
		{60, 60},
		{1798815360, 60},
		{1798815420, 60},
		{1798815421, 59},
	}
	for _, tc := range cases {
		if got := retryAfterSeconds(time.Unix(tc.unix, 0)); got != tc.want {
			t.Fatalf("retryAfterSeconds(%d) = %d, want %d", tc.unix, got, tc.want)
		}
	}
}
