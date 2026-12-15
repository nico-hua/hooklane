package envconfig

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"

	"github.com/nico-hua/hooklane/internal/queue"
)

// Redis 统一读取 API 状态查询和 Worker 使用的逻辑库，不在配置阶段访问网络。
func Redis() (queue.Config, error) {
	addr := Or("REDIS_ADDR", "localhost:6379")
	if !validRedisAddr(addr) {
		return queue.Config{}, errors.New("REDIS_ADDR 必须包含主机名或 IP 地址及有效端口")
	}
	index, err := strconv.ParseUint(Or("REDIS_DB", "0"), 10, 31)
	if err != nil {
		return queue.Config{}, errors.New("REDIS_DB 必须是非负整数")
	}
	return queue.Config{Addr: addr, Password: os.Getenv("REDIS_PASSWORD"), DB: int(index)}, nil
}

// validRedisAddr 只校验地址格式，不解析 DNS，以便 Redis 暂时不可用时进程仍可启动。
func validRedisAddr(addr string) bool {
	host, rawPort, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return false
	}
	port, err := strconv.ParseUint(rawPort, 10, 16)
	if err != nil || port == 0 {
		return false
	}
	if strings.HasPrefix(addr, "[") {
		ip, err := netip.ParseAddr(host)
		return err == nil && ip.Is6()
	}
	host = strings.TrimSuffix(host, ".")
	if strings.Count(host, ".") == 3 && strings.Trim(host, "0123456789.") == "" {
		ip, err := netip.ParseAddr(host)
		return err == nil && ip.Is4()
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, ch := range label {
			if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_') {
				return false
			}
		}
	}
	return len(host) <= 253
}
