package users

import (
	"strings"
	"testing"
)

// TestNormalizeEmail 验证邮箱标准化、纯地址要求及注册、登录和邀请共用的字节上限。
func TestNormalizeEmail(t *testing.T) {
	maxEmail := strings.Repeat("a", 64) + "@" + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 61)
	for _, tc := range []struct{ raw, want string }{
		{"　Alice+Test@Example.COM\t", "alice+test@example.com"},
		{maxEmail, maxEmail},
		{maxEmail + "e", ""},
		{"Alice <alice@example.com>", ""},
		{"<alice@example.com>", ""},
		{"alice@example.com, bob@example.com", ""},
		{"\t ", ""},
	} {
		got, err := NormalizeEmail(tc.raw)
		if got != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("NormalizeEmail(%q) 得到 %q，错误为 %v，期望 %q", tc.raw, got, err, tc.want)
		}
	}
}
