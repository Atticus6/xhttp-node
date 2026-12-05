package xhttp

import (
	"net/http"
	"net/url"
	"strings"
)

const paddingMethodRepeatX = "repeat-x"
const paddingMethodTokenish = "tokenish"

// paddingLength 在配置的范围内随机取一个 padding 长度。
func (c *Config) paddingLength() int {
	return int(c.paddingRange().random())
}

// generatePadding 生成长度为 length 的 padding 字符串。
//
// 使用 'X' 是因为它在 HPACK/QPACK 的 Huffman 表中恰好占 8 bit，
// 因此即使客户端/中间设备使用 Huffman 压缩，长度也不会缩水（Xray 亦如此）。
func generatePadding(length int) string {
	if length <= 0 {
		return ""
	}
	return strings.Repeat("X", length)
}

// extractPadding 从请求中提取 padding 值。
//
// 兼容两种格式：
//
//  1. 当前 Xray 默认格式：Referer 是一个 URL，查询参数 x_padding 里放 padding；
//     如果请求没有 Referer，则退回到直接读 URL 的 x_padding 查询参数。
//  2. 旧版 Xray 格式：独立的 X-Padding 请求头。
//
// 另外，开启 xPaddingObfsMode 时按配置的位置（cookie/header/query/
// queryInHeader）读取。
func (c *Config) extractPadding(r *http.Request) (string, bool) {
	if c.XPaddingObfsMode {
		if cookie, err := r.Cookie(c.XPaddingKey); err == nil && cookie.Value != "" {
			return cookie.Value, true
		}
		if v := r.Header.Get(c.XPaddingHeader); v != "" {
			if c.XPaddingPlacement == "header" {
				return v, true
			}
			if u, err := url.Parse(v); err == nil {
				if pv := u.Query().Get(c.XPaddingKey); pv != "" {
					return pv, true
				}
			}
		}
		if v := r.URL.Query().Get(c.XPaddingKey); v != "" {
			return v, true
		}
		return "", false
	}

	if ref := r.Header.Get("Referer"); ref != "" {
		if u, err := url.Parse(ref); err == nil {
			if v := u.Query().Get("x_padding"); v != "" {
				return v, true
			}
		}
	} else if v := r.URL.Query().Get("x_padding"); v != "" {
		return v, true
	}

	// 兼容旧版 Xray 客户端。
	if v := r.Header.Get("X-Padding"); v != "" {
		return v, true
	}
	return "", false
}

// paddingAcceptable 判断请求是否可以通过。
//
// 兼容策略：
//   - 完全没带 padding：放行，兼容尚未实现 padding 的旧客户端；
//   - 带了 padding：按配置的长度范围严格校验（与 Xray 一致）。
//
// tokenish 模式的精确长度需要完整 HPACK Huffman 表才能计算。合法 tokenish
// 的原始长度约为目标长度的 1.25 倍，因此这里接受一个较宽的区间；对于一个
// 只用于伪装、不承载安全属性的字段来说，这已经足够。
func (c *Config) paddingAcceptable(r *http.Request) bool {
	value, ok := c.extractPadding(r)
	if !ok {
		return true
	}
	rng := c.paddingRange()
	switch c.XPaddingMethod {
	case paddingMethodTokenish:
		n := len(value)
		return n >= int(rng.From)*4/5 && n <= int(rng.To)*5/4+8
	case paddingMethodRepeatX:
		n := len(value)
		return n >= int(rng.From) && n <= int(rng.To)
	default:
		n := len(value)
		return n >= int(rng.From) && n <= int(rng.To)
	}
}

// addResponsePadding 给响应加上随机 padding。
//
// 默认写在 X-Padding 响应头里（与 Xray 非混淆模式一致）；开启
// xPaddingObfsMode 后按配置的位置写入。客户端不会校验这些内容，
// 它主要用于让响应头长度不固定。
func (c *Config) addResponsePadding(h http.Header, length int) {
	value := generatePadding(length)
	if !c.XPaddingObfsMode {
		h.Set("X-Padding", value)
		return
	}
	switch c.XPaddingPlacement {
	case "header":
		h.Set(c.XPaddingHeader, value)
	case "queryInHeader":
		h.Set(c.XPaddingHeader, "?"+c.XPaddingKey+"="+value)
	case "cookie":
		h.Add("Set-Cookie", (&http.Cookie{Name: c.XPaddingKey, Value: value, Path: "/"}).String())
	}
}

// writeCORSHeaders 写入浏览器 dialer 需要的 CORS 响应头。
//
// 即使不打算让浏览器直接连接，保留这些头也不会影响 Xray/Go 客户端；
// 它们主要用于 OPTIONS 预检以及 Cookie 放置方式。
func (c *Config) writeCORSHeaders(w http.ResponseWriter, r *http.Request) {
	if origin := r.Header.Get("Origin"); origin != "" {
		w.Header().Set("Access-Control-Allow-Origin", origin)
	} else {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}
	if c.SessionIDPlacement == "cookie" || c.SeqPlacement == "cookie" ||
		c.XPaddingPlacement == "cookie" || c.UplinkDataPlacement == "cookie" {
		w.Header().Set("Access-Control-Allow-Credentials", "true")
	}
	if r.Method == http.MethodOptions {
		if m := r.Header.Get("Access-Control-Request-Method"); m != "" {
			w.Header().Set("Access-Control-Allow-Methods", m)
		} else {
			w.Header().Set("Access-Control-Allow-Methods", "*")
		}
		if h := r.Header.Get("Access-Control-Request-Headers"); h != "" {
			w.Header().Set("Access-Control-Allow-Headers", h)
		} else {
			w.Header().Set("Access-Control-Allow-Headers", "*")
		}
	}
}

// validHost 复刻 Xray 的 internet.IsValidHTTPHost 行为：
//   - 请求 Host 带端口时，只比较主机名；
//   - 不带端口时做大小写不敏感的完整比较。
func validHost(requestHost, configHost string) bool {
	r := strings.ToLower(requestHost)
	c := strings.ToLower(configHost)
	if strings.Contains(r, ":") {
		host, _, err := splitHostPort(r)
		if err != nil {
			return false
		}
		return host == c
	}
	return r == c
}

// splitHostPort 借助 url.Parse 处理 IPv6 方括号等格式。
func splitHostPort(s string) (string, string, error) {
	u, err := url.Parse("//" + s)
	if err != nil {
		return "", "", err
	}
	return u.Hostname(), u.Port(), nil
}
