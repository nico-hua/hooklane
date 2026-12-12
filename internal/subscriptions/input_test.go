package subscriptions

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

// TestParseChanges 验证事件类型的规范化、通配规则以及创建和补丁的字段边界。
func TestParseChanges(t *testing.T) {
	for _, tc := range []struct {
		body       string
		create     bool
		wantTypes  []string
		wantStatus string
	}{
		{`{"event_types":[" 订单.创建　","Order.Paid","order.paid"]}`, true, []string{"订单.创建", "Order.Paid", "order.paid"}, ""},
		{`{"event_types":[" * "]}`, true, []string{"*"}, ""},
		{`{"status":"disabled"}`, false, nil, "disabled"},
		{`{"status":"active","event_types":["a","b"]}`, false, []string{"a", "b"}, "active"},
	} {
		var body map[string]json.RawMessage
		if err := json.Unmarshal([]byte(tc.body), &body); err != nil {
			t.Fatal(err)
		}
		got, err := parseChanges(body, tc.create)
		if err != nil || got.status != tc.wantStatus || !slices.Equal(got.eventTypes, tc.wantTypes) ||
			(tc.wantTypes == nil && got.eventTypes != nil) {
			t.Errorf("%s 解析为 %+v，错误为 %v", tc.body, got, err)
		}
	}
}

// TestRejectInvalidChanges 防止空值、重复标签、局部通配符和只读字段绕过订阅校验。
func TestRejectInvalidChanges(t *testing.T) {
	for _, raw := range []string{
		`{}`, `{"event_types":[]}`, `{"event_types":null}`, `{"event_types":[null]}`,
		`{"event_types":["a",42]}`, `{"event_types":["　"]}`, `{"event_types":["a"," a "]}`,
		`{"event_types":["a\u0000b"]}`, `{"event_types":["order.*"]}`, `{"event_types":["a","*"]}`,
		`{"event_types":["a"],"endpoint_id":"other"}`, `{"status":null}`, `{"status":""}`,
	} {
		var body map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			t.Fatal(err)
		}
		for _, create := range []bool{true, false} {
			if _, err := parseChanges(body, create); !errors.Is(err, errInput) {
				t.Errorf("create=%t，%s 应返回输入错误，实际为 %v", create, raw, err)
			}
		}
	}
}
