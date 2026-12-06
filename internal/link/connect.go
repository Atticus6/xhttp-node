package link

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Atticus6/xhttp-node/internal/sysstats"
	"github.com/Atticus6/xhttp-node/internal/usage"
)

type helloPayload struct {
	Name         string      `json:"name"`
	Version      string      `json:"version"`
	MaxSessions  int         `json:"max_sessions"`
	Capabilities []string    `json:"capabilities"`
	PublicHosts  []string    `json:"public_hosts,omitempty"`
	XHTTP        *xhttpHello `json:"xhttp,omitempty"`
}

type xhttpHello struct {
	Enabled    bool   `json:"enabled"`
	PublicPort int    `json:"public_port"`
	Path       string `json:"path"`
	TLS        bool   `json:"tls"`
}

type authPayload struct {
	UUIDs []string `json:"uuids"`
}

type usagePayload struct {
	Reports []usage.Report `json:"reports"`
}

type openPayload struct {
	Network string `json:"network"`
	Address string `json:"address"`
}

type errorPayload struct {
	Error string `json:"error"`
}

type agentConn struct {
	agent  *Agent
	secure *secureConn

	mu       sync.Mutex
	sessions map[uint64]*session
	done     chan struct{}
	closeM   sync.Once
}

type session struct {
	id    uint64
	conn  net.Conn
	owner *agentConn
	once  sync.Once
}

func (a *Agent) connectOnce(ctx context.Context) error {
	rw, err := dialTransport(ctx, a.cfg.Master, a.cfg.DialTimeout)
	if err != nil {
		return fmt.Errorf("连接主节点失败: %w", err)
	}
	return a.runStream(ctx, rw)
}

// runStream 在已经建立的传输上完成 preface、Noise 握手和 NodeLink 会话循环。
// 单独抽出便于使用 net.Pipe 做端到端测试。
func (a *Agent) runStream(ctx context.Context, rw io.ReadWriteCloser) error {
	defer rw.Close()

	if err := WritePreface(rw, a.cfg.NodeID); err != nil {
		return fmt.Errorf("发送节点标识失败: %w", err)
	}
	_ = setReadDeadline(rw, time.Now().Add(a.cfg.DialTimeout))
	secure, err := handshakeInitiator(rw, a.cfg.Key)
	if err != nil {
		return fmt.Errorf("Noise 握手失败: %w", err)
	}
	defer secure.Close()

	capabilities := []string{"tcp", "udp"}
	var xhttpMeta *xhttpHello
	if a.cfg.XHTTPEnabled {
		capabilities = append(capabilities, "xhttp")
		xhttpMeta = &xhttpHello{
			Enabled:    true,
			PublicPort: a.cfg.PublicPort,
			Path:       a.cfg.XHTTPPath,
			TLS:        a.cfg.XHTTPTLS,
		}
	}
	hello, _ := json.Marshal(helloPayload{
		Name:         a.cfg.Name,
		Version:      a.cfg.AgentVersion,
		MaxSessions:  a.cfg.MaxSessions,
		Capabilities: capabilities,
		PublicHosts:  a.cfg.PublicHosts,
		XHTTP:        xhttpMeta,
	})
	if err := WriteFrame(secure, Frame{Type: TypeHello, Payload: hello}); err != nil {
		return fmt.Errorf("发送 HELLO 失败: %w", err)
	}
	_ = setReadDeadline(rw, time.Now().Add(a.cfg.DialTimeout))
	ready, err := ReadFrame(secure)
	if err != nil {
		return fmt.Errorf("等待 READY 失败: %w", err)
	}
	if ready.Type != TypeReady {
		return fmt.Errorf("期望 READY，收到帧类型 %d", ready.Type)
	}
	_ = setReadDeadline(rw, time.Time{})

	a.logger.Info("NodeLink 已连接", "master", a.cfg.Master, "node", a.cfg.NodeID, "name", a.cfg.Name)
	return a.serve(ctx, secure)
}

