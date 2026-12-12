package dispatcher

import (
	"context"
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

var errBlocked = errors.New("拒绝投递目标")

// 全局单播判定仍会接受部分特殊地址，额外排除 IANA 特殊用途网段及云平台保留地址。
var specialNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.31.196.0/24"),
	netip.MustParsePrefix("192.52.193.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("192.175.48.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("2620:4f:8000::/48"),
	netip.MustParsePrefix("3fff::/20"),
}

var globalIPv6 = netip.MustParsePrefix("2000::/3")

// publicIP 统一检查 IPv4 和映射地址，IPv6 仅接受普通公网单播前缀，拒绝本地作用域及地址转换前缀。
func publicIP(ip netip.Addr) bool {
	if ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || (ip.Is6() && !globalIPv6.Contains(ip)) {
		return false
	}
	for _, subnet := range specialNetworks {
		if subnet.Contains(ip) {
			return false
		}
	}
	return true
}

// resolve 在每次发送前核验快照，解析结果中只要有一个非公网地址就拒绝整个请求。
func (d *Dispatcher) resolve(ctx context.Context, u *url.URL) (netip.Addr, error) {
	host := u.Hostname()
	if (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || host == "" || u.Fragment != "" {
		return netip.Addr{}, errBlocked
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return netip.Addr{}, errBlocked
		}
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if !publicIP(ip) {
			return netip.Addr{}, errBlocked
		}
		return ip.Unmap(), nil
	}
	ascii, err := idna.Lookup.ToASCII(host)
	if err != nil || strings.EqualFold(strings.TrimSuffix(ascii, "."), "localhost") {
		return netip.Addr{}, errBlocked
	}
	ips, err := d.lookup(ctx, "ip", ascii)
	if err != nil {
		return netip.Addr{}, err
	}
	if len(ips) == 0 {
		return netip.Addr{}, errBlocked
	}
	for _, ip := range ips {
		if !publicIP(ip) {
			return netip.Addr{}, errBlocked
		}
	}
	return ips[0].Unmap(), nil
}
