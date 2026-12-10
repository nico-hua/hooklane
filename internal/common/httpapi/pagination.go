package httpapi

import (
	"errors"
	"net/url"
	"strconv"
)

var errInvalidPage = errors.New("分页参数无效")

// ParsePage 解析 limit 和 offset，默认每页 50 条，最多 100 条，并拒绝重复或溢出的参数。
func ParsePage(rawQuery string) (int32, int64, error) {
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return 0, 0, errInvalidPage
	}
	limit, err := pageNumber(query, "limit", 50)
	if err != nil || limit < 1 || limit > 100 {
		return 0, 0, errInvalidPage
	}
	offset, err := pageNumber(query, "offset", 0)
	return int32(limit), offset, err
}

// pageNumber 读取单个非负十进制分页参数，仅当参数缺失时使用默认值。
func pageNumber(query url.Values, key string, fallback int64) (int64, error) {
	values, exists := query[key]
	if !exists {
		return fallback, nil
	}
	if len(values) != 1 {
		return 0, errInvalidPage
	}
	n, err := strconv.ParseInt(values[0], 10, 64)
	if err != nil || n < 0 {
		return 0, errInvalidPage
	}
	return n, nil
}
