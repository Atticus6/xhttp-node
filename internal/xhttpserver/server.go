// Package xhttpserver 提供子节点独立 XHTTP + VLESS 入口。
package xhttpserver

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/Atticus6/xhttp-node/internal/vless"
	"github.com/Atticus6/xhttp-node/internal/xhttp"
)

// Config 是子节点独立 XHTTP 服务配置。
type Config struct {
	Listen string // 容器内监听地址，例如 :8080
	Path   string // XHTTP 路径，例如 /xhttp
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
	logger   *slog.Logger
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
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		_ = xhttpListener.Close()
		return nil, err
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	srv := &http.Server{
		Handler:           xhttpListener.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		Protocols:         protocols,
	}
	s := &Server{users: users, listener: xhttpListener, http: srv, ln: ln, logger: logger}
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
	if s.listener != nil {
		_ = s.listener.Close()
	}
}
