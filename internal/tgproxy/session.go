package tgproxy

import (
	"encoding/binary"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	// initialWindow 是单条 lane 每个方向的初始流量窗口（4MiB）。
	initialWindow = 4 * 1024 * 1024
	// maxWindow 是窗口上限（0xffffffff）。
	maxWindow = 0xffffffff
	// maxStreamItems 是单条流允许的未完成上行分片数上限。
	maxStreamItems = 16384
	// downChunk 是单帧下行数据的最大分片（64KiB）。
	downChunk = 64 * 1024
)

// laneStream 是一条 lane 上打开的 MTProto 流及其窗口状态。
type laneStream struct {
	sess   *laneSession
	in     int64 // 客户端→服务端剩余窗口
	out    int64 // 服务端→客户端剩余窗口
	items  int   // 尚未确认的上行分片数
	closed bool
	up     *stream
}

// laneSession 处理单条 lane 的 WebSocket：帧读写、窗口流控与流生命周期。
type laneSession struct {
	srv    *Server
	skey   []byte
	sid    uint32
	lease  *lease
	conn   *websocket.Conn
	logger loggerLike

	writeMu sync.Mutex

	mu   sync.Mutex
	cond *sync.Cond
	cur  *laneStream
	// closed 表示会话已结束，受 mu 保护。
	closed bool

	closeOnce sync.Once
}

// newLaneSession 创建 lane 会话。
func newLaneSession(srv *Server, sid uint32, lease *lease, conn *websocket.Conn) *laneSession {
	s := &laneSession{
		srv:    srv,
		skey:   srv.key,
		sid:    sid,
		lease:  lease,
		conn:   conn,
		logger: srv.logger,
	}
	s.cond = sync.NewCond(&s.mu)
	return s
}

// run 启动 lane 读取循环，直到连接关闭或出错。
func (s *laneSession) run() {
	defer s.closeConn(websocket.CloseNormalClosure, "")
	s.conn.SetReadLimit(maxClientMessageBytes)
	for {
		mt, data, err := s.conn.ReadMessage()
		if err != nil {
			return
		}
		if mt != websocket.BinaryMessage || len(data) == 0 || len(data) > maxClientMessageBytes {
			s.closeConn(websocket.ClosePolicyViolation, "")
			return
		}
		frames, err := splitFrames(data)
		if err != nil {
			s.closeConn(websocket.ClosePolicyViolation, "")
			return
		}
		for _, f := range frames {
			if s.lease.deleted.Load() {
				s.closeConn(websocket.CloseNormalClosure, "")
				return
			}
			if !s.handleFrame(f) {
				return
			}
		}
	}
}

// handleFrame 校验并处理一条客户端帧；返回 false 表示会话应结束。
func (s *laneSession) handleFrame(f frame) bool {
	delta, err := checkFrame(f)
	if err != nil || f.sid != s.sid {
		s.closeConn(websocket.ClosePolicyViolation, "")
		return false
	}
	// 与参考实现一致：流已关闭后忽略除 open 外的后续帧；没有打开流时
	// 收到非 open 帧视为协议错误。
	s.mu.Lock()
	if !s.closed {
		if s.cur == nil && f.typ != frameOpen {
			s.mu.Unlock()
			s.closeConn(websocket.ClosePolicyViolation, "")
			return false
		}
		if s.cur != nil && s.cur.closed && f.typ != frameOpen {
			s.mu.Unlock()
			return true
		}
	}
	s.mu.Unlock()

	switch f.typ {
	case frameOpen:
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return false
		}
		if s.cur != nil {
			s.mu.Unlock()
			s.closeConn(websocket.ClosePolicyViolation, "")
			return false
		}
		st := &laneStream{sess: s, in: initialWindow, out: initialWindow}
		s.cur = st
		s.mu.Unlock()
		st.up = newStream(s.srv, s.skey,
			func(b []byte) error { return s.emitDown(st, b) },
			func() {
				s.mu.Lock()
				skip := s.closed || st.closed
				s.mu.Unlock()
				if !skip {
					s.endStream(st, true)
				}
			},
		)
		return true
	case frameData:
		s.mu.Lock()
		st := s.cur
		if s.closed {
			s.mu.Unlock()
			return false
		}
		if st == nil || st.closed {
			s.mu.Unlock()
			s.closeConn(websocket.ClosePolicyViolation, "")
			return false
		}
		n := len(f.payload)
		if int64(n) > st.in || st.items >= maxStreamItems {
			s.mu.Unlock()
			s.closeConn(websocket.ClosePolicyViolation, "")
			return false
		}
		st.in -= int64(n)
		st.items++
		s.mu.Unlock()
		st.up.push(f.payload, func(accepted bool) {
			s.onPushDone(st, n, accepted)
		})
		return true
	case frameWindow:
		s.mu.Lock()
		st := s.cur
		if s.closed {
			s.mu.Unlock()
			return false
		}
		if st == nil || st.closed {
			s.mu.Unlock()
			s.closeConn(websocket.ClosePolicyViolation, "")
			return false
		}
		st.out += int64(delta)
		if st.out > maxWindow {
			st.out = maxWindow
		}
		s.cond.Broadcast()
		s.mu.Unlock()
		return true
	case frameClose:
		s.mu.Lock()
		st := s.cur
		s.mu.Unlock()
		if st != nil {
			s.endStream(st, false)
		} else {
			s.closeConn(websocket.CloseNormalClosure, "")
		}
		return false
	default:
		s.closeConn(websocket.ClosePolicyViolation, "")
		return false
	}
}

