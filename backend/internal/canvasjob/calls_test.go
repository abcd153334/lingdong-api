package canvasjob

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// 唯一冲突必须是 PG 23505（含被包装的情况），否则 CreateCall 会把
// 「同项目会话写并发」误报成 500，而不是 409。
func TestIsUniqueViolation(t *testing.T) {
	if !isUniqueViolation(&pgconn.PgError{Code: "23505"}) {
		t.Fatalf("23505 应判定为唯一冲突")
	}
	wrapped := fmt.Errorf("create call: %w", &pgconn.PgError{Code: "23505"})
	if !isUniqueViolation(wrapped) {
		t.Fatalf("被包装的 23505 也应判定为唯一冲突")
	}
	if isUniqueViolation(&pgconn.PgError{Code: "23503"}) {
		t.Fatalf("外键冲突不是唯一冲突")
	}
	if isUniqueViolation(errors.New("boom")) {
		t.Fatalf("普通错误不是唯一冲突")
	}
	if isUniqueViolation(nil) {
		t.Fatalf("nil 不是唯一冲突")
	}
}
