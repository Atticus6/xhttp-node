package tgproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	// dnPack 是下游打包目标大小（32KiB），与参考实现一致。
	dnPack = 32 * 1024
	// upPack 是上行业务数据合并加密的目标大小（20KiB）。
	upPack = 20 * 1024
	// dnMs 是下游凑包的最长等待时间。
	dnMs = time.Millisecond
)

// defaultUpstreamURLs 返回 Telegram 官方 kws WebSocket 地址列表。
// 优先使用与媒体标记一致的域名，失败时回退到另一组域名。
func defaultUpstreamURLs(target int, media bool) []string {
	dc := target + 1
	suffix := func(m bool) string {
		if m {
			return "-1"
		}
		return ""
	}
	return []string{
		fmt.Sprintf("wss://kws%d%s.web.telegram.org/apiws", dc, suffix(media)),
		fmt.Sprintf("wss://kws%d%s.web.telegram.org/apiws", dc, suffix(!media)),
	}
}

// dialUpstream 依次尝试上游地址建立 WebSocket 连接，要求协商 binary 子协议。
func (s *Server) dialUpstream(ctx context.Context, target int, media bool) (*upstreamConn, error) {
	urls := s.upstreamURLs(target, media)
	if len(urls) == 0 {
		return nil, errors.New("tgproxy: 没有可用的上游地址")
	}
	dialer := websocket.Dialer{
		HandshakeTimeout:  7500 * time.Millisecond,
		Subprotocols:      []string{"binary"},
		EnableCompression: false,
	}
	var lastErr error
	for _, u := range urls {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		conn, resp, err := dialer.DialContext(ctx, u, nil)
		if err != nil {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			lastErr = fmt.Errorf("%s: %w", u, err)
			continue
		}
		if conn.Subprotocol() != "binary" {
			_ = conn.Close()
			lastErr = fmt.Errorf("%s: 上游未协商 binary 子协议", u)
			continue
		}
		s.logger.Info("tgproxy: 上游已连接", "target", target+1, "media", media)
		return newUpstreamConn(conn), nil
	}
	if lastErr == nil {
		lastErr = errors.New("tgproxy: 上游连接失败")
	}
	return nil, lastErr
}

// upstreamConn 封装到 Telegram 上游的 WebSocket：
// 读协程把消息放入内存队列，写操作串行化，readPack 按 dnPack/dnMs 合并下行消息。
type upstreamConn struct {
	conn      *websocket.Conn
	writeMu   sync.Mutex
	mu        sync.Mutex
	queue     [][]byte
	qBytes    int
	closed    bool
	fault     error
	wake      chan struct{}
	closeOnce sync.Once
}

// newUpstreamConn 创建上游连接并启动读协程。
func newUpstreamConn(conn *websocket.Conn) *upstreamConn {
	u := &upstreamConn{conn: conn, wake: make(chan struct{}, 1)}
	go u.readLoop()
	return u
}

// signal 非阻塞唤醒等待队列数据的协程。
func (u *upstreamConn) signal() {
	select {
	case u.wake <- struct{}{}:
	default:
	}
}

// readLoop 持续读取上游二进制消息并放入队列，直到连接关闭或出错。
func (u *upstreamConn) readLoop() {
	for {
		mt, data, err := u.conn.ReadMessage()
		if err != nil {
			u.fail(err)
			return
		}
		if mt != websocket.BinaryMessage {
			u.fail(errors.New("tgproxy: 上游返回非二进制消息"))
			return
		}
		if len(data) == 0 {
			continue
		}
		u.mu.Lock()
		u.queue = append(u.queue, data)
		u.qBytes += len(data)
		u.mu.Unlock()
		u.signal()
	}
}

// fail 标记连接关闭并记录错误原因，唤醒等待者。
func (u *upstreamConn) fail(err error) {
	u.mu.Lock()
	if !u.closed {
		u.closed = true
		u.fault = err
	}
	u.mu.Unlock()
	u.signal()
}

// isClosed 返回上游连接是否已关闭。
func (u *upstreamConn) isClosed() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.closed
}

// write 发送一条二进制消息；写超时或连接关闭时返回错误。
func (u *upstreamConn) write(data []byte) error {
	u.writeMu.Lock()
	defer u.writeMu.Unlock()
	if u.isClosed() {
		return io.EOF
	}
	_ = u.conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	return u.conn.WriteMessage(websocket.BinaryMessage, data)
}

// readPack 读取下一批下行数据：至少返回一条消息，并在 dnMs 内尽量合并到 dnPack。
// 连接关闭且队列为空时返回错误；若队列仍有数据则先返回数据。
func (u *upstreamConn) readPack(ctx context.Context) ([]byte, error) {
	for {
		u.mu.Lock()
		if len(u.queue) > 0 {
			u.mu.Unlock()
			break
		}
		if u.closed {
			err := u.fault
			u.mu.Unlock()
			if err == nil {
				err = io.EOF
			}
			return nil, err
		}
		u.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-u.wake:
		}
	}

	u.mu.Lock()
	first := u.queue[0]
	u.queue = u.queue[1:]
	u.qBytes -= len(first)
	u.mu.Unlock()
	if len(first) >= dnPack {
		return first, nil
	}

	timer := time.NewTimer(dnMs)
	defer timer.Stop()
	for {
		u.mu.Lock()
		if len(u.queue) > 0 {
			n := len(first)
			end := 0
			for end < len(u.queue) && n+len(u.queue[end]) <= dnPack {
				n += len(u.queue[end])
				end++
			}
			if end == 0 {
				u.mu.Unlock()
				return first, nil
			}
			out := make([]byte, n)
			copy(out, first)
			off := len(first)
			for i := 0; i < end; i++ {
				copy(out[off:], u.queue[i])
				off += len(u.queue[i])
				u.qBytes -= len(u.queue[i])
			}
			u.queue = u.queue[end:]
			u.mu.Unlock()
			return out, nil
		}
		if u.closed {
			u.mu.Unlock()
			return first, nil
		}
		u.mu.Unlock()
		select {
		case <-timer.C:
			return first, nil
		case <-u.wake:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// close 关闭上游连接并标记结束，可重复调用。
func (u *upstreamConn) close() {
	u.closeOnce.Do(func() {
		_ = u.conn.Close()
		u.fail(io.EOF)
	})
}
