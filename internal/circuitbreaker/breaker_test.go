package circuitbreaker

import (
	"testing"
	"time"
)

// TestValidate 验证配置边界，防止无界扫描、精度丢失和永远无法触发的阈值。
func TestValidate(t *testing.T) {
	valid := Config{Window: time.Minute, MinRequests: 20, FailureThreshold: 50, OpenDuration: 30 * time.Second, ProbeLease: 20 * time.Second}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"fraction", "window", "minimum", "maximum", "threshold", "zero", "cooldown", "probe"} {
		c := valid
		switch field {
		case "fraction":
			c.Window = 1500 * time.Millisecond
		case "window":
			c.Window = time.Hour + time.Second
		case "minimum":
			c.MinRequests = 0
		case "maximum":
			c.MinRequests = 1000001
		case "threshold":
			c.FailureThreshold = 101
		case "zero":
			c.FailureThreshold = 0
		case "cooldown":
			c.OpenDuration = 999 * time.Microsecond
		case "probe":
			c.ProbeLease = 0
		}
		if c.Validate() == nil {
			t.Errorf("未拒绝 %s", field)
		}
	}
}

// TestUnavailable 缺少连接时不授予执行资格，也不能把故障报告为正常。
func TestUnavailable(t *testing.T) {
	var b *Breaker
	if p, err := b.Allow(t.Context(), "a"); err == nil || p.Allowed() {
		t.Fatal("缺少熔断连接仍放行")
	}
	if _, err := (Reader{}).Status(t.Context(), "a"); err == nil {
		t.Fatal("缺少熔断连接仍返回状态")
	}
}
