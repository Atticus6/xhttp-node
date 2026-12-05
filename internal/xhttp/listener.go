package xhttp

import (
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Listener 实现 XHTTP 服务端传输层。
//
// 它本身不解析 VLESS，只负责把 HTTP 请求转换成一条条“字节流连接”：
//
//	Accept() 每返回一个 net.Conn，就代表客户端的一条 XHTTP 会话（或
//	stream-one 的单请求全双工会话）。VLESS 服务端随后在这个 net.Conn 上
//	读取请求头和载荷。
//
// 一个 XHTTP 会话通常由两个方向组成：
//   - 下载方向：客户端发起的 GET 请求，服务端把目标返回的数据写入响应体；
//   - 上传方向：客户端发起的 POST 请求，服务端把请求体按序拼接后交给上层。
//
// 根据 mode 的不同，上传可能是一个 POST（stream-one）、一个长连接 POST
// （stream-up），或者按序号排列的多个 POST（packet-up）。
type Listener struct {
	cfg *Config
	log *slog.Logger

	// conns 把已经完成 HTTP 握手的逻辑连接交给 Accept()。缓冲 128 个，
	// 避免 VLESS 服务端短暂繁忙时阻塞 HTTP 处理协程。
	conns     chan net.Conn
	closed    chan struct{}
	closeOnce sync.Once

	// mu 保护 sessions。所有对 sessions 的增删都必须在持有 mu 时进行，
	// 这样 TTL 清理协程与 GET/POST 处理之间不会产生“会话刚被回收又被挂上
	// 一个旧队列”的竞态。
	mu       sync.Mutex
	sessions map[string]*serverSession

	// sessionTTL 是“已由 POST 创建、但 GET 下载流还没到达”的会话最大存活
	// 时间。默认 30 秒（与 Xray 一致）；测试中会调小。
	sessionTTL time.Duration

	addrMu sync.RWMutex
	addr   net.Addr
}

// serverSession 表示一个 XHTTP 会话在服务端的生命周期状态。
//
// queue 负责按 seq 重组 packet-up 上传，或者在 stream-up 模式下托管整个
// 请求体 reader。connected 只有在 GET 下载流 attach 之后才为 true；在此之前
// 会话可能因为客户端中途放弃而超时回收。
type serverSession struct {
	queue     *uploadQueue
	connected bool
}

// NewListener 创建 XHTTP 服务端监听器。
//
// cfg 会先经过 Normalize 补全 Xray 默认值（路径、padding、模式等）。
// 调用方通常把 Handler() 挂到 http.Server 上（TLS 或明文均可），然后在另一个
// 协程里循环调用 Accept()，把连接交给 VLESS 协议层。
func NewListener(cfg *Config, logger *slog.Logger) (*Listener, error) {
	if cfg == nil {
		return nil, fmt.Errorf("xhttp: nil config")
	}
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Listener{
		cfg:        cfg,
		log:        logger,
		conns:      make(chan net.Conn, 128),
		closed:     make(chan struct{}),
		sessions:   make(map[string]*serverSession),
		sessionTTL: 30 * time.Second,
	}, nil
}

// Handler 返回可以交给 net/http 的处理器。
func (l *Listener) Handler() http.Handler { return http.HandlerFunc(l.serveHTTP) }

// HandlesPath 判断某个路径是否应交给 XHTTP 处理。
// 用于根路径兜底：/<uuid>/ip/<num> 与订阅路径共用同一个域名。
func (l *Listener) HandlesPath(path string) bool {
	_, ok := l.cfg.resolveRequestPath(path)
	return ok
}

// SetAddr 记录底层 TCP 监听地址，便于日志与调试。
func (l *Listener) SetAddr(addr net.Addr) {
	l.addrMu.Lock()
	l.addr = addr
	l.addrMu.Unlock()
}

// Addr 返回底层监听地址（可能为 nil）。
func (l *Listener) Addr() net.Addr {
	l.addrMu.RLock()
	defer l.addrMu.RUnlock()
	return l.addr
}

// Accept 阻塞等待下一个 XHTTP 逻辑连接。Listener 关闭后返回 net.ErrClosed。
//
// 返回的 net.Conn 由 VLESS 层负责读取和关闭；关闭它会同时关闭下载响应流
// 与上传队列，从而让 HTTP 处理协程退出。
func (l *Listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

// Close 关闭监听器，并主动终止所有尚未完成的会话，唤醒阻塞中的 Accept/Read。
func (l *Listener) Close() error {
	l.closeOnce.Do(func() {
		close(l.closed)
		l.mu.Lock()
		sessions := l.sessions
		l.sessions = make(map[string]*serverSession)
		l.mu.Unlock()
		for _, s := range sessions {
			_ = s.queue.Close()
		}
	})
	return nil
}

// serveHTTP 是所有 XHTTP 请求的总入口。
//
// 处理顺序刻意与 Xray 保持一致：
//  1. 校验 Host 与路径前缀（不匹配直接 404，不暴露内部行为）；
//  2. 写入 CORS 响应头与随机长度的 X-Padding 响应头；
//  3. 处理 OPTIONS 预检；
//  4. 校验请求 padding（长度不对返回 400）；
//  5. 从路径/查询/头/Cookie 中解析 sessionID 与 seq；
//  6. 根据 HTTP 方法与 seq 判断这是上传还是下载，并检查当前 mode 是否允许。
//
// 注意：服务端对“缺少 padding”的请求采取兼容策略（放行），但只要客户端
// 带了 padding，就会严格校验长度。这样既能对接旧版 Xray，也不会接受明显
// 畸形的探测请求。
func (l *Listener) serveHTTP(w http.ResponseWriter, r *http.Request) {
	cfg := l.cfg

	// 所有响应都禁止缓存。下行经过 CloudFront 时，这一点尤其重要：
	// 否则 CloudFront 可能把 404/错误页缓存下来，修好源站后仍然看到旧结果。
	w.Header().Set("Cache-Control", "no-store")

	// Go 的 HTTP/1.1 服务器默认会在开始写响应后丢弃未读完的请求体。
	// stream-one 以及 stream-up 的上传响应都是全双工场景，因此必须显式开启。
	// HTTP/2 下该调用返回 ErrNotSupported，可以安全忽略。
	_ = http.NewResponseController(w).EnableFullDuplex()

	if cfg.Host != "" && !validHost(r.Host, cfg.Host) {
		l.log.Debug("xhttp: Host 校验失败", "host", r.Host)
		w.WriteHeader(http.StatusNotFound)
		return
	}

	// 浏览器/客户端可能先发 OPTIONS * 预检，此时路径是 "*"；
	// 预检必须在路径前缀校验之前响应，否则直连客户端会误以为服务不可用。
	if r.Method == http.MethodOptions && (r.URL.Path == "*" || r.Header.Get("Access-Control-Request-Method") != "") {
		cfg.writeCORSHeaders(w, r)
		w.WriteHeader(http.StatusOK)
		return
	}
	route, ok := cfg.resolveRequestPath(r.URL.Path)
	if !ok {
		l.log.Debug("xhttp: 路径前缀不匹配", "method", r.Method, "path", r.URL.Path, "acrm", r.Header.Get("Access-Control-Request-Method"))
		w.WriteHeader(http.StatusNotFound)
		return
	}

	cfg.writeCORSHeaders(w, r)
	cfg.addResponsePadding(w.Header(), cfg.paddingLength())

	// 不带 Access-Control-Request-Method 的 OPTIONS 可能是
	// uplinkHTTPMethod=OPTIONS 的上传请求，继续走正常模式分发。
	if !cfg.paddingAcceptable(r) {
		l.log.Debug("xhttp: padding 校验失败")
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	// 支持传统 /xhttp/... 与动态 /<uuid>/ip/<num>/...；
	// 非法编号在解析阶段已经回退为 nil（默认出口）。
	sessionID, seqStr := cfg.extractMetaPath(cfg.NormalizedPath(), route.Effective, r)

	// 无 session 的请求在 packet-up / stream-down 模式下没有意义；只有
	// stream-one（以及 Xray 允许的 stream-up 兼容分支）可以不带 session。
	if sessionID == "" && cfg.Mode != "auto" && cfg.Mode != "stream-one" && cfg.Mode != "stream-up" {
		l.log.Debug("xhttp: 当前模式不允许无 session 的请求")
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	// 与 Xray 相同的判定：GET 且没有 seq 才是下载；其余都是上传。
	// uplinkHTTPMethod 配成 GET 时，seq 仍用于区分 packet-up 上传。
	isUplink := r.Method != http.MethodGet || seqStr != ""
	switch {
	case isUplink && sessionID != "" && seqStr != "":
		if cfg.Mode != "auto" && cfg.Mode != "packet-up" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		l.handlePacketUp(w, r, sessionID, seqStr, route.Egress, route.EgressIndex, route.NodeID)
	case isUplink && sessionID != "":
		if cfg.Mode != "auto" && cfg.Mode != "stream-up" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		l.handleStreamUp(w, r, sessionID, route.Egress, route.EgressIndex, route.NodeID)
	default:
		l.handleStreamDown(w, r, sessionID, route.Egress, route.EgressIndex, route.NodeID)
	}
}

// handlePacketUp 处理 packet-up 模式的一个上传分片。
//
// 每个 POST 携带一块字节和路径中的序号。服务端先按 uplinkDataPlacement 把
// 数据从请求体/头/Cookie 中取出，再放进该会话的 uploadQueue；真正按 seq
// 排序和拼接发生在队列的 Read 侧，因此这里可以并发处理多个 POST。
func (l *Listener) handlePacketUp(w http.ResponseWriter, r *http.Request, sessionID, seqStr string, egressIP net.IP, egressIndex int, nodeID string) {
	payload, bodyIsEmpty, status := l.extractUplinkPayload(r)
	if status != 0 {
		w.WriteHeader(status)
		return
	}

	seq, err := strconv.ParseUint(seqStr, 10, 64)
	if err != nil {
		l.log.Debug("xhttp: 非法 seq", "seq", seqStr)
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	session := l.getOrCreateSession(sessionID)
	session.queue.setSource(l.cfg.TrafficSource(r))
	session.queue.setEgressIP(egressIP)
	session.queue.setNodeID(nodeID)
	if err := session.queue.pushPayload(payload, seq); err != nil {
		l.log.Debug("xhttp: 上传分片入队失败", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	// 数据放在头/Cookie 里时响应体为空，中间缓存可能会缓存 200，
	// 因此显式禁止缓存（与 Xray 一致）。
	if bodyIsEmpty {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.WriteHeader(http.StatusOK)
}

// extractUplinkPayload 按照 uplinkDataPlacement 从请求中提取上传数据。
//
// 支持四种放置方式：
//   - body：数据在请求体（Xray 默认，性能最好）；
//   - header：base64url 数据分片放在 X-Data-0、X-Data-1 ...；
//   - cookie：base64url 数据分片放在 x_data_0、x_data_1 ...；
//   - auto：三处都读，并按 header + cookie + body 的顺序拼接。
//
// 返回值 status 为 0 表示成功；否则是应该回给客户端的 HTTP 状态码。
// 注意 bodyIsEmpty 用于判断是否需要禁用缓存。
func (l *Listener) extractUplinkPayload(r *http.Request) (payload []byte, bodyIsEmpty bool, status int) {
	cfg := l.cfg
	placement := cfg.UplinkDataPlacement
	maxBytes := int64(cfg.maxPostBytes().To)

	// decodeChunks 把同一来源的多个分片拼起来再做 base64url 解码。
	// Xray 会按 0、1、2... 顺序读取，遇到空值就停止。
	decodeChunks := func(mode string) ([]byte, error) {
		var chunks []string
		if mode == "header" || mode == "auto" {
			for i := 0; ; i++ {
				v := r.Header.Get(fmt.Sprintf("%s-%d", cfg.UplinkDataKey, i))
				if v == "" {
					break
				}
				chunks = append(chunks, v)
			}
		}
		if mode == "cookie" || mode == "auto" {
			for i := 0; ; i++ {
				c, err := r.Cookie(fmt.Sprintf("%s_%d", cfg.UplinkDataKey, i))
				if err != nil {
					break
				}
				chunks = append(chunks, c.Value)
			}
		}
		if len(chunks) == 0 {
			return nil, nil
		}
		return base64.RawURLEncoding.DecodeString(strings.Join(chunks, ""))
	}

	var headerPayload, cookiePayload, bodyPayload []byte

	if placement == "header" || placement == "auto" {
		b, err := decodeChunks("header")
		if err != nil {
			l.log.Debug("xhttp: 上传头中的 base64 非法", "error", err)
			return nil, false, http.StatusBadRequest
		}
		headerPayload = b
	}
	if placement == "cookie" || placement == "auto" {
		b, err := decodeChunks("cookie")
		if err != nil {
			l.log.Debug("xhttp: 上传 Cookie 中的 base64 非法", "error", err)
			return nil, false, http.StatusBadRequest
		}
		cookiePayload = b
	}

	if placement == "body" || placement == "auto" {
		// ContentLength 已知时先做快速拒绝，避免读入超大请求体。
		if r.ContentLength > maxBytes {
			l.log.Debug("xhttp: 上传超过 scMaxEachPostBytes", "contentLength", r.ContentLength)
			return nil, false, http.StatusRequestEntityTooLarge
		}
		var err error
		if r.ContentLength > 0 {
			bodyPayload = make([]byte, r.ContentLength)
			_, err = io.ReadFull(r.Body, bodyPayload)
		} else {
			// chunked 请求没有 ContentLength，多读 1 字节用于判断是否超限。
			bodyPayload, err = io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
		}
		if err != nil {
			l.log.Debug("xhttp: 读取上传请求体失败", "error", err)
			return nil, false, http.StatusBadRequest
		}
	}

	switch placement {
	case "header":
		payload = headerPayload
	case "cookie":
		payload = cookiePayload
	case "body":
		payload = bodyPayload
	default:
		payload = append(append(headerPayload, cookiePayload...), bodyPayload...)
	}

	if int64(len(payload)) > maxBytes {
		return nil, false, http.StatusRequestEntityTooLarge
	}

	return payload, len(bodyPayload) == 0, 0
}

// handleStreamUp 处理 stream-up 模式的长连接上传 POST。
//
// 该请求体不会再按分片拆分，而是整体作为会话的上传 reader；VLESS 层从
// uploadQueue 中读取时，实际读的就是这个 HTTP 请求体。
//
// 服务端会先回 200 并 flush，让客户端确认上传通道已建立；随后保持响应打开。
// 为了穿过会主动清理空闲连接的中转设备，可以按 scStreamUpServerSecs 周期性
// 往响应体里写一些无意义的填充字节（客户端会丢弃）。
func (l *Listener) handleStreamUp(w http.ResponseWriter, r *http.Request, sessionID string, egressIP net.IP, egressIndex int, nodeID string) {
	session := l.getOrCreateSession(sessionID)
	session.queue.setSource(l.cfg.TrafficSource(r))
	session.queue.setEgressIP(egressIP)
	session.queue.setNodeID(nodeID)
	sc := newHTTPServerConn(r.Body, w)
	if err := session.queue.pushReader(sc); err != nil {
		l.log.Debug("xhttp: 挂载 stream-up reader 失败", "error", err)
		w.WriteHeader(http.StatusConflict)
		return
	}

	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}

	// Xray 只有在请求带 Referer（通常是 padding）时才启用心跳填充，
	// 以免影响没有 padding 的自定义客户端。
	if r.Header.Get("Referer") != "" && l.cfg.streamUpServerSecs().To > 0 {
		stop := make(chan struct{})
		go l.streamUpPadding(sc, stop)
		defer close(stop)
	}

	select {
	case <-r.Context().Done():
	case <-sc.Done():
	}
	sc.Close()
}

// streamUpPadding 周期性地向上传响应写入随机长度的 X 字符。
//
// 这些字节不会进入 VLESS 数据流，客户端在 uploadOnly 模式下直接丢弃；
// 目的只是让中间设备认为连接仍在活跃传输。
func (l *Listener) streamUpPadding(sc *httpServerConn, stop <-chan struct{}) {
	for {
		delay := time.Duration(l.cfg.streamUpServerSecs().random()) * time.Second
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
			if _, err := sc.Write([]byte(generatePadding(l.cfg.paddingLength()))); err != nil {
				return
			}
		case <-stop:
			timer.Stop()
			return
		case <-l.closed:
			timer.Stop()
			return
		}
	}
}

// handleStreamDown 处理下载方向，同时覆盖两种形态：
//
//   - 带 sessionID 的 GET：packet-up / stream-up 的下载流。上传数据来自
//     会话队列；服务端在响应体里持续写目标返回的数据。
//   - 不带 sessionID 的任意方法：stream-one。请求体本身是上传，响应体
//     是下载，两边共用同一个 HTTP 请求，实现全双工。
//
// 无论哪种形态，都会把逻辑连接交给 Accept()；VLESS 层处理结束后关闭连接，
// 本函数随即返回并清理会话。
func (l *Listener) handleStreamDown(w http.ResponseWriter, r *http.Request, sessionID string, egressIP net.IP, egressIndex int, nodeID string) {
	var (
		reader         io.ReadCloser
		session        *serverSession
		removeFunc     func()
		downloadSource = l.cfg.TrafficSource(r)
		uploadSource   = func() string { return downloadSource }
		egress         = func() net.IP { return egressIP }
		node           = func() string { return nodeID }
	)

	if sessionID != "" {
		session = l.attachSession(sessionID)
		reader = session.queue
		uploadSource = session.queue.Source
		if egressIP != nil {
			session.queue.setEgressIP(egressIP)
		}
		session.queue.setNodeID(nodeID)
		// GET 可能先于 POST 到达；出口以队列中第一次有效值为准，
		// 这样上传分片里的 /ip/<num> 也能影响目标拨号。
		egress = session.queue.EgressIP
		node = session.queue.NodeID
		removeFunc = func() { l.removeSession(sessionID, session) }
	} else {
		// stream-one：整个请求体就是上传流。
		reader = r.Body
	}

	// 告诉 Nginx/Apache 等反代不要缓冲响应体，否则流式数据会被攒起来。
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Cache-Control", "no-store")
	// SSE 头只是让中间盒认为这是事件流，从而关闭缓冲；数据并不是 SSE。
	if !l.cfg.NoSSE {
		w.Header().Set("Content-Type", "text/event-stream")
	}
	w.WriteHeader(http.StatusOK)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}

	response := newHTTPServerConn(r.Body, w)
	conn := &splitConn{
		reader:         reader,
		writer:         response,
		remoteAddr:     remoteAddrOf(r),
		localAddr:      localAddrOf(r),
		downloadSource: downloadSource,
		uploadSource:   uploadSource,
		egress:         egress,
		node:           node,
		egressIndex:    egressIndex,
	}

	select {
	case l.conns <- conn:
	case <-r.Context().Done():
		conn.Close()
		if removeFunc != nil {
			removeFunc()
		}
		return
	case <-l.closed:
		conn.Close()
		if removeFunc != nil {
			removeFunc()
		}
		return
	}

	// 等待客户端断开、VLESS 处理结束（writer 被关闭），或服务端关闭。
	select {
	case <-r.Context().Done():
	case <-response.Done():
	case <-l.closed:
	}
	conn.Close()
	if removeFunc != nil {
		removeFunc()
	}
}

// getOrCreateSession 获取或创建一个会话，并启动 TTL 清理。
func (l *Listener) getOrCreateSession(id string) *serverSession {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.getOrCreateSessionLocked(id)
}

// getOrCreateSessionLocked 与 getOrCreateSession 相同，但要求调用方已持有 mu。
//
// TTL 清理只在“会话存在、仍是同一个对象、且还没有 GET attach”时生效。
// 一旦 GET 到达，会话的生命周期就跟随下载流；由 handleStreamDown 负责删除。
func (l *Listener) getOrCreateSessionLocked(id string) *serverSession {
	if s := l.sessions[id]; s != nil {
		return s
	}
	s := &serverSession{queue: newUploadQueue(l.cfg.maxBufferedPosts())}
	l.sessions[id] = s
	time.AfterFunc(l.sessionTTL, func() {
		l.mu.Lock()
		current := l.sessions[id]
		if current != s || s.connected {
			l.mu.Unlock()
			return
		}
		delete(l.sessions, id)
		l.mu.Unlock()
		l.log.Debug("xhttp: 会话等待 GET 超时，已回收", "session", id)
		_ = s.queue.Close()
	})
	return s
}

// attachSession 标记某个会话已经有 GET 下载流，并返回它。
func (l *Listener) attachSession(id string) *serverSession {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.getOrCreateSessionLocked(id)
	s.connected = true
	return s
}

// removeSession 删除会话并关闭队列。关闭队列会：
//   - 让阻塞在 Read 上的 VLESS 层收到 io.EOF；
//   - 让 stream-up 的 HTTP handler 退出。
func (l *Listener) removeSession(id string, s *serverSession) {
	l.mu.Lock()
	if l.sessions[id] == s {
		delete(l.sessions, id)
	}
	l.mu.Unlock()
	_ = s.queue.Close()
}

func remoteAddrOf(r *http.Request) net.Addr {
	addr, err := net.ResolveTCPAddr("tcp", r.RemoteAddr)
	if err != nil {
		return stringAddr(r.RemoteAddr)
	}
	return addr
}

func localAddrOf(r *http.Request) net.Addr {
	if v, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && v != nil {
		return v
	}
	return stringAddr("xhttp-local")
}
