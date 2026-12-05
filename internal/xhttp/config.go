package xhttp

import (
	"fmt"
	"net"
	"net/http"
	"strings"
)

// Config 是 XHTTP 服务端使用的配置子集。
//
// 字段含义与 Xray 的 xhttpSettings 对齐，但这里只保留服务端真正用得到的
// 选项。由于本项目不读取配置文件，所有值都在 main.go 中以结构体字面量写死，
// 修改服务端行为时直接改代码即可。
type Config struct {
	// Host 非空时会校验 HTTP 请求的 Host 头。留空表示不校验。
	Host string

	// Path 是 XHTTP 基础路径。默认 sessionIDPlacement=path 时，
	// 规范化后的路径会带结尾 "/"，例如 "/xhttp/"。
	Path string

	// Mode 指定允许的上传模式：auto / packet-up / stream-up / stream-one。
	// auto 表示三种模式都接受。
	Mode string

	// NoSSE 为 true 时不发送 Content-Type: text/event-stream。
	// 一般情况下应保持 false，利用 SSE 头让反代关闭缓冲。
	NoSSE bool

	// ServerMaxHeaderBytes 是 HTTP 请求头大小上限，默认 8192（与 Xray 一致）。
	ServerMaxHeaderBytes int

	// CloudFrontHost 是 CloudFront 回源时使用的 Host。
	// 用于把下载流量标记为 cloudfront；为空时只按 Host 后缀/Via 头判断。
	CloudFrontHost string

	// EgressIPs 是按 /ip/<num> 选择的本机出口 IPv4 地址（1-based）。
	// 例如服务器有 5 个公网 IP 对应 5 个本机地址时，可以传入 5 个 IPv4。
	// 为空表示不启用按路径选择出口，所有连接使用系统默认出口。
	EgressIPs []string

	// XPaddingBytes 是 padding 长度范围。padding 本身不承载安全属性，
	// 只用于让请求/响应长度不那么固定。
	XPaddingBytes *IntRange

	// 以下是 Xray 的 padding 混淆选项，通常保持零值即可。
	XPaddingObfsMode  bool
	XPaddingKey       string
	XPaddingHeader    string
	XPaddingPlacement string
	XPaddingMethod    string

	// ScMaxEachPostBytes 是单个上传 POST 的最大负载范围。
	// 服务端使用它的 To 作为硬上限，超过时返回 413。
	ScMaxEachPostBytes *IntRange

	// ScMaxBufferedPosts 是每个会话允许缓存的乱序 POST 数，默认 30。
	ScMaxBufferedPosts int64

	// ScStreamUpServerSecs 是 stream-up 上传响应的心跳填充间隔（秒）。
	ScStreamUpServerSecs *IntRange

	// sessionID 与 seq 的放置位置：path / query / header / cookie。
	// 默认都放在 path 中，与 Xray 客户端默认行为一致。
	SessionIDPlacement string
	SessionIDKey       string
	SeqPlacement       string
	SeqKey             string

	// UplinkDataPlacement 指定上传数据放在哪里：auto / body / header / cookie。
	// 默认 auto：三处都接受，并按 header + cookie + body 拼接。
	UplinkDataPlacement string
	UplinkDataKey       string

	// Normalize 之后缓存的值，避免每个请求重复计算。
	path       string
	sessionKey string
	seqKeyName string
	paddingKey string
	paddingHdr string
}

