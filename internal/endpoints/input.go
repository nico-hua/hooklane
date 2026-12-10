package endpoints

import (
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

var hostnameProfile = idna.New(idna.MapForLookup(), idna.BidiRule(), idna.VerifyDNSLength(true))

// fields 以指针区分省略的字段和调用者指定的空描述。
type fields struct {
	name        *string
	targetURL   *string
	description *string
	status      *string
}

// parseFields 校验写入契约，创建时要求名称和地址，由数据库设置初始状态。
func parseFields(input map[string]*string, create bool) (fields, error) {
	var result fields
	if len(input) == 0 {
		return fields{}, errInput
	}
	for key, value := range input {
		if value == nil || !utf8.ValidString(*value) || strings.ContainsRune(*value, 0) {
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
