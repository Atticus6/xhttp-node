package vless

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Atticus6/xhttp-node/internal/relay"
)

const (
	// 连接目标地址的超时时间。
	targetDialTimeout = 10 * time.Second

	// UDP 会话在完全没有流量后保留多久；超时后关闭两侧，回收资源。
	udpIdleTimeout = 5 * time.Minute
)

// User 是一个 VLESS 用户。
// ID 是 16 字节 UUID 的字符串形式；Email 仅用于日志标识。
type User struct {
	ID    string
	Email string
}

// TrafficReport 是一条连接结束时的流量与来源统计。
type TrafficReport struct {
	UserID         [16]byte
	Upload         uint64
	Download       uint64
	UploadSource   string // cloudfront / direct
	DownloadSource string // cloudfront / direct
	EgressIndex    int    // /ip/<num>，0 表示未指定
	NodeID         string // /node/<id>，空表示本机直连
}

func (u User) parsedID() ([16]byte, error) { return ParseID(u.ID) }

// Server 是 VLESS 协议层。
//
// 它从 XHTTP Listener 上 Accept 逻辑连接，解析 VLESS 请求头，然后：
//   - CommandTCP：拨号目标 TCP 地址，双向转发；
//   - CommandUDP：拨号目标 UDP 地址，按 VLESS 的 2 字节长度帧转发；
//   - CommandMux / CommandRvs / Vision flow：本实现不支持，直接关闭连接。
//
// lookup 用于从 SQLite 等动态用户源查询 UUID；onTraffic 在连接结束后上报
// 本次连接的上传/下载字节数。两者都可以是只读的并发安全函数。
type Server struct {
	lookup     func([16]byte) (email string, ok bool)
	onTraffic  func(report TrafficReport)
	nodeDialer NodeDialer
	logger     *slog.Logger
}

// NodeDialer 是主节点转发到子节点的拨号接口。
type NodeDialer interface {
	Dial(nodeID, network, target string) (net.Conn, error)
}

// SetNodeDialer 配置 NodeLink 子节点拨号器；未配置或节点失败时回退本机直连。
func (s *Server) SetNodeDialer(d NodeDialer) { s.nodeDialer = d }

// NewServer 构建静态用户表，主要用于测试或不需要动态用户的场景。
func NewServer(users []User, logger *slog.Logger) (*Server, error) {
	if logger == nil {
		logger = slog.Default()
	}
	byID := make(map[[16]byte]string)
	for _, u := range users {
		id, err := u.parsedID()
		if err != nil {
			return nil, err
		}
		byID[id] = u.Email
	}
	if len(byID) == 0 {
		return nil, errors.New("vless: 至少需要配置一个客户端 UUID")
	}
	return NewServerWithHooks(func(id [16]byte) (string, bool) {
		email, ok := byID[id]
		return email, ok
	}, nil, logger)
}

