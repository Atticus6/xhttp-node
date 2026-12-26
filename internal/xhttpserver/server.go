// Package xhttpserver 提供子节点独立 XHTTP + VLESS 入口。
package xhttpserver

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"

	"github.com/Atticus6/xhttp-node/internal/tgproxy"
	"github.com/Atticus6/xhttp-node/internal/vless"
	"github.com/Atticus6/xhttp-node/internal/xhttp"
)

// Config 是子节点独立 XHTTP 服务配置。
type Config struct {
	Listen string // 明文监听地址，例如 :8080
	Path   string // XHTTP 路径，例如 /xhttp

	// TLS 为 true 时直接监听 80/443，通过 ACME HTTP-01 自动申请证书。
	TLS           bool
	Domain        string // SSL_DOMAIN
	ACMEEmail     string // ACME 账户邮箱，可选
	ACMECache     string // 证书缓存目录
	ACMEDirectory string // 默认 Let's Encrypt 生产环境
	HTTPListen    string // 默认 :80
	HTTPSListen   string // 默认 :443

	// TGSecret 非空时在同一个 HTTP/HTTPS 监听上启用 Telegram Web Proxy。
	// 格式为 32 位 hex，或 dd/ee/ef 开头的 34 位 hex。
	TGSecret string
}

// Users 是主节点同步过来的用户 UUID 集合。
type Users struct {
	mu     sync.RWMutex
	byID   map[[16]byte]string
	byUUID map[string][16]byte
}

// NewUsers 创建空用户集合。
func NewUsers() *Users {
	return &Users{
		byID:   make(map[[16]byte]string),
		byUUID: make(map[string][16]byte),
	}
}

// Set 用主节点下发的 UUID 列表替换当前集合。
func (u *Users) Set(uuids []string) {
	byID := make(map[[16]byte]string, len(uuids))
	byUUID := make(map[string][16]byte, len(uuids))
	for _, raw := range uuids {
		id, err := vless.ParseID(raw)
		if err != nil {
			continue
		}
		byID[id] = raw
		byUUID[raw] = id
	}
	u.mu.Lock()
	u.byID = byID
	u.byUUID = byUUID
	u.mu.Unlock()
}

// Lookup 供 VLESS 认证使用。
func (u *Users) Lookup(id [16]byte) (string, bool) {
	u.mu.RLock()
	email, ok := u.byID[id]
	u.mu.RUnlock()
	return email, ok
}

// Count 返回当前用户数。
func (u *Users) Count() int {
	u.mu.RLock()
	defer u.mu.RUnlock()
	return len(u.byID)
}

// Server 是子节点独立 XHTTP 服务。
type Server struct {
	users    *Users
	listener *xhttp.Listener
	http     *http.Server
	ln       net.Listener
	httpSrv  *http.Server
	httpLn   net.Listener
	// plain 是 TLS 模式下附加的明文 HTTP 入口（Listen，默认 :8080），
	// 供被运营商拦截 TLS 的客户端（例如 K40）使用；明文模式复用 http 字段。
	plain  *http.Server
	acme   *autocert.Manager
	tg     *tgproxy.Server
	logger *slog.Logger
}

