package xhttp

import (
	"net/http"
	"strings"
)

// extractMeta 从请求中解析会话 ID 和分片序号。
//
// 这两个值可以被放在四个位置（与 Xray 的 sessionIDPlacement/seqPlacement
// 一致）：
//
//	path   —— 追加在 URL 路径后，默认方式：
//	          GET  /path/<sessionID>
//	          POST /path/<sessionID>/<seq>
//	query  —— URL 查询参数（默认键 x_session / x_seq）
//	header —— HTTP 请求头（默认键 X-Session / X-Seq）
//	cookie —— Cookie（默认键 x_session / x_seq）
//
// basePath 必须是 Normalize 之后的路径（可能带结尾 "/"），且调用方已经
// 确认 r.URL.Path 以它开头。path 模式会按 session、seq 的顺序依次取路径段。
func (c *Config) extractMeta(basePath string, r *http.Request) (sessionID, seq string) {
	return c.extractMetaPath(basePath, r.URL.Path, r)
}

// extractMetaPath 与 extractMeta 相同，但允许传入经过出口标记处理后的路径。
func (c *Config) extractMetaPath(basePath, path string, r *http.Request) (sessionID, seq string) {
	var subpath []string
	if c.SessionIDPlacement == "path" || c.SeqPlacement == "path" {
		rest := strings.TrimPrefix(path, basePath)
		subpath = strings.Split(rest, "/")
	}

	pathPart := 0
	switch c.SessionIDPlacement {
	case "path":
		if len(subpath) > pathPart {
			sessionID = subpath[pathPart]
			pathPart++
		}
	case "query":
		sessionID = r.URL.Query().Get(c.SessionIDKey)
	case "header":
		sessionID = r.Header.Get(c.SessionIDKey)
	case "cookie":
		if cookie, err := r.Cookie(c.SessionIDKey); err == nil {
			sessionID = cookie.Value
		}
	}

	switch c.SeqPlacement {
	case "path":
		if len(subpath) > pathPart {
			seq = subpath[pathPart]
		}
	case "query":
		seq = r.URL.Query().Get(c.SeqKey)
	case "header":
		seq = r.Header.Get(c.SeqKey)
	case "cookie":
		if cookie, err := r.Cookie(c.SeqKey); err == nil {
			seq = cookie.Value
		}
	}

	return sessionID, seq
}
