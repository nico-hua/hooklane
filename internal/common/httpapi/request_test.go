package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestReadLimitedInput 验证端点的大请求体容量可单独配置，同时旧接口仍拒绝超过 4 KiB 的数据。
func TestReadLimitedInput(t *testing.T) {
	body := `{"target_url":"https://localhost/` + strings.Repeat("界", 1900) + `"}`
	// 每次解析使用独立的请求体，避免读取到上一次解析后的 EOF。
	newRequest := func() *gin.Context {
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		return ctx
	}
	var result map[string]string
	if ReadInput(newRequest(), &result) {
		t.Fatal("默认解码器应拒绝超过 4 KiB 的正文")
	}
	if !ReadLimitedInput(newRequest(), &result, 32<<10) || result["target_url"] == "" {
		t.Fatal("自定义上限未能接受合法多字节文本")
	}
}
