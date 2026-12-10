package organisations

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

// TestCreateRejectsInvalidText 验证 PostgreSQL 无法保存的非 UTF-8 字节和空字符在开始事务前返回输入错误。
func TestCreateRejectsInvalidText(t *testing.T) {
	service := NewService(nil)
	for _, name := range []string{"组\x00织", "组\xff织"} {
		_, err := service.Create(t.Context(), pgtype.UUID{}, name)
		if !errors.Is(err, ErrInvalidInput) {
			t.Errorf("Create(%q) 返回 %v，期望 ErrInvalidInput", name, err)
		}
	}
}
