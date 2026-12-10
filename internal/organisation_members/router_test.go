package organisationmembers

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestRemoveMemberInvalidTarget 验证成员路由把格式错误的目标标识映射为与不可见资源一致的响应。
func TestRemoveMemberInvalidTarget(t *testing.T) {
	router := gin.New()
	RegisterRoutes(router.Group("/v1"), NewService(nil), slog.New(slog.DiscardHandler))
	rec := httptest.NewRecorder()
	path := "/v1/organisations/00000000-0000-0000-0000-000000000001/members/invalid"
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, path, nil))
	var result struct{ Code, Message string }
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusNotFound || result.Code != "not_found" || result.Message != "请求的资源不存在" {
		t.Fatalf("移除目标标识无效时返回 %d，响应为 %+v", rec.Code, result)
	}
}
