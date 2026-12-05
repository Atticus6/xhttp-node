package xhttp

import (
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

// httpServerConn 把 http.ResponseWriter 包装成可并发写入的 io.Writer。
//
// 每次 Write 后都会 Flush，确保流式响应不会卡在 Go/反向代理的缓冲区里。
// mu 同时保护写入和 Close：Close 会等待正在进行的写入完成，因为 net/http
// 明确禁止在 ServeHTTP 返回后继续使用 ResponseWriter。
type httpServerConn struct {
	mu        sync.Mutex
	done      chan struct{}
	closeOnce sync.Once
	reader    io.Reader
	writer    http.ResponseWriter
	flusher   http.Flusher
}

func newHTTPServerConn(r io.Reader, w http.ResponseWriter) *httpServerConn {
	c := &httpServerConn{
		done:   make(chan struct{}),
		reader: r,
		writer: w,
	}
	if f, ok := w.(http.Flusher); ok {
		c.flusher = f
	}
	return c
}

func (c *httpServerConn) Read(p []byte) (int, error) {
	return c.reader.Read(p)
}

func (c *httpServerConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.done:
		return 0, io.ErrClosedPipe
	default:
	}
	n, err := c.writer.Write(p)
	if err == nil && c.flusher != nil {
		c.flusher.Flush()
	}
	return n, err
}

// Close 是幂等的。它会先拿写锁，保证返回时没有正在进行的 ResponseWriter 写入。
func (c *httpServerConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closeOnce.Do(func() { close(c.done) })
	return nil
}

// Done 在 Close 之后关闭，供 HTTP handler 判断 VLESS 层是否已经结束。
func (c *httpServerConn) Done() <-chan struct{} { return c.done }

// splitConn 是一条逻辑 XHTTP 连接：
//   - reader 负责上传数据（packet-up 的队列或 stream-one 的请求体）；
//   - writer 负责把下载数据写进 HTTP 响应。
//
// 它实现 net.Conn，供 VLESS 层直接使用。XHTTP 没有 TCP 的 deadline 语义，
// 因此 deadline 方法都是空实现；真正的超时由 HTTP 客户端/反代和空闲回收
// 负责。
type splitConn struct {
	reader         io.ReadCloser
	writer         *httpServerConn
	remoteAddr     net.Addr
	localAddr      net.Addr
	downloadSource string
	uploadSource   func() string
	egress         func() net.IP
	node           func() string
	egressIndex    int
}

func (c *splitConn) Read(p []byte) (int, error)  { return c.reader.Read(p) }
func (c *splitConn) Write(p []byte) (int, error) { return c.writer.Write(p) }

func (c *splitConn) Close() error {
	c.writer.Close()
	return c.reader.Close()
}

func (c *splitConn) LocalAddr() net.Addr  { return c.localAddr }
func (c *splitConn) RemoteAddr() net.Addr { return c.remoteAddr }

func (c *splitConn) SetDeadline(time.Time) error      { return nil }
func (c *splitConn) SetReadDeadline(time.Time) error  { return nil }
func (c *splitConn) SetWriteDeadline(time.Time) error { return nil }

// Done 在响应写入端关闭时触发。VLESS 中继用它检测“HTTP 流已经消失”，
// 从而主动关闭目标连接，避免半开连接泄漏。
func (c *splitConn) Done() <-chan struct{} { return c.writer.Done() }

// TrafficSources 返回上传/下载对应的来源（cloudfront/direct）。
//
// packet-up/stream-up 的上传和下载是不同 HTTP 请求，来源可能不同；
// stream-one 则共用同一个请求。
// EgressIP 返回本连接选择的本机出口地址；nil 表示系统默认出口。
func (c *splitConn) EgressIP() net.IP {
	if c.egress == nil {
		return nil
	}
	return c.egress()
}

// NodeID 返回本连接选择的子节点；空表示本机直连。
// EgressIndex 返回 /ip/<num> 选择的出口编号；0 表示未指定。
func (c *splitConn) EgressIndex() int { return c.egressIndex }

func (c *splitConn) NodeID() string {
	if c.node == nil {
		return ""
	}
	return c.node()
}

func (c *splitConn) TrafficSources() (upload, download string) {
	download = c.downloadSource
	upload = download
	if c.uploadSource != nil {
		if s := c.uploadSource(); s != "" {
			upload = s
		}
	}
	return upload, download
}

// stringAddr 是简单的 net.Addr 实现，用于没有真实网络地址可返回的场景。
type stringAddr string

func (a stringAddr) Network() string { return "xhttp" }
func (a stringAddr) String() string  { return string(a) }
