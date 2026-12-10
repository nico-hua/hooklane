package endpoints

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// TestValidTargetURL 验证地址按字符数和 URI 结构进行本地校验，同时允许本地主机及国际化域名。
func TestValidTargetURL(t *testing.T) {
	const base = "https://example.com/"
	longURL := base + strings.Repeat("界", 2048-len(base))
	for _, raw := range []string{
		"http://localhost", "https://127.0.0.1:8080", "HTTPS://Example.com/path?a=b%23c",
		"https://[2001:db8::1]/hook", "https://例子.测试/路径", longURL,
	} {
		if !validTargetURL(raw) {
			t.Errorf("有效 URL 被拒绝，字符数为 %d", len([]rune(raw)))
		}
	}
	for _, raw := range []string{
		"", "ftp://example.com", "/relative", "http:///missing", "https://:443",
		"https://user@example.com/hook", "https://@example.com", "https://example.com/#",
		"https://-bad.example", "https://invalid..example", "https://[localhost]",
		"https://999.0.0.1", "http://2001:db8::1:80", "https://example.com:65536",
		"https://example.com:", "https://example.com/space here", "https://example.com/?x=%xy",
		"https://example.com/\n", longURL + "界",
	} {
		if validTargetURL(raw) {
			t.Errorf("无效 URL 被接受，首字节为 %.64q", raw)
		}
	}
}

// TestParseFields 校验创建与局部更新的区别，以及空描述、原样保存和只读字段的契约。
func TestParseFields(t *testing.T) {
	for _, tc := range []struct {
		body   string
		create bool
		valid  bool
	}{
		{`{"name":"  名称　","target_url":"http://localhost"}`, true, true},
		{`{"name":"n","target_url":"http://localhost","description":" 前后空格 "}`, true, true},
		{`{"description":""}`, false, true},
		{`{"status":"disabled"}`, false, true},
		{`{"name":"n"}`, true, false},
		{`{"name":"n","target_url":"http://localhost","status":"active"}`, true, false},
		{`{}`, false, false},
		{`{"description":null}`, false, false},
		{`{"name":"　 "}`, false, false},
		{`{"status":"pending"}`, false, false},
		{`{"project_id":"x"}`, false, false},
		{`{"NAME":"n"}`, false, false},
		{`{"description":"\u0000"}`, false, false},
		{`{"name":"` + strings.Repeat("界", 101) + `"}`, false, false},
		{`{"description":"` + strings.Repeat("界", 501) + `"}`, false, false},
	} {
		var data map[string]*string
		if err := json.Unmarshal([]byte(tc.body), &data); err != nil {
			t.Fatal(err)
		}
		got, err := parseFields(data, tc.create)
		if !tc.valid {
			if !errors.Is(err, errInput) {
				t.Errorf("%.80s 错误为 %v", tc.body, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%.80s 错误为 %v", tc.body, err)
			continue
		}
		if v := data["name"]; v != nil && (got.name == nil || *got.name != strings.TrimSpace(*v)) {
			t.Error("名称首尾空白未规范化")
		}
		if v := data["description"]; v != nil && (got.description == nil || *got.description != *v) {
			t.Error("描述未保留请求的显式文本")
		}
	}
}
