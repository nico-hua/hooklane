package metrics

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestAPIMiddleware 检查并发请求、鉴权中止和未匹配路径只产生固定维度的标签。
func TestAPIMiddleware(t *testing.T) {
	m := NewAPI()
	router := gin.New()
	router.Use(m.Middleware)
	router.GET("/metrics", gin.WrapH(m.Handler()))
	// 模拟请求到达鉴权中间件后被拒，最终响应码仍应计入对应模板。
	router.GET("/events/:id", func(c *gin.Context) {
		c.AbortWithStatus(401)
	})

	var wg sync.WaitGroup
	for i := range 32 {
		// 所有请求共用同一套路由和注册表，路径与自定义方法特意使用不同值。
		wg.Go(func() {
			path := fmt.Sprintf("/events/private-%d?key=private-%d", i, i)
			router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", path, nil))
			router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(fmt.Sprintf("CUSTOM%d", i), "/missing"+path, nil))
			m.RecordEvent(i%2 == 0)
		})
	}
	wg.Wait()
	for range 2 {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
		if rec.Code != 200 {
			t.Fatalf("抓取返回 %d", rec.Code)
		}
		body := rec.Body.String()
		for _, line := range []string{
			`hooklane_http_requests_total{method="GET",route="/events/:id",status="401"} 32`,
			`hooklane_http_requests_total{method="OTHER",route="unmatched",status="404"} 32`,
			`hooklane_http_request_duration_seconds_count{method="GET",route="/events/:id"} 32`,
			`hooklane_events_total 16`, `hooklane_event_duplicates_total 16`,
		} {
			if !strings.Contains(body, "\n"+line+"\n") {
				t.Errorf("未找到预期指标 %s", line)
			}
		}
		for _, forbidden := range []string{"private-", "CUSTOM", "/missing", "/metrics"} {
			if strings.Contains(body, forbidden) {
				t.Errorf("抓取结果中出现了 %q", forbidden)
			}
		}
	}
}

// TestAPIRegistries 验证多个服务实例可以分别注册同名指标，且计数互不影响。
func TestAPIRegistries(t *testing.T) {
	first, second := NewAPI(), NewAPI()
	first.RecordEvent(true)
	rec := httptest.NewRecorder()
	second.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "\nhooklane_events_total 0\n") {
		t.Fatal("第二个实例应从零开始计数")
	}
}
