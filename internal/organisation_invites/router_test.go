package organisationinvites

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestInviteRejectsSenderField 验证邀请请求只能传入目标邮箱，提交发起人字段时返回稳定的输入错误。
func TestInviteRejectsSenderField(t *testing.T) {
	router := gin.New()
	RegisterRoutes(router.Group("/v1"), NewService(nil), slog.New(slog.DiscardHandler))
	rec := httptest.NewRecorder()
	path := "/v1/organisations/00000000-0000-0000-0000-000000000001/invites"
	body := strings.NewReader(`{"email":"member@example.com","inviter_id":"00000000-0000-0000-0000-000000000002"}`)
	req := httptest.NewRequest(http.MethodPost, path, body)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	var result struct{ Code, Message string }
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusBadRequest || result.Code != "invalid_input" || result.Message != "组织名称或邮箱格式不合法" {
		t.Fatalf("包含发起人字段时返回 %d，响应为 %+v", rec.Code, result)
	}
}