// Normalize 校验配置并补全默认值。
//
// 它必须在 NewListener 之前调用（NewListener 会自动调用一次）。重复调用是
// 幂等的：所有规范化结果都从原始字段重新计算。
func (c *Config) Normalize() error {
	switch c.Mode {
	case "":
		c.Mode = "auto"
	case "auto", "packet-up", "stream-up", "stream-one":
	default:
		return fmt.Errorf("xhttp: 不支持的 mode %q", c.Mode)
	}

	// 路径允许带查询参数（例如 "/xhttp?token=1"）。服务端只使用路径部分，
	// 但保留与 Xray 一致的规范：确保以 "/" 开头，并在 path 放置模式下补
	// 结尾 "/"。
	pathAndQuery := strings.SplitN(c.Path, "?", 2)
	c.path = pathAndQuery[0]
	if c.path == "" || c.path[0] != '/' {
		c.path = "/" + c.path
	}

	switch c.SessionIDPlacement {
	case "":
		c.SessionIDPlacement = "path"
	case "path", "query", "header", "cookie":
	default:
		return fmt.Errorf("xhttp: 不支持的 sessionIDPlacement %q", c.SessionIDPlacement)
	}
	switch c.SeqPlacement {
	case "":
		c.SeqPlacement = "path"
	case "path", "query", "header", "cookie":
	default:
		return fmt.Errorf("xhttp: 不支持的 seqPlacement %q", c.SeqPlacement)
	}
	if c.SessionIDPlacement == "path" || c.SeqPlacement == "path" {
		if !strings.HasSuffix(c.path, "/") {
			c.path += "/"
		}
	}

	switch c.SessionIDPlacement {
	case "query", "cookie":
		if c.SessionIDKey == "" {
			c.SessionIDKey = "x_session"
		}
	case "header":
		if c.SessionIDKey == "" {
			c.SessionIDKey = "X-Session"
		}
	}
	switch c.SeqPlacement {
	case "query", "cookie":
		if c.SeqKey == "" {
			c.SeqKey = "x_seq"
		}
	case "header":
		if c.SeqKey == "" {
			c.SeqKey = "X-Seq"
		}
	}

	if c.XPaddingBytes != nil {
		c.XPaddingBytes.ensureOrder()
		if c.XPaddingBytes.From <= 0 || c.XPaddingBytes.To <= 0 {
			return fmt.Errorf("xhttp: xPaddingBytes 不能为 0 或负数")
		}
	}
	c.paddingKey = c.XPaddingKey
	if c.paddingKey == "" {
		c.paddingKey = "x_padding"
	}
	c.paddingHdr = c.XPaddingHeader
	if c.paddingHdr == "" {
		c.paddingHdr = "X-Padding"
	}
	switch c.XPaddingPlacement {
	case "":
		c.XPaddingPlacement = "queryInHeader"
	case "queryInHeader", "header", "query", "cookie":
	default:
		return fmt.Errorf("xhttp: 不支持的 xPaddingPlacement %q", c.XPaddingPlacement)
	}
	switch c.XPaddingMethod {
	case "":
		c.XPaddingMethod = "repeat-x"
	case "repeat-x", "tokenish":
	default:
		return fmt.Errorf("xhttp: 不支持的 xPaddingMethod %q", c.XPaddingMethod)
	}

	if c.ScMaxEachPostBytes != nil {
		c.ScMaxEachPostBytes.ensureOrder()
		if c.ScMaxEachPostBytes.From <= 0 {
			return fmt.Errorf("xhttp: scMaxEachPostBytes 必须大于 0")
		}
	}
	if c.ScMaxBufferedPosts < 0 {
		return fmt.Errorf("xhttp: scMaxBufferedPosts 不能为负数")
	}
	if c.ScStreamUpServerSecs != nil {
		c.ScStreamUpServerSecs.ensureOrder()
	}

	if c.UplinkDataPlacement == "" {
		c.UplinkDataPlacement = "auto"
	}
	switch c.UplinkDataPlacement {
	case "auto", "body", "header", "cookie":
	default:
		return fmt.Errorf("xhttp: 不支持的 uplinkDataPlacement %q", c.UplinkDataPlacement)
	}
	if c.UplinkDataPlacement != "body" && c.UplinkDataKey == "" {
		switch c.UplinkDataPlacement {
		case "header", "auto":
			c.UplinkDataKey = "X-Data"
		case "cookie":
			c.UplinkDataKey = "x_data"
		}
	}

	if c.ServerMaxHeaderBytes < 0 {
		return fmt.Errorf("xhttp: serverMaxHeaderBytes 不能为负数")
	}
	if c.ServerMaxHeaderBytes == 0 {
		c.ServerMaxHeaderBytes = 8192
	}

	c.sessionKey = c.SessionIDKey
	c.seqKeyName = c.SeqKey
	return nil
}

// NormalizedPath 返回规范化后的基础路径，保证以 "/" 开头。
func (c *Config) NormalizedPath() string { return c.path }

// paddingRange 返回有效的 padding 长度范围。
func (c *Config) paddingRange() *IntRange {
	if c.XPaddingBytes == nil || c.XPaddingBytes.To == 0 {
		return &IntRange{From: 100, To: 1000}
	}
	return c.XPaddingBytes
}

// maxPostBytes 返回有效的单个 POST 上限范围。
func (c *Config) maxPostBytes() *IntRange {
	if c.ScMaxEachPostBytes == nil || c.ScMaxEachPostBytes.To == 0 {
		return &IntRange{From: 1000000, To: 1000000}
	}
	return c.ScMaxEachPostBytes
}

// maxBufferedPosts 返回每个会话缓存乱序 POST 的上限。
func (c *Config) maxBufferedPosts() int {
	if c.ScMaxBufferedPosts <= 0 {
		return 30
	}
	return int(c.ScMaxBufferedPosts)
}

// streamUpServerSecs 返回 stream-up 心跳填充间隔范围。
func (c *Config) streamUpServerSecs() *IntRange {
	if c.ScStreamUpServerSecs == nil || c.ScStreamUpServerSecs.To == 0 {
		return &IntRange{From: 20, To: 80}
	}
	return c.ScStreamUpServerSecs
}

// TrafficSource 判断一次 HTTP 请求来自 CloudFront 还是其它入口（直连/Tunnel）。
//
// CloudFront 默认会把回源请求的 Host 改成源站域名（本项目为
// pr-origin.atticus.eu.org）；同时 CloudFront 会在请求里带 Via 头。
// 两个条件任一命中即标记为 cloudfront，其余标记为 direct。
func (c *Config) TrafficSource(r *http.Request) string {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	host = strings.ToLower(host)
	if c.CloudFrontHost != "" && host == strings.ToLower(c.CloudFrontHost) {
		return "cloudfront"
	}
	if strings.HasSuffix(host, ".cloudfront.net") {
		return "cloudfront"
	}
	if strings.Contains(strings.ToLower(r.Header.Get("Via")), "cloudfront") {
		return "cloudfront"
	}
	return "direct"
}