// NewServerWithHooks 使用自定义的用户查询与流量上报函数创建服务端。
// lookup 返回空字符串和 true 表示用户有效；onTraffic 可以为 nil。
func NewServerWithHooks(lookup func([16]byte) (string, bool), onTraffic func(TrafficReport), logger *slog.Logger) (*Server, error) {
	if lookup == nil {
		return nil, errors.New("vless: lookup 不能为空")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{lookup: lookup, onTraffic: onTraffic, logger: logger}, nil
}

// Serve 循环 Accept，直到 listener 关闭。
//
// Accept 到的每个连接都会启动一个 goroutine 处理，因此慢连接不会阻塞其他用户。
func (s *Server) Serve(l net.Listener) error {
	for {
		conn, err := l.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go s.ServeConn(conn)
	}
}

// ServeConn 处理一条已经建立的 VLESS 字节流。
//
// 流程：
//  1. 10 秒内读取并解析 VLESS 请求头（版本、UUID、addons、命令、目标地址）；
//  2. 校验用户；不认识的 UUID 直接关闭，不返回任何数据；
//  3. 拒绝 XTLS Vision flow 以及 Mux/Reverse 请求；
//  4. TCP/UDP 分派到对应处理函数。
func (s *Server) ServeConn(client net.Conn) {
	defer client.Close()

	header, err := readHeaderWithTimeout(client)
	if err != nil {
		s.logger.Debug("vless: 读取请求头失败", "error", err)
		return
	}

	email, ok := s.lookup(header.ID)
	if !ok {
		s.logger.Warn("vless: 拒绝未知或已禁用的用户", "remote", client.RemoteAddr())
		return
	}
	if header.Flow != "" {
		s.logger.Warn("vless: 不支持 XTLS Vision flow", "flow", header.Flow, "email", email)
		return
	}

	// 从响应头开始统计流量（请求头很小且解析时还不知道用户是否有效）。
	counted := &countingConn{Conn: client}
	nodeID := counted.NodeID()
	egressIndex := counted.EgressIndex()
	if s.onTraffic != nil {
		defer func() {
			upSrc, downSrc := counted.trafficSources()
			s.onTraffic(TrafficReport{
				UserID:         header.ID,
				Upload:         counted.upload.Load(),
				Download:       counted.download.Load(),
				UploadSource:   upSrc,
				DownloadSource: downSrc,
				EgressIndex:    egressIndex,
				NodeID:         nodeID,
			})
		}()
	}

	target := net.JoinHostPort(header.Address, strconv.Itoa(int(header.Port)))
	egressIP := counted.EgressIP()
	switch header.Command {
	case CommandTCP:
		s.handleTCP(counted, target, email, egressIP, nodeID)
	case CommandUDP:
		s.handleUDP(counted, target, email, egressIP, nodeID)
	case CommandMux:
		s.logger.Warn("vless: 不支持 Mux/XUDP 请求", "email", email)
	case CommandRvs:
		s.logger.Warn("vless: 不支持 reverse 请求", "email", email)
	default:
		s.logger.Warn("vless: 不支持的命令", "command", header.Command, "email", email)
	}
}

// targetDialer 返回按出口约束后的网络类型与 dialer。
//
// 绑定 IPv4 时必须使用 tcp4/udp4，否则目标域名解析到 IPv6 时会因地址族不匹配失败。
func targetDialer(network string, egressIP net.IP) (string, *net.Dialer) {
	dialer := &net.Dialer{Timeout: targetDialTimeout}
	if egressIP == nil {
		return network, dialer
	}
	if v4 := egressIP.To4(); v4 != nil {
		switch network {
		case "tcp":
			return "tcp4", &net.Dialer{Timeout: targetDialTimeout, LocalAddr: &net.TCPAddr{IP: v4}}
		case "udp":
			return "udp4", &net.Dialer{Timeout: targetDialTimeout, LocalAddr: &net.UDPAddr{IP: v4}}
		}
		return network, dialer
	}
	switch network {
	case "tcp":
		return "tcp6", &net.Dialer{Timeout: targetDialTimeout, LocalAddr: &net.TCPAddr{IP: egressIP}}
	case "udp":
		return "udp6", &net.Dialer{Timeout: targetDialTimeout, LocalAddr: &net.UDPAddr{IP: egressIP}}
	}
	return network, dialer
}

// dialTarget 按目标协议拨号；egressIP 非空时绑定本机源地址。
//
// 5 个公网 IP 对应 5 个本机 IPv4，绑定源地址后内核/NAT 会自动选择对应公网出口。
func dialTarget(network, targetAddr string, egressIP net.IP) (net.Conn, error) {
	network, dialer := targetDialer(network, egressIP)
	return dialer.Dial(network, targetAddr)
}

// handleTCP 处理普通 TCP 代理请求。
//
// 先拨号目标并写 VLESS 响应头，然后进入双向中继。之所以先拨号再写响应头，
// 是为了在目标不可达时直接关闭连接，而不是先给客户端一个“成功”的假象。
func (s *Server) handleTCP(client net.Conn, targetAddr, email string, egressIP net.IP, nodeID string) {
	target, err := s.dialTarget("tcp", targetAddr, egressIP, nodeID)
	if err != nil {
		s.logger.Debug("vless: 拨号目标失败", "target", targetAddr, "egress", egressIP, "node", nodeID, "error", err)
		return
	}

	if err := EncodeResponseHeader(client); err != nil {
		_ = target.Close()
		return
	}

	s.logger.Debug("vless: TCP 转发开始", "target", targetAddr, "email", email, "egress", egressIP, "node", nodeID)
	relay.TCP(client, target)
}

// handleUDP 处理 UDP 代理请求。
//
// VLESS 的 UDP 载荷采用和 Xray 相同的格式：每个数据报前加 2 字节大端长度。
// 因此这里做两层转发：
//   - 客户端 -> 目标：读取长度帧，去掉长度，写入 UDP socket；
//   - 目标 -> 客户端：读取 UDP 数据报，加长度帧，写回 VLESS 流。
//
// 任一侧出错或无流量超时都会关闭两侧，避免 UDP 会话永久占用资源。
func (s *Server) handleUDP(client net.Conn, targetAddr, email string, egressIP net.IP, nodeID string) {
	target, err := s.dialTarget("udp", targetAddr, egressIP, nodeID)
	if err != nil {
		s.logger.Debug("vless: 拨号 UDP 目标失败", "target", targetAddr, "egress", egressIP, "node", nodeID, "error", err)
		return
	}

	if err := EncodeResponseHeader(client); err != nil {
		_ = target.Close()
		return
	}

	s.logger.Debug("vless: UDP 转发开始", "target", targetAddr, "email", email, "egress", egressIP, "node", nodeID)

	var (
		closeOnce sync.Once
		activity  atomic.Int64
	)
	activity.Store(time.Now().UnixNano())
	closeBoth := func() {
		closeOnce.Do(func() {
			_ = client.Close()
			_ = target.Close()
		})
	}
	touch := func() { activity.Store(time.Now().UnixNano()) }

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)

	// 客户端 -> 目标。
	go func() {
		defer wg.Done()
		for {
			payload, err := readLengthPacket(client)
			if err != nil {
				closeBoth()
				return
			}
			touch()
			if _, err := target.Write(payload); err != nil {
				closeBoth()
				return
			}
		}
	}()

	// 目标 -> 客户端。
	go func() {
		defer wg.Done()
		buf := make([]byte, 65535)
		for {
			n, err := target.Read(buf)
			if err != nil {
				closeBoth()
				return
			}
			touch()
			if err := writeLengthPacket(client, buf[:n]); err != nil {
				closeBoth()
				return
			}
		}
	}()

	// 空闲回收。
	go func() {
		ticker := time.NewTicker(udpIdleTimeout / 2)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if time.Since(time.Unix(0, activity.Load())) >= udpIdleTimeout {
					closeBoth()
					return
				}
			case <-stop:
				return
			}
		}
	}()

	wg.Wait()
	close(stop)
}

