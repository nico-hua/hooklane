package httpapi

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/gin-gonic/gin"
)

var errInvalidPage = errors.New("分页参数无效")

// WritePage 把满足筛选条件的总条数写入响应头，响应体保持为当前页的数组。
func WritePage[T any](c *gin.Context, items []T, total int64) {
	c.Header("X-Total-Count", strconv.FormatInt(total, 10))
	c.JSON(http.StatusOK, items)
}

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
