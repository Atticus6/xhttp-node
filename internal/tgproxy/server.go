package tgproxy

import (
	"encoding/base64"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// lease 是某个会话令牌的租约：记录过期时间、已用/活动 lane 以及是否被注销。
type lease struct {
	expires time.Time
	deleted atomic.Bool
	active  map[uint32]bool
	used    map[uint32]bool
}

// newLease 从会话令牌的过期时间创建租约。
func newLease(token string) *lease {
	return &lease{
		expires: tokenExpiry(token),
		active:  make(map[uint32]bool),
		used:    make(map[uint32]bool),
	}
}

// Matches 判断请求是否应交给 Telegram Web Proxy 处理。
func (s *Server) Matches(r *http.Request) bool {
	switch r.URL.Path {
	case "/api/v1/session", "/api/v1/ws":
		return true
	case "/":
		return r.Method == http.MethodGet && strings.HasPrefix(r.URL.RawQuery, "bridge=")
	default:
		return false
	}
}

// ServeHTTP 实现 http.Handler。
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/v1/session":
		s.serveSession(w, r)
	case "/api/v1/ws":
		s.serveLane(w, r)
	case "/":
		s.serveGate(w, r)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// Close 关闭所有活动 lane 会话，供 HTTP 服务优雅退出时调用。
func (s *Server) Close() {
	s.mu.Lock()
	sessions := make([]*laneSession, 0, len(s.sessSet))
	for sess := range s.sessSet {
		sessions = append(sessions, sess)
	}
	s.mu.Unlock()
	for _, sess := range sessions {
		sess.closeConn(websocket.CloseGoingAway, "")
	}
}

// addSession 登记活动 lane 会话。
func (s *Server) addSession(sess *laneSession) {
	s.mu.Lock()
	s.sessSet[sess] = struct{}{}
	s.mu.Unlock()
}

// removeSession 从活动会话集合中移除。
func (s *Server) removeSession(sess *laneSession) {
	s.mu.Lock()
	delete(s.sessSet, sess)
	s.mu.Unlock()
}

// removeActive 把 lane 从租约活动集合中移除。
func (s *Server) removeActive(l *lease, sid uint32) {
	s.mu.Lock()
	delete(l.active, sid)
	s.mu.Unlock()
}

// serveSession 处理 /api/v1/session 的创建（POST）与注销（DELETE）。
func (s *Server) serveSession(w http.ResponseWriter, r *http.Request) {
	auth := parseBearer(r.Header.Get("Authorization"))
	switch r.Method {
	case http.MethodDelete:
		if auth == "" || !s.sigCheck(auth, s.seed, sessionKind) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		s.mu.Lock()
		l := s.leases[auth]
		if l == nil {
			l = newLease(auth)
			s.leases[auth] = l
		}
		s.mu.Unlock()
		l.deleted.Store(true)
		s.logger.Info("tgproxy: 会话已注销")
		w.WriteHeader(http.StatusNoContent)
		return
	case http.MethodPost:
		if auth == "" || !strings.EqualFold(strings.TrimSpace(r.Header.Get("Content-Type")), "application/octet-stream") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if !s.checkSeed(auth) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 16))
		if err != nil || !validHandshake(body) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		token := s.mintSession()
		welcome, err := encFrame(frameWelcome, 0, nil)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Session-Token", token)
		w.Header().Set("X-Carrier-Mode", "websocket-lanes")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(welcome)
		s.logger.Info("tgproxy: 会话已创建")
		return
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// validHandshake 校验客户端 9 字节 Hello：0x10 00 00 00 | ver=1(4B BE) | 1。
func validHandshake(body []byte) bool {
	return len(body) == 9 &&
		body[0] == 0x10 && body[1] == 0 && body[2] == 0 && body[3] == 0 &&
		binary.BigEndian.Uint32(body[4:8]) == 1 &&
		body[8] == 1
}

// offeredProtos 解析 Sec-WebSocket-Protocol 请求头中的子协议列表。
func offeredProtos(r *http.Request) []string {
	raw := strings.Join(r.Header.Values("Sec-WebSocket-Protocol"), ",")
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// serveLane 处理 /api/v1/ws 的 WebSocket 升级并运行 lane 会话。
func (s *Server) serveLane(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !websocket.IsWebSocketUpgrade(r) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if originVals, ok := r.Header["Origin"]; ok {
		origin := ""
		if len(originVals) == 1 {
			origin = originVals[0]
		}
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !strings.EqualFold(u.Host, r.Host) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
	}

	offers := offeredProtos(r)
	if len(offers) != 1 {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	proto := offers[0]
	parts := strings.Split(proto, ".")
	if len(parts) != 3 || parts[0] != "tgproxy-lane-v1" || !laneIDRe.MatchString(parts[2]) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	token := parts[1]
	laneID64, err := parseLaneID(parts[2])
	if err != nil || laneID64 > 0xffffff {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	laneID := uint32(laneID64)
	if !s.sigCheck(token, s.seed, sessionKind) {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	now := s.now()
	s.mu.Lock()
	for key, v := range s.leases {
		if !v.expires.After(now) && len(v.active) == 0 {
			delete(s.leases, key)
		}
	}
	l := s.leases[token]
	if l == nil {
		if len(s.leases) >= s.maxLeases {
			s.mu.Unlock()
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		l = newLease(token)
		s.leases[token] = l
	}
	if l.deleted.Load() || l.used[laneID] || len(l.active) >= 128 || len(l.used) >= 4096 {
		s.mu.Unlock()
		w.WriteHeader(http.StatusConflict)
		return
	}
	l.used[laneID] = true
	l.active[laneID] = true
	s.mu.Unlock()

	upgrader := websocket.Upgrader{
		Subprotocols:      []string{proto},
		CheckOrigin:       func(*http.Request) bool { return true },
		EnableCompression: false,
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.removeActive(l, laneID)
		return
	}
	s.logger.Info("tgproxy: lane 已连接", "sid", laneID)
	sess := newLaneSession(s, laneID, l, conn)
	s.addSession(sess)
	sess.run()
}

// parseLaneID 解析十进制 lane id。
func parseLaneID(v string) (uint64, error) {
	var n uint64
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c < '0' || c > '9' {
			return 0, io.ErrUnexpectedEOF
		}
		n = n*10 + uint64(c-'0')
		if n > 0xffffff {
			return 0, io.ErrUnexpectedEOF
		}
	}
	return n, nil
}

// serveGate 处理 GET /?bridge=<签名>，校验通过后返回 bridge 页面。
func (s *Server) serveGate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	raw := r.URL.RawQuery
	const prefix = "bridge="
	if len(raw) != len(prefix)+bridgeTokenLen || !strings.HasPrefix(raw, prefix) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	cand := raw[len(prefix):]
	if !tokenRe.MatchString(cand) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host, err := validHost(host)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if !s.checkBridge(host, cand) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	nonce := base64.RawURLEncoding.EncodeToString(randomBytes(18))
	seed := s.mintBootstrap()
	body := renderPage(host, seed, nonce)
	s.logger.Info("tgproxy: 下发 bridge 页面", "host", host)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", pageCSP(host, nonce))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Permissions-Policy", pagePermissionsPolicy)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}
