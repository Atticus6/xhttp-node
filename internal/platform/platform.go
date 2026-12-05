// Package platform 从常见容器/PaaS 环境变量中检测公网域名。
package platform

import (
	"net"
	"net/url"
	"os"
	"strings"
)

// DetectHosts 返回平台分配的公网主机名。
//
// 优先使用 PUBLIC_HOSTS / PUBLIC_HOST，其次 Northflank NF_HOSTS，
// 最后是 Railway、Render、Koyeb、Zeabur、Fly 等平台变量。
// 返回的地址已经去掉协议、路径、端口和结尾点，只保留主机名。
func DetectHosts() []string {
	if raw := strings.TrimSpace(os.Getenv("PUBLIC_HOSTS")); raw != "" {
		return normalizeHosts(strings.Split(raw, ","))
	}
	if raw := strings.TrimSpace(os.Getenv("PUBLIC_HOST")); raw != "" {
		return normalizeHosts([]string{raw})
	}
	if raw := strings.TrimSpace(os.Getenv("NF_HOSTS")); raw != "" {
		return normalizeHosts(strings.Fields(strings.ReplaceAll(raw, ",", " ")))
	}

	// 只使用稳定的公网地址；不使用单次部署地址。
	candidates := []string{
		os.Getenv("RAILWAY_PUBLIC_DOMAIN"),
		os.Getenv("RENDER_EXTERNAL_HOSTNAME"),
		os.Getenv("RENDER_EXTERNAL_URL"),
		os.Getenv("KOYEB_PUBLIC_DOMAIN"),
		os.Getenv("ZEABUR_WEB_URL"),
		os.Getenv("SERVICE_URL"),
		os.Getenv("PUBLIC_URL"),
	}
	if app := strings.TrimSpace(os.Getenv("FLY_APP_NAME")); app != "" {
		candidates = append(candidates, app+".fly.dev")
	}
	return normalizeHosts(candidates)
}

func normalizeHosts(values []string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, len(values))
	for _, raw := range values {
		host := normalizeHost(raw)
		if host == "" || seen[host] {
			continue
		}
		seen[host] = true
		out = append(out, host)
	}
	return out
}

func normalizeHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return ""
		}
		raw = u.Host
	}
	if i := strings.IndexAny(raw, "/?#"); i >= 0 {
		raw = raw[:i]
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		raw = host
	}
	raw = strings.Trim(raw, "[]")
	raw = strings.TrimSuffix(raw, ".")
	return strings.ToLower(raw)
}
