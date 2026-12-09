package health

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

type probeDB struct {
	ctx           context.Context
	sql           string
	value         int
	err           error
	waitForCancel bool
}

// QueryRow 记录查询及其上下文，返回可控的单行结果。
func (db *probeDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	db.ctx = ctx
	db.sql = sql
	return db
}

// Scan 模拟实际读取查询结果时的取消、数据库故障或返回值。
func (db *probeDB) Scan(dest ...any) error {
	if db.waitForCancel {
		<-db.ctx.Done()
	}
	if err := db.ctx.Err(); err != nil {
		return err
	}
	*dest[0].(*int) = db.value
	return db.err
}

// TestReadyRequestDeadline 验证慢查询受请求自身较短的期限约束，超时后返回 503。
func TestReadyRequestDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	db := &probeDB{waitForCancel: true}
	router := gin.New()
	RegisterRoutes(router, db, slog.New(slog.DiscardHandler))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/readyz", nil))
	parentDeadline, _ := ctx.Deadline()
	queryDeadline, ok := db.ctx.Deadline()
	if !ok || !queryDeadline.Equal(parentDeadline) {
		t.Fatal("查询没有继承请求的较短期限")
	}
	if rec.Code != http.StatusServiceUnavailable || !errors.Is(db.ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("超时请求状态码 = %d，上下文错误 = %v", rec.Code, db.ctx.Err())
	}
}

// TestHealthRoutes 验证存活检查独立于数据库，就绪检查执行查询并继承请求的期限和取消信号。
func TestHealthRoutes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		path   string
		value  int
		err    error
		cancel bool
		want   int
	}{
		{"存活", "/livez", 0, nil, false, 200},
		{"就绪", "/readyz", 1, nil, false, 200},
		{"查询失败", "/readyz", 0, errors.New("模拟数据库故障"), false, 503},
		{"结果异常", "/readyz", 2, nil, false, 503},
		{"请求取消", "/readyz", 1, nil, true, 503},
	} {
		// 每个子用例使用独立路由和数据库替身。
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			db := &probeDB{value: tc.value, err: tc.err}
			router := gin.New()
			RegisterRoutes(router, db, slog.New(slog.DiscardHandler))
			rec := httptest.NewRecorder()
			start := time.Now()
			router.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, tc.path, nil))
			if rec.Code != tc.want {
				t.Fatalf("HTTP 状态码 = %d，期望 %d", rec.Code, tc.want)
			}
			if tc.want == 503 && rec.Body.String() != `{"code":"database_unavailable"}` {
				t.Fatal("就绪检查失败响应格式发生变化")
			}
			if tc.path == "/livez" {
				if db.ctx != nil {
					t.Fatal("存活检查访问了数据库")
				}
				return
			}
			if db.sql != "SELECT 1" {
				t.Fatalf("就绪查询 = %q", db.sql)
			}
			deadline, ok := db.ctx.Deadline()
			if !ok || !deadline.After(start) || deadline.After(time.Now().Add(2*time.Second)) {
				t.Fatal("就绪查询缺少预期的短超时")
			}
		})
	}
}
