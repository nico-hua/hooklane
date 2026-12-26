package endpoints

import (
	"encoding/json"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/net/idna"
)

var hostnameProfile = idna.New(idna.MapForLookup(), idna.BidiRule(), idna.VerifyDNSLength(true))

// fields 区分省略的字段、显式清空的描述和用于关闭限流的零值。
type fields struct {
	name             *string
	targetURL        *string
	description      *string
	status           *string
	rateLimit, burst pgtype.Int4
	maxConcurrency   pgtype.Int4
	breaker          pgtype.Bool
}

// parseFields 校验写入契约，创建时要求名称和地址，由数据库设置初始状态。
func parseFields(input map[string]json.RawMessage, create bool) (fields, error) {
	var result fields
	if len(input) == 0 {
		return fields{}, errInput
	}
	// 旧客户端创建时沿用数据库默认并发上限，局部更新时缺省字段必须保持未设置。
	if create {
		result.maxConcurrency = pgtype.Int4{Int32: 2, Valid: true}
	}
	for key, raw := range input {
		if key == "max_concurrency" {
			n, err := strconv.ParseInt(string(raw), 10, 32)
			if err != nil || n <= 0 {
				return fields{}, errInput
			}
			result.maxConcurrency = pgtype.Int4{Int32: int32(n), Valid: true}
			continue
		}
		if key == "circuit_breaker_enabled" {
			if string(raw) != "true" && string(raw) != "false" {
				return fields{}, errInput
			}
			result.breaker = pgtype.Bool{Bool: string(raw) == "true", Valid: true}
			continue
		}
		if key == "rate_limit" || key == "rate_limit_burst" {
			n, err := strconv.ParseInt(string(raw), 10, 32)
			if err != nil || n < 0 || n > 10000 {
				return fields{}, errInput
			}
			number := pgtype.Int4{Int32: int32(n), Valid: true}
			if key == "rate_limit" {
				result.rateLimit = number
			} else {
				result.burst = number
			}
			continue
		}
		var value *string
		if json.Unmarshal(raw, &value) != nil || value == nil || !utf8.ValidString(*value) || strings.ContainsRune(*value, 0) {
			return fields{}, errInput
		}
		switch key {
		case "name":
			name := strings.TrimSpace(*value)
			if name == "" || utf8.RuneCountInString(name) > 100 {
				return fields{}, errInput
			}
			result.name = &name
		case "target_url":
			if !validTargetURL(*value) {
				return fields{}, errInput
			}
			result.targetURL = value
		case "description":
			if utf8.RuneCountInString(*value) > 500 {
				return fields{}, errInput
			}
			result.description = value
		case "status":
			if create || (*value != "active" && *value != "disabled") {
				return fields{}, errInput
			}
			result.status = value
		default:
			return fields{}, errInput
		}
	}
	if create && (result.name == nil || result.targetURL == nil) {
		return fields{}, errInput
	}
	// 创建时两个限流字段缺省值为零。单字段更新由数据库按锁定行合并后检查，避免读取旧配置。
	if (create || (result.rateLimit.Valid && result.burst.Valid)) && (result.rateLimit.Int32 == 0) != (result.burst.Int32 == 0) {
		return fields{}, errInput
	}
	return result, nil
}

// validTargetURL 仅在本地校验绝对 HTTP(S) 地址、主机和端口，保留用户提交的有效地址原文。
func validTargetURL(raw string) bool {
	if utf8.RuneCountInString(raw) > 2048 || strings.ContainsAny(raw, "#\\<>\"{}|^`") {
		return false
	}
	for _, r := range raw {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Hostname() == "" {
		return false
	}
	if _, err := url.QueryUnescape(u.RawQuery); err != nil {
		return false
	}
	if strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return false
		}
	}
	host := u.Hostname()
	if strings.HasPrefix(u.Host, "[") {
		ip, err := netip.ParseAddr(host)
		return err == nil && ip.Is6()
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Is4()
	}
	ascii, err := hostnameProfile.ToASCII(host)
	if err != nil {
		return false
	}
	// 四段纯数字的地址应通过 IPv4 校验，避免将越界的八位组当作域名。
	ascii = strings.TrimSuffix(ascii, ".")
	if strings.Count(ascii, ".") == 3 && strings.Trim(ascii, "0123456789.") == "" {
		ip, err := netip.ParseAddr(ascii)
		return err == nil && ip.Is4()
	}
	return ascii != ""
}
