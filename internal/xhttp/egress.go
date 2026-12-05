package xhttp

import (
	"net"
	"strconv"
	"strings"
)

// requestPath 是 XHTTP 请求路径的解析结果。
type requestPath struct {
	Effective   string
	Egress      net.IP
	EgressIndex int
	NodeID      string
}

// matchRequestPath 保留给测试/调用方使用，只返回出口信息。
func (c *Config) matchRequestPath(path string) (effectivePath string, egress net.IP, ok bool) {
	r, ok := c.resolveRequestPath(path)
	return r.Effective, r.Egress, ok
}

// resolveRequestPath 判断请求路径是否属于 XHTTP，并返回：
//   - Effective：去掉动态前缀后的路径，供 session/seq 解析；
//   - Egress：/ip/<num> 对应的本机出口，nil 表示默认出口；
//   - NodeID：/node/<id> 指定的子节点，空表示直连；
//   - ok：是否为合法 XHTTP 路径。
//
// 支持：
//  1. 固定路径 /xhttp/...，以及 /xhttp/ip/<num>/...；
//  2. 每用户动态路径 /<uuid>/ip/<num>/...；
//  3. 子节点路径 /<uuid>/node/<nodeID>/...。
//
// 动态路径里的 uuid/num/nodeID 不匹配时仍接受请求，但对应字段为空，
// 由 VLESS 层继续校验 UUID，目标拨号回退默认直连。
func (c *Config) resolveRequestPath(path string) (requestPath, bool) {
	base := c.NormalizedPath()
	if strings.HasPrefix(path, base) {
		ip, effective := c.egressFromPath(path)
		return requestPath{Effective: effective, Egress: ip, EgressIndex: c.staticEgressIndex(path)}, true
	}

	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 3 || !isUUIDPathSegment(parts[0]) {
		return requestPath{}, false
	}
	rest := strings.Join(parts[3:], "/")
	switch parts[1] {
	case "ip":
		index, err := strconv.Atoi(parts[2])
		var ip net.IP
		if err == nil {
			ip = c.egressIP(index)
		}
		return requestPath{Effective: base + rest, Egress: ip, EgressIndex: index}, true
	case "node":
		nodeID := ""
		if isNodeID(parts[2]) {
			nodeID = parts[2]
		}
		return requestPath{Effective: base + rest, NodeID: nodeID}, true
	default:
		return requestPath{}, false
	}
}

// egressFromPath 解析固定路径里的可选出口标记：
//
//	/xhttp/ip/2/<session>
//	/xhttp/ip/2/<session>/<seq>
//	/xhttp/ip/2                  （stream-one）
//
// 即使 num 不存在或非法，也会移除该前缀并把 egress 设为 nil，
// 这样客户端仍然可以走默认出口，而不是把 "ip"/"num" 误当成会话 ID。
func (c *Config) egressFromPath(path string) (net.IP, string) {
	if len(c.EgressIPs) == 0 {
		return nil, path
	}
	base := c.NormalizedPath()
	if !strings.HasPrefix(path, base) {
		return nil, path
	}
	rest := strings.TrimPrefix(path, base)
	segments := strings.Split(rest, "/")
	if len(segments) < 2 || segments[0] != "ip" {
		return nil, path
	}

	effectivePath := base + strings.Join(segments[2:], "/")
	index, err := strconv.Atoi(segments[1])
	if err != nil {
		return nil, effectivePath
	}
	return c.egressIP(index), effectivePath
}

// egressIP 返回 1-based 出口编号对应的本机 IP；不存在/非法返回 nil。
func (c *Config) egressIP(index int) net.IP {
	if index < 1 || index > len(c.EgressIPs) {
		return nil
	}
	ip := net.ParseIP(strings.TrimSpace(c.EgressIPs[index-1]))
	if ip == nil || ip.IsUnspecified() {
		return nil
	}
	return ip
}

// isUUIDPathSegment 做轻量 UUID 格式校验，避免把普通路径误判成 XHTTP。
func isUUIDPathSegment(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if s[i] != '-' {
				return false
			}
			continue
		}
		c := s[i]
		if !(c >= '0' && c <= '9') && !(c >= 'a' && c <= 'f') && !(c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

// isNodeID 限制子节点 ID 的字符集，避免把异常路径当成节点选择。
func isNodeID(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// staticEgressIndex 解析固定路径 /xhttp/ip/<num>/... 的出口编号。
func (c *Config) staticEgressIndex(path string) int {
	base := c.NormalizedPath()
	if !strings.HasPrefix(path, base) {
		return 0
	}
	segments := strings.Split(strings.TrimPrefix(path, base), "/")
	if len(segments) < 2 || segments[0] != "ip" {
		return 0
	}
	index, err := strconv.Atoi(segments[1])
	if err != nil || index < 1 || index > len(c.EgressIPs) {
		return 0
	}
	return index
}