func (a *Agent) serve(ctx context.Context, secure *secureConn) error {
	ac := &agentConn{
		agent:    a,
		secure:   secure,
		sessions: make(map[uint64]*session),
		done:     make(chan struct{}),
	}
	defer ac.closeAll()

	frames := make(chan Frame, 16)
	errCh := make(chan error, 1)
	go func() {
		for {
			f, err := ReadFrame(secure)
			if err != nil {
				select {
				case errCh <- err:
				case <-ac.done:
				}
				return
			}
			select {
			case frames <- f:
			case <-ac.done:
				return
			}
		}
	}()

	_ = ac.sendUsage()
	_ = ac.sendStats()
	var lastSeen atomic.Int64
	lastSeen.Store(time.Now().UnixNano())
	ticker := time.NewTicker(a.cfg.Heartbeat)
	defer ticker.Stop()
	usageTicker := time.NewTicker(a.cfg.UsageInterval)
	defer usageTicker.Stop()
	statsTicker := time.NewTicker(a.cfg.StatsInterval)
	defer statsTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-errCh:
			if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
				return err
			}
			return fmt.Errorf("读取 NodeLink 帧失败: %w", err)
		case f := <-frames:
			lastSeen.Store(time.Now().UnixNano())
			if err := ac.handle(f); err != nil {
				return err
			}
		case <-ticker.C:
			if time.Since(time.Unix(0, lastSeen.Load())) > a.cfg.IdleTimeout {
				return errors.New("NodeLink 心跳超时")
			}
			if err := ac.send(Frame{Type: TypePing}); err != nil {
				return err
			}
		case <-usageTicker.C:
			if err := ac.sendUsage(); err != nil {
				return err
			}
		case <-statsTicker.C:
			if err := ac.sendStats(); err != nil {
				return err
			}
		}
	}
}

func (ac *agentConn) send(f Frame) error {
	if err := WriteFrame(ac.secure, f); err != nil {
		ac.closeAll()
		return err
	}
	return nil
}

func (ac *agentConn) handle(f Frame) error {
	switch f.Type {
	case TypePing:
		return ac.send(Frame{Type: TypePong})
	case TypePong:
		return nil
	case TypeOpen:
		go ac.openSession(f)
	case TypeData:
		ac.mu.Lock()
		s := ac.sessions[f.Session]
		ac.mu.Unlock()
		if s != nil {
			if _, err := s.conn.Write(f.Payload); err != nil {
				s.close(true)
			}
		}
	case TypeClose:
		ac.mu.Lock()
		s := ac.sessions[f.Session]
		ac.mu.Unlock()
		if s != nil {
			s.close(false)
		}
	case TypeAuth:
		var auth authPayload
		if err := json.Unmarshal(f.Payload, &auth); err != nil {
			return fmt.Errorf("AUTH 负载格式错误: %w", err)
		}
		if ac.agent.cfg.XHTTPUsers != nil {
			ac.agent.cfg.XHTTPUsers.Set(auth.UUIDs)
			ac.agent.logger.Info("已同步子节点 XHTTP 用户", "count", len(auth.UUIDs))
		}
	case TypeWindow, TypeStats, TypeReady, TypeUsage:
		// v1 暂无流控；USAGE 只由子节点发给主节点。
	default:
		return fmt.Errorf("未知帧类型 %d", f.Type)
	}
	return nil
}

func (ac *agentConn) openSession(f Frame) {
	var req openPayload
	if err := json.Unmarshal(f.Payload, &req); err != nil {
		_ = ac.send(openErrorFrame(f.Session, "OPEN 负载不是合法 JSON"))
		return
	}
	req.Network = strings.ToLower(strings.TrimSpace(req.Network))
	if req.Network == "" {
		req.Network = "tcp"
	}
	if req.Network != "tcp" && req.Network != "udp" {
		_ = ac.send(openErrorFrame(f.Session, "不支持的网络类型: "+req.Network))
		return
	}
	if err := validateTargetAddress(req.Address); err != nil {
		_ = ac.send(openErrorFrame(f.Session, err.Error()))
		return
	}
	if err := checkTargetAllowed(req.Network, req.Address, ac.agent.cfg.AllowPrivate); err != nil {
		_ = ac.send(openErrorFrame(f.Session, err.Error()))
		return
	}

	ac.mu.Lock()
	if len(ac.sessions) >= ac.agent.cfg.MaxSessions {
		ac.mu.Unlock()
		_ = ac.send(openErrorFrame(f.Session, "节点会话数已满"))
		return
	}
	if _, exists := ac.sessions[f.Session]; exists {
		ac.mu.Unlock()
		_ = ac.send(openErrorFrame(f.Session, "会话 ID 重复"))
		return
	}
	ac.mu.Unlock()

	conn, err := net.DialTimeout(req.Network, req.Address, ac.agent.cfg.DialTimeout)
	if err != nil {
		_ = ac.send(openErrorFrame(f.Session, "拨号目标失败: "+err.Error()))
		return
	}
	s := &session{id: f.Session, conn: conn, owner: ac}
	ac.mu.Lock()
	if len(ac.sessions) >= ac.agent.cfg.MaxSessions {
		ac.mu.Unlock()
		_ = conn.Close()
		_ = ac.send(openErrorFrame(f.Session, "节点会话数已满"))
		return
	}
	ac.sessions[f.Session] = s
	ac.mu.Unlock()

	if err := ac.send(Frame{Type: TypeOpenOK, Session: f.Session}); err != nil {
		s.close(false)
		return
	}
	go s.readLoop()
}

