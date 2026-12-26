package tgproxy

import (
	_ "embed"
	"encoding/json"
	"strings"
)

// pageScriptTemplate 是下发给 Telegram 客户端的代理桥接页面脚本模板。
// 模板中的 __NONCE__、__ORIGIN__、__BOOTSTRAP__ 会在每次请求时替换。
//
//go:embed page.js
var pageScriptTemplate string

// renderPage 渲染 bridge 页面 HTML，并把 nonce、origin 与 bootstrap 令牌写入模板。
func renderPage(host, seed, nonce string) []byte {
	originJSON, _ := json.Marshal("https://" + host)
	seedJSON, _ := json.Marshal(seed)
	body := strings.ReplaceAll(pageScriptTemplate, "__NONCE__", nonce)
	body = strings.Replace(body, "__ORIGIN__", string(originJSON), 1)
	body = strings.Replace(body, "__BOOTSTRAP__", string(seedJSON), 1)
	return []byte(body)
}

// pageCSP 返回 bridge 页面的 Content-Security-Policy。
// 页面只允许被本机 127.0.0.1 的 Telegram 客户端页面嵌入，且只连接自身源。
func pageCSP(host, nonce string) string {
	return strings.Join([]string{
		"default-src 'none'",
		"base-uri 'none'",
		"child-src 'none'",
		"connect-src 'self' wss://" + host,
		"font-src 'none'",
		"form-action 'none'",
		"frame-ancestors http://127.0.0.1:*",
		"frame-src 'none'",
		"img-src 'none'",
		"manifest-src 'none'",
		"media-src 'none'",
		"object-src 'none'",
		"script-src 'nonce-" + nonce + "'",
		"style-src 'none'",
		"worker-src 'none'",
		"sandbox allow-same-origin allow-scripts",
	}, "; ")
}

// pagePermissionsPolicy 禁用页面中一切不必要的浏览器能力，与参考实现一致。
const pagePermissionsPolicy = "accelerometer=(), autoplay=(), camera=(), " +
	"clipboard-read=(), clipboard-write=(), display-capture=(), " +
	"encrypted-media=(), fullscreen=(), geolocation=(), " +
	"gyroscope=(), hid=(), idle-detection=(), magnetometer=(), " +
	"microphone=(), midi=(), payment=(), picture-in-picture=(), " +
	"publickey-credentials-create=(), publickey-credentials-get=(), " +
	"screen-wake-lock=(), serial=(), usb=(), web-share=(), " +
	"xr-spatial-tracking=()"
