package projects

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestProjectListPaginationError 验证项目列表沿用共享分页解析后仍公开原有的输入错误。
func TestProjectListPaginationError(t *testing.T) {
	router := gin.New()
	RegisterRoutes(router.Group("/v1"), NewService(nil), slog.New(slog.DiscardHandler))
	rec := httptest.NewRecorder()
	path := "/v1/organisations/00000000-0000-0000-0000-000000000001/projects?limit=101"
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	var result struct{ Code, Message string }
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusBadRequest || result.Code != "invalid_input" || result.Message != errProjectInput.Error() {
		t.Fatalf("项目分页超出上限时返回 %d，响应为 %+v", rec.Code, result)
	}
}
