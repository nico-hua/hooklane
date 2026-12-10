package projects

import (
	"errors"
	"math"
	"net/url"
	"testing"
)

// TestPageNumber 验证只有缺失参数才使用默认值，并防止重复参数或整数溢出被当作有效偏移量。
func TestPageNumber(t *testing.T) {
	for _, tc := range []struct {
		name  string
		query url.Values
		want  int64
		err   error
	}{
		{name: "参数缺失", want: 50},
		{name: "显式为零", query: url.Values{"offset": {"0"}}, want: 0},
		{name: "超过32位", query: url.Values{"offset": {"4294967296"}}, want: 4294967296},
		{name: "64位上限", query: url.Values{"offset": {"9223372036854775807"}}, want: math.MaxInt64},
		{name: "64位溢出", query: url.Values{"offset": {"9223372036854775808"}}, err: errProjectInput},
		{name: "空值", query: url.Values{"offset": {""}}, err: errProjectInput},
		{name: "重复值", query: url.Values{"offset": {"3", "3"}}, err: errProjectInput},
	} {
		// 每个子用例独立校验参数值与返回的业务错误。
		t.Run(tc.name, func(t *testing.T) {
			got, err := pageNumber(tc.query, "offset", 50)
			if got != tc.want || !errors.Is(err, tc.err) {
				t.Fatalf("偏移量为 %d，错误为 %v，期望 %d 和 %v", got, err, tc.want, tc.err)
			}
		})
	}
}
