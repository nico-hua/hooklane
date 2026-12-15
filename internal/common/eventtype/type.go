// Package eventtype 统一事件接入和按类型精确筛选的校验规则。
package eventtype

import (
	"strings"
	"unicode/utf8"
)

// Normalize 去除首尾空白并保留大小写，通配符只对订阅有效。
func Normalize(value string) (string, bool) {
	value = strings.TrimSpace(value)
	return value, value != "" && utf8.ValidString(value) && utf8.RuneCountInString(value) <= 100 && !strings.ContainsAny(value, "*\x00")
}