// Start 启动 XHTTP + VLESS 服务，返回实际监听地址。
func Start(ctx context.Context, cfg Config, users *Users, onTraffic func(vless.TrafficReport), logger *slog.Logger) (*Server, error) {
	if logger == nil {
		logger = slog.Default()
	}
	path := cfg.Path
	if path == "" {
		path = "/xhttp"
	}
	listen := cfg.Listen
	if listen == "" {
		listen = ":8080"
	}
	xhttpListener, err := xhttp.NewListener(&xhttp.Config{
		Path: path,
		Mode: "auto",
	}, logger)
	if err != nil {
		return nil, err
	}
	vlessServer, err := vless.NewServerWithHooks(users.Lookup, onTraffic, logger)
	if err != nil {
		_ = xhttpListener.Close()
		return nil, err
	}
	var tgServer *tgproxy.Server
	if strings.TrimSpace(cfg.TGSecret) != "" {
		tgServer, err = tgproxy.New(tgproxy.Config{Secret: cfg.TGSecret}, logger)
		if err != nil {
			_ = xhttpListener.Close()
			return nil, fmt.Errorf("Telegram Web Proxy 配置错误: %w", err)
		}
		logger.Info("Telegram Web Proxy 已启用")
	}
	handler := xhttpListener.Handler()
	if tgServer != nil {
		base := handler
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if tgServer.Matches(r) {
				tgServer.ServeHTTP(w, r)
				return
			}
			base.ServeHTTP(w, r)
		})
	}
	if cfg.TLS {
		domain, err := normalizeDomain(cfg.Domain)
		if err != nil {
			_ = xhttpListener.Close()
			return nil, err
		}
		cacheDir := strings.TrimSpace(cfg.ACMECache)
		if cacheDir == "" {
			cacheDir = "/var/lib/xhttp-node/acme"
		}
		if err := os.MkdirAll(cacheDir, 0o700); err != nil {
			_ = xhttpListener.Close()
			return nil, err
		}
		manager := &autocert.Manager{
			Prompt:     autocert.AcceptTOS,
			HostPolicy: autocert.HostWhitelist(domain),
			Cache:      autocert.DirCache(cacheDir),
			Email:      strings.TrimSpace(cfg.ACMEEmail),
		}
		if dir := strings.TrimSpace(cfg.ACMEDirectory); dir != "" {
			manager.Client = &acme.Client{DirectoryURL: dir}
		}
		httpListen := cfg.HTTPListen
		if httpListen == "" {
			httpListen = ":80"
		}
		httpsListen := cfg.HTTPSListen
		if httpsListen == "" {
			httpsListen = ":443"
		}
		redirect := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://"+domain+r.URL.RequestURI(), http.StatusPermanentRedirect)
		})
		challengeSrv := &http.Server{
			Handler:           manager.HTTPHandler(redirect),
			ReadHeaderTimeout: 5 * time.Second,
		}
		challengeLn, err := net.Listen("tcp", httpListen)
		if err != nil {
			_ = xhttpListener.Close()
			return nil, err
		}
		protocols := new(http.Protocols)
		protocols.SetHTTP1(true)
		protocols.SetHTTP2(true)
		httpsSrv := &http.Server{
			Handler:           handler,
			TLSConfig:         manager.TLSConfig(),
			ReadHeaderTimeout: 5 * time.Second,
			Protocols:         protocols,
		}
		httpsLn, err := net.Listen("tcp", httpsListen)
		if err != nil {
			_ = challengeLn.Close()
			_ = xhttpListener.Close()
			return nil, err
		}
		// 启用 SSL_DOMAIN 时仍保留明文 XHTTP 监听（默认 :8080），
		// 与 HTTPS 共用同一个 xhttpListener，兼容只走明文 8080 的客户端。
		plainLn, err := net.Listen("tcp", listen)
		if err != nil {
			_ = httpsLn.Close()
			_ = challengeLn.Close()
			_ = xhttpListener.Close()
			return nil, fmt.Errorf("监听明文 XHTTP %s 失败: %w", listen, err)
		}
		plainProtocols := new(http.Protocols)
		plainProtocols.SetHTTP1(true)
		plainProtocols.SetUnencryptedHTTP2(true)
		plainSrv := &http.Server{
			Handler:           handler,
			ReadHeaderTimeout: 5 * time.Second,
			Protocols:         plainProtocols,
		}
		s := &Server{
			users:    users,
			listener: xhttpListener,
			http:     httpsSrv,
			ln:       httpsLn,
			httpSrv:  challengeSrv,
			httpLn:   challengeLn,
			plain:    plainSrv,
			acme:     manager,
			tg:       tgServer,
			logger:   logger,
		}
		go func() {
			<-ctx.Done()
			s.Close()
		}()
		go func() {
			if err := vlessServer.Serve(xhttpListener); err != nil && err != net.ErrClosed {
				logger.Error("子节点 VLESS 服务退出", "error", err)
			}
		}()
		go func() {
			if err := challengeSrv.Serve(challengeLn); err != nil && err != http.ErrServerClosed {
				logger.Error("子节点 ACME HTTP 服务退出", "error", err)
			}
		}()
		go func() {
			if err := httpsSrv.ServeTLS(httpsLn, "", ""); err != nil && err != http.ErrServerClosed {
				logger.Error("子节点 HTTPS 服务退出", "error", err)
			}
		}()
		go func() {
			if err := plainSrv.Serve(plainLn); err != nil && err != http.ErrServerClosed {
				logger.Error("子节点明文 XHTTP 服务退出", "error", err)
			}
		}()
		logger.Info("子节点 HTTPS 已启动", "domain", domain, "http", challengeLn.Addr().String(),
			"https", httpsLn.Addr().String(), "plain", plainLn.Addr().String(), "acme_cache", cacheDir)
		go func() {
			if _, err := manager.GetCertificate(&tls.ClientHelloInfo{ServerName: domain}); err != nil {
				logger.Warn("ACME 证书申请失败，将在客户端握手时重试", "domain", domain, "error", err)
			} else {
				logger.Info("ACME 证书已就绪", "domain", domain)
			}
		}()
		return s, nil
	}

	ln, err := net.Listen("tcp", listen)
	if err != nil {
		_ = xhttpListener.Close()
		return nil, err
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		Protocols:         protocols,
	}
	s := &Server{users: users, listener: xhttpListener, http: srv, ln: ln, tg: tgServer, logger: logger}
	go func() {
		<-ctx.Done()
		s.Close()
	}()
	go func() {
		if err := vlessServer.Serve(xhttpListener); err != nil && err != net.ErrClosed {
			logger.Error("子节点 VLESS 服务退出", "error", err)
		}
	}()
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			logger.Error("子节点 XHTTP 服务退出", "error", err)
		}
	}()
	logger.Info("子节点 XHTTP 已启动", "listen", ln.Addr().String(), "path", path)
	return s, nil
}

// normalizeDomain 校验 SSL_DOMAIN。
func normalizeDomain(raw string) (string, error) {
	domain := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(raw, ".")))
	if domain == "" {
		return "", errors.New("SSL_DOMAIN 不能为空")
	}
	if strings.ContainsAny(domain, " /:?#") {
		return "", errors.New("SSL_DOMAIN 必须是纯域名，不能包含协议、端口或路径")
	}
	if !strings.Contains(domain, ".") {
		return "", errors.New("SSL_DOMAIN 必须是完整域名")
	}
	for _, r := range domain {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '-' {
			continue
		}
		return "", errors.New("SSL_DOMAIN 包含非法字符")
	}
	return domain, nil
}

// Addr 返回实际监听地址。
func (s *Server) Addr() net.Addr {
	if s == nil || s.ln == nil {
		return nil
	}
	return s.ln.Addr()
}

// Close 停止 HTTP 与 XHTTP 监听。
func (s *Server) Close() {
	if s == nil {
		return
	}
	if s.http != nil {
		_ = s.http.Close()
	}
	if s.plain != nil {
		_ = s.plain.Close()
	}
	if s.httpSrv != nil {
		_ = s.httpSrv.Close()
	}
	if s.httpLn != nil {
		_ = s.httpLn.Close()
	}
	if s.tg != nil {
		s.tg.Close()
	}
	if s.listener != nil {
		_ = s.listener.Close()
	}
}
