package apikeys

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestKeyEncoding 验证生成的公开前缀和秘密长度，以及严格的无填充编码规则。
func TestKeyEncoding(t *testing.T) {
	prefix, raw, err := generateKey()
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := parsePrefix(raw); !ok || got != prefix || !strings.HasPrefix(prefix, "hlk_") ||
		len(prefix) != 20 || len(raw) != 64 || raw[20] != '.' {
		t.Fatal("生成的密钥格式不符合约定")
	}
	for i, invalid := range []string{
		"", prefix, "HLK_" + raw[4:], raw[1:], raw + "=", raw[:63],
		"hlk_+" + raw[5:], prefix + "./" + raw[22:], raw[:63] + ".",
		raw[:63] + "\n", raw[:63] + "B",
	} {
		if _, ok := parsePrefix(invalid); ok {
			t.Fatalf("未拒绝第 %d 个非法编码", i+1)
		}
	}
}

// TestRequireAPIKeyHeaders 验证错误方案和多重认证头在查询数据库前被拒绝，响应和日志不泄露凭据。
func TestRequireAPIKeyHeaders(t *testing.T) {
	_, raw, err := generateKey()
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	router := gin.New()
	router.POST("/events", NewService(nil).RequireAPIKey(logger))
	bearer := "Bearer " + raw
	for _, values := range [][]string{nil, {"Basic " + raw}, {bearer, bearer}, {bearer + ", " + bearer}} {
		req := httptest.NewRequest(http.MethodPost, "/events", nil)
		req.Header["Authorization"] = values
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "invalid_api_key") {
			t.Fatal("缺失或非法认证头必须返回统一的 401")
		}
		for _, sensitive := range []string{raw, digest(raw), "Authorization"} {
			if strings.Contains(logs.String(), sensitive) || strings.Contains(rec.Body.String(), sensitive) {
				t.Fatal("认证失败时泄露了凭据信息")
			}
		}
	}
}