func (s *session) readLoop() {
	buf := make([]byte, MaxPayload)
	for {
		n, err := s.conn.Read(buf)
		if n > 0 {
			payload := make([]byte, n)
			copy(payload, buf[:n])
			if sendErr := s.owner.send(Frame{Type: TypeData, Session: s.id, Payload: payload}); sendErr != nil {
				s.close(false)
				return
			}
		}
		if err != nil {
			s.close(true)
			return
		}
	}
}

func (s *session) close(sendClose bool) {
	s.once.Do(func() {
		s.owner.mu.Lock()
		if s.owner.sessions[s.id] == s {
			delete(s.owner.sessions, s.id)
		}
		s.owner.mu.Unlock()
		_ = s.conn.Close()
		if sendClose {
			_ = s.owner.send(Frame{Type: TypeClose, Session: s.id})
		}
	})
}

func (ac *agentConn) closeAll() {
	ac.closeM.Do(func() {
		close(ac.done)
		ac.mu.Lock()
		sessions := ac.sessions
		ac.sessions = make(map[uint64]*session)
		ac.mu.Unlock()
		for _, s := range sessions {
			s.close(false)
		}
		_ = ac.secure.Close()
	})
}

func openErrorFrame(session uint64, message string) Frame {
	payload, _ := json.Marshal(errorPayload{Error: message})
	return Frame{Type: TypeOpenErr, Session: session, Payload: payload}
}

func validateTargetAddress(address string) error {
	host, portStr, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("目标地址格式错误: %w", err)
	}
	if strings.TrimSpace(host) == "" {
		return errors.New("目标主机为空")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return errors.New("目标端口非法")
	}
	return nil
}

// checkTargetAllowed 默认拒绝回环、内网、链路本地和组播地址，
// 防止子节点被当成进入内网的跳板；AllowPrivate 可显式放开。
func checkTargetAllowed(network, address string, allowPrivate bool) error {
	if allowPrivate {
		return nil
	}
	host, _, _ := net.SplitHostPort(address)
	ips, err := resolveIPs(host)
	if err != nil {
		return fmt.Errorf("解析目标失败: %w", err)
	}
	for _, ip := range ips {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
			ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
			return fmt.Errorf("默认禁止访问内网/回环地址 %s；需要时加 -allow-private", ip)
		}
	}
	return nil
}

func resolveIPs(host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, addr := range addrs {
		if addr.IP != nil {
			ips = append(ips, addr.IP)
		}
	}
	if len(ips) == 0 {
		return nil, errors.New("没有解析到 IP")
	}
	return ips, nil
}

type readDeadlineSetter interface {
	SetReadDeadline(time.Time) error
}

func setReadDeadline(rw io.ReadWriteCloser, t time.Time) error {
	if d, ok := rw.(readDeadlineSetter); ok {
		return d.SetReadDeadline(t)
	}
	return nil
}

func (ac *agentConn) sendStats() error {
	payload, _ := json.Marshal(sysstats.Collect())
	return ac.send(Frame{Type: TypeStats, Payload: payload})
}

func (ac *agentConn) sendUsage() error {
	tracker := ac.agent.cfg.UsageTracker
	if tracker == nil || tracker.Empty() {
		return nil
	}
	reports := tracker.Snapshot()
	if len(reports) == 0 {
		return nil
	}
	payload, _ := json.Marshal(usagePayload{Reports: reports})
	if err := ac.send(Frame{Type: TypeUsage, Payload: payload}); err != nil {
		return err
	}
	tracker.Clear()
	return nil
}