// readLengthPacket 读取一个 VLESS UDP 长度帧。
func readLengthPacket(r io.Reader) ([]byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := int(hdr[0])<<8 | int(hdr[1])
	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, err
	}
	return payload, nil
}

// writeLengthPacket 写入一个 VLESS UDP 长度帧（2 字节大端长度 + 载荷）。
func writeLengthPacket(w io.Writer, payload []byte) error {
	if len(payload) > 65535 {
		return fmt.Errorf("vless: UDP 载荷过大: %d", len(payload))
	}
	buf := make([]byte, 2+len(payload))
	buf[0] = byte(len(payload) >> 8)
	buf[1] = byte(len(payload))
	copy(buf[2:], payload)
	_, err := writeFull(w, buf)
	return err
}

// writeFull 处理 io.Writer 可能出现的短写。
func writeFull(w io.Writer, b []byte) (int, error) {
	total := 0
	for len(b) > 0 {
		n, err := w.Write(b)
		total += n
		if err != nil {
			return total, err
		}
		b = b[n:]
	}
	return total, nil
}

// countingConn 统计客户端视角的上传/下载字节数。
// Read 是客户端发来的数据（上传），Write 是发往客户端的数据（下载）。
type countingConn struct {
	net.Conn
	upload   atomic.Uint64
	download atomic.Uint64
}

func (c *countingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.upload.Add(uint64(n))
	}
	return n, err
}

func (c *countingConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if n > 0 {
		c.download.Add(uint64(n))
	}
	return n, err
}

// Done 透传底层 XHTTP splitConn 的关闭信号，避免包装后丢失 “HTTP 流已结束”
// 的通知，导致中继目标迟迟不关闭。
func (c *countingConn) Done() <-chan struct{} {
	if d, ok := c.Conn.(interface{ Done() <-chan struct{} }); ok {
		return d.Done()
	}
	return nil
}

// dialTarget 优先走指定子节点；子节点失败时回退本机直连。
func (s *Server) dialTarget(network, targetAddr string, egressIP net.IP, nodeID string) (net.Conn, error) {
	if nodeID != "" && s.nodeDialer != nil {
		conn, err := s.nodeDialer.Dial(nodeID, network, targetAddr)
		if err == nil {
			return conn, nil
		}
		s.logger.Warn("vless: 子节点拨号失败，回退默认出口", "node", nodeID, "target", targetAddr, "error", err)
	}
	return dialTarget(network, targetAddr, egressIP)
}

// EgressIP 返回底层 XHTTP 连接选择的本机出口地址；nil 表示默认出口。
func (c *countingConn) EgressIP() net.IP {
	if e, ok := c.Conn.(interface{ EgressIP() net.IP }); ok {
		return e.EgressIP()
	}
	return nil
}

// NodeID 返回底层 XHTTP 连接选择的子节点。
// EgressIndex 返回底层 XHTTP 连接选择的落地 IP 编号。
func (c *countingConn) EgressIndex() int {
	if n, ok := c.Conn.(interface{ EgressIndex() int }); ok {
		return n.EgressIndex()
	}
	return 0
}

func (c *countingConn) NodeID() string {
	if n, ok := c.Conn.(interface{ NodeID() string }); ok {
		return n.NodeID()
	}
	return ""
}

func (c *countingConn) trafficSources() (upload, download string) {
	if s, ok := c.Conn.(interface {
		TrafficSources() (string, string)
	}); ok {
		return s.TrafficSources()
	}
	return "", ""
}

// readHeaderWithTimeout 在 10 秒内读取 VLESS 请求头。
//
// 读操作本身不能带 context，因此用 goroutine + 定时器实现：超时后关闭连接，
// 阻塞中的 Read 会返回错误，goroutine 随之退出。
func readHeaderWithTimeout(conn net.Conn) (*RequestHeader, error) {
	type result struct {
		header *RequestHeader
		err    error
	}
	done := make(chan result, 1)
	go func() {
		h, err := ReadRequestHeader(conn)
		done <- result{h, err}
	}()

	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()

	select {
	case r := <-done:
		return r.header, r.err
	case <-timer.C:
		_ = conn.Close()
		return nil, errors.New("vless: 读取请求头超时")
	}
}