// onPushDone 在上行分片处理完成后恢复窗口并向客户端补发窗口帧。
func (s *laneSession) onPushDone(st *laneStream, n int, accepted bool) {
	s.mu.Lock()
	if s.closed || st.closed {
		s.mu.Unlock()
		return
	}
	st.items--
	if !accepted {
		s.mu.Unlock()
		st.up.close()
		return
	}
	st.in += int64(n)
	s.mu.Unlock()

	delta := make([]byte, 4)
	binary.BigEndian.PutUint32(delta, uint32(n))
	f, err := encFrame(frameWindow, s.sid, delta)
	if err != nil {
		s.closeConn(websocket.ClosePolicyViolation, "")
		return
	}
	if err := s.writeFrame(f); err != nil {
		s.closeConn(websocket.CloseNormalClosure, "")
	}
}

// emitDown 把加密后的下行数据按 64KiB 分片、遵守 out 窗口发送给客户端。
func (s *laneSession) emitDown(st *laneStream, b []byte) error {
	for off := 0; off < len(b); {
		s.mu.Lock()
		for !s.closed && !st.closed && st.out == 0 {
			s.cond.Wait()
		}
		if s.closed || st.closed {
			s.mu.Unlock()
			return errStreamClosed
		}
		n := int64(len(b) - off)
		if n > downChunk {
			n = downChunk
		}
		if n > st.out {
			n = st.out
		}
		st.out -= n
		s.mu.Unlock()

		f, err := encFrame(frameData, s.sid, b[off:off+int(n)])
		if err != nil {
			return err
		}
		if err := s.writeFrame(f); err != nil {
			return err
		}
		off += int(n)
	}
	return nil
}

// endStream 结束当前流；notify 为 true 时先发 close 帧再关闭 WebSocket。
func (s *laneSession) endStream(st *laneStream, notify bool) {
	s.mu.Lock()
	if s.closed || st.closed {
		s.mu.Unlock()
		return
	}
	st.closed = true
	st.items = 0
	s.cond.Broadcast()
	s.mu.Unlock()

	st.up.close()
	if notify {
		if f, err := encFrame(frameClose, s.sid, nil); err == nil {
			_ = s.writeFrame(f)
		}
	}
	s.closeConn(websocket.CloseNormalClosure, "")
}

// writeFrame 串行写入一条二进制 WebSocket 消息。
func (s *laneSession) writeFrame(f []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_ = s.conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	return s.conn.WriteMessage(websocket.BinaryMessage, f)
}

// closeConn 结束会话并关闭 WebSocket，保证只执行一次。
func (s *laneSession) closeConn(code int, reason string) {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		st := s.cur
		if st != nil {
			st.closed = true
			st.items = 0
		}
		s.cond.Broadcast()
		s.mu.Unlock()
		if st != nil {
			st.up.close()
		}
		s.writeMu.Lock()
		_ = s.conn.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(code, reason), time.Now().Add(2*time.Second))
		_ = s.conn.Close()
		s.writeMu.Unlock()
		s.srv.removeSession(s)
		s.srv.removeActive(s.lease, s.sid)
	})
}
