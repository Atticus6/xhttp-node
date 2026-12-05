package relay

import (
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// defaultIdleTimeout 是双向都没有流量时的默认空闲回收时间。
// 5 分钟与 Xray 默认的连接空闲策略一致，避免半开连接永久占用资源。
const defaultIdleTimeout = 5 * time.Minute

// doneConn 由实现了 Done() 的连接（例如 XHTTP 的 splitConn）实现。
// 当 HTTP 流消失时，Done 会关闭，中继就可以主动关闭目标连接。
type doneConn interface {
	Done() <-chan struct{}
}

// TCP 在两个 net.Conn 之间做双向字节转发（带默认空闲回收）。
func TCP(a, b net.Conn) {
	TCPWithIdle(a, b, defaultIdleTimeout)
}

// TCPWithIdle 是 TCP 的完整实现。
//
// 语义：
//   - a -> b：从 a 读到的数据写入 b；
//   - b -> a：从 b 读到的数据写入 a；
//   - 某一方向 EOF 时，如果对方支持 CloseWrite，就传递半关闭；
//   - 如果远端（b -> a）先结束，直接关闭两侧。原因：
//     XHTTP 等传输没有 TCP 半关闭信号，继续等客户端方向可能永远等不到 EOF；
//   - 如果客户端（a -> b）先结束，则只半关闭 b，继续等 b 的剩余响应；
//   - 空闲超过 idle 时强制关闭两侧，防止连接泄漏。
//
// a 实现了 Done() 时（服务端场景），HTTP 流消失会立即关闭 b，从而唤醒所有
// 阻塞的 Read/Write。
func TCPWithIdle(a, b net.Conn, idle time.Duration) {
	activity := &atomic.Int64{}
	activity.Store(time.Now().UnixNano())

	ra := &activityConn{Conn: a, last: activity}
	rb := &activityConn{Conn: b, last: activity}

	var closeOnce sync.Once
	closeBoth := func() {
		closeOnce.Do(func() {
			_ = a.Close()
			_ = b.Close()
		})
	}

	// 用于停止后台 watcher，避免每条连接泄漏定时器/协程。
	stop := make(chan struct{})
	var stopOnce sync.Once
	stopWatchers := func() { stopOnce.Do(func() { close(stop) }) }
	defer stopWatchers()

	// HTTP 流关闭 -> 关闭目标连接。
	if d, ok := a.(doneConn); ok {
		go func() {
			select {
			case <-d.Done():
				_ = b.Close()
			case <-stop:
			}
		}()
	}

	// 空闲回收。
	if idle > 0 {
		go func() {
			interval := idle / 2
			if interval < time.Second {
				interval = time.Second
			}
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					last := time.Unix(0, activity.Load())
					if time.Since(last) >= idle {
						closeBoth()
						return
					}
				case <-stop:
					return
				}
			}
		}()
	}

	type result struct {
		direction int // 0: a -> b, 1: b -> a
		err       error
	}
	results := make(chan result, 2)

	go func() {
		_, err := io.Copy(rb, ra)
		closeWrite(b)
		results <- result{direction: 0, err: err}
	}()
	go func() {
		_, err := io.Copy(ra, rb)
		closeWrite(a)
		results <- result{direction: 1, err: err}
	}()

	first := <-results
	if first.err != nil {
		closeBoth()
	}

	if first.direction == 1 {
		// 远端已经关闭发送方向：直接结束整个连接。
		closeBoth()
	} else {
		// 客户端先结束，半关闭目标后继续等目标回传剩余数据。
		second := <-results
		if second.err != nil {
			closeBoth()
		}
	}
	closeBoth()
}

// closeWrite 在连接支持时执行 TCP 半关闭。
func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
}

// activityConn 在每次成功读写后更新最后活跃时间。
type activityConn struct {
	net.Conn
	last *atomic.Int64
}

func (c *activityConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.last.Store(time.Now().UnixNano())
	}
	return n, err
}

func (c *activityConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if n > 0 {
		c.last.Store(time.Now().UnixNano())
	}
	return n, err
}
