package tgproxy

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
)

var (
	errStreamClosed = errors.New("tgproxy: 流已关闭")
)

// inJob 是一条待发送到上游的客户端数据。
// done 由工作协程在写入结果确定后调用：accepted 表示是否已成功交给上游。
type inJob struct {
	data []byte
	done func(accepted bool)
}

// stream 表示一条 lane 上的 MTProto 流状态：
// 前半段为 64 字节混淆头握手，之后在客户端与 Telegram 上游之间做双向解密/加密转换。
type stream struct {
	srv     *Server
	skey    []byte
	emit    func([]byte) error
	onClose func()

	ctx    context.Context
	cancel context.CancelFunc

	closed atomic.Bool

	mu   sync.Mutex
	init bool
	hdr  []byte
	cIn  *ctrCipher
	cOut *ctrCipher
	kIn  *ctrCipher
	kOut *ctrCipher
	peer *upstreamConn
	pkt  *packetParser

	jobsMu sync.Mutex
	jobs   []inJob
	cond   *sync.Cond
}

// newStream 创建一条流并启动串行处理上行数据的协程。
func newStream(srv *Server, skey []byte, emit func([]byte) error, onClose func()) *stream {
	ctx, cancel := context.WithCancel(context.Background())
	s := &stream{
		srv:     srv,
		skey:    skey,
		emit:    emit,
		onClose: onClose,
		ctx:     ctx,
		cancel:  cancel,
	}
	s.cond = sync.NewCond(&s.jobsMu)
	go s.work()
	return s
}

// push 把客户端数据排入上行队列。该函数不阻塞，顺序由内部工作协程保证。
func (s *stream) push(data []byte, done func(accepted bool)) {
	if s.closed.Load() {
		if done != nil {
			done(false)
		}
		return
	}
	s.jobsMu.Lock()
	s.jobs = append(s.jobs, inJob{data: data, done: done})
	s.cond.Signal()
	s.jobsMu.Unlock()
}

// work 串行消费上行队列：按 upPack 合并相邻小包后调用 feed。
func (s *stream) work() {
	for {
		s.jobsMu.Lock()
		for len(s.jobs) == 0 && !s.closed.Load() {
			s.cond.Wait()
		}
		if len(s.jobs) == 0 && s.closed.Load() {
			s.jobsMu.Unlock()
			return
		}
		first := s.jobs[0]
		s.jobs = s.jobs[1:]
		batchJobs := []inJob{first}
		total := len(first.data)
		for len(s.jobs) > 0 {
			next := s.jobs[0]
			if total >= upPack || total+len(next.data) > upPack {
				break
			}
			total += len(next.data)
			batchJobs = append(batchJobs, next)
			s.jobs = s.jobs[1:]
		}
		s.jobsMu.Unlock()

		var data []byte
		if len(batchJobs) == 1 {
			data = first.data
		} else {
			data = make([]byte, 0, total)
			for _, j := range batchJobs {
				data = append(data, j.data...)
			}
		}
		accepted, err := s.feed(data)
		if err != nil {
			for _, j := range batchJobs {
				if j.done != nil {
					j.done(false)
				}
			}
			s.close()
			return
		}
		for _, j := range batchJobs {
			if j.done != nil {
				j.done(accepted)
			}
		}
	}
}

// feed 处理一段客户端明文：未完成握手时先攒满 64 字节并启动上游，之后直接写入。
func (s *stream) feed(b []byte) (bool, error) {
	if s.closed.Load() {
		return false, errStreamClosed
	}
	s.mu.Lock()
	init := s.init
	peer := s.peer
	s.mu.Unlock()
	if init && peer != nil && peer.isClosed() {
		return false, nil
	}
	if len(b) == 0 {
		return true, nil
	}
	if !init {
		s.mu.Lock()
		need := 64 - len(s.hdr)
		if len(b) < need {
			s.hdr = append(s.hdr, b...)
			s.mu.Unlock()
			return true, nil
		}
		s.hdr = append(s.hdr, b[:need]...)
		s.mu.Unlock()
		if err := s.start(); err != nil {
			return false, err
		}
		rest := b[need:]
		if len(rest) > 0 {
			return s.write(rest)
		}
		return true, nil
	}
	return s.write(b)
}

// start 完成 MTProto 握手：解密客户端头、生成假头、连接上游并发送假头。
func (s *stream) start() error {
	s.mu.Lock()
	raw := append([]byte(nil), s.hdr...)
	s.mu.Unlock()
	if len(raw) != 64 {
		return errors.New("tgproxy: 混淆头长度错误")
	}
	cIn, err := newCTRCipher(raw, s.skey, false)
	if err != nil {
		return err
	}
	plain := cIn.crypt(raw)
	mode, target, media, err := parseHead(plain)
	if err != nil {
		return err
	}
	head := makeHead(mode, target, media)
	cOut, err := newCTRCipher(raw, s.skey, true)
	if err != nil {
		return err
	}
	wire, kOut, err := headWire(head)
	if err != nil {
		return err
	}
	kIn, err := newCTRCipher(head, nil, true)
	if err != nil {
		return err
	}
	peer, err := s.srv.dialUpstream(s.ctx, target, media)
	if err != nil {
		s.srv.logger.Warn("Telegram 上游连接失败", "target", target+1, "media", media, "error", err)
		return err
	}
	if s.closed.Load() {
		peer.close()
		return errStreamClosed
	}
	if err := peer.write(wire); err != nil {
		peer.close()
		return err
	}
	s.mu.Lock()
	if s.closed.Load() {
		s.mu.Unlock()
		peer.close()
		return errStreamClosed
	}
	s.peer = peer
	s.cIn = cIn
	s.cOut = cOut
	s.kIn = kIn
	s.kOut = kOut
	s.pkt = &packetParser{mode: mode}
	s.hdr = nil
	s.init = true
	s.mu.Unlock()
	go s.pump()
	return nil
}

// write 把客户端数据按 mode 解密、切包，再合并加密后逐包发给上游。
func (s *stream) write(raw []byte) (bool, error) {
	s.mu.Lock()
	if s.closed.Load() || s.peer == nil || s.peer.isClosed() {
		s.mu.Unlock()
		return false, nil
	}
	cIn, kOut, pkt, peer := s.cIn, s.kOut, s.pkt, s.peer
	s.mu.Unlock()

	plain := cIn.crypt(raw)
	pkts, err := pkt.push(plain)
	if err != nil {
		return false, err
	}
	for start := 0; start < len(pkts); {
		end := start + 1
		n := len(pkts[start])
		for end < len(pkts) && n+len(pkts[end]) <= upPack {
			n += len(pkts[end])
			end++
		}
		var b []byte
		if end == start+1 {
			b = pkts[start]
		} else {
			b = make([]byte, 0, n)
			for _, p := range pkts[start:end] {
				b = append(b, p...)
			}
		}
		if s.closed.Load() || peer.isClosed() {
			return false, nil
		}
		wire := kOut.crypt(b)
		off := 0
		for i := start; i < end; i++ {
			if s.closed.Load() || peer.isClosed() {
				return false, nil
			}
			plen := len(pkts[i])
			if err := peer.write(wire[off : off+plen]); err != nil {
				if s.closed.Load() || peer.isClosed() {
					return false, nil
				}
				s.srv.logger.Debug("Telegram 上游写入失败", "error", err)
				return false, err
			}
			off += plen
		}
		start = end
	}
	return true, nil
}

// pump 持续读取上游下行数据，解密后重新加密交给 emit（lane 分帧发送）。
func (s *stream) pump() {
	for {
		if s.closed.Load() {
			return
		}
		s.mu.Lock()
		peer, kIn, cOut := s.peer, s.kIn, s.cOut
		s.mu.Unlock()
		if peer == nil || kIn == nil || cOut == nil {
			return
		}
		pack, err := peer.readPack(s.ctx)
		if err != nil {
			if !s.closed.Load() {
				s.srv.logger.Debug("Telegram 上游连接结束", "error", err)
			}
			s.close()
			return
		}
		plain := kIn.crypt(pack)
		raw := cOut.crypt(plain)
		if err := s.emit(raw); err != nil {
			s.close()
			return
		}
	}
}

// close 关闭上游连接并通知 lane；可重复调用。
// 使用原子 CAS 保证只执行一次，且允许 onClose 内部再次调用 close 而不死锁。
func (s *stream) close() {
	if !s.closed.CompareAndSwap(false, true) {
		return
	}
	s.cancel()
	s.mu.Lock()
	peer := s.peer
	s.peer = nil
	s.mu.Unlock()
	if peer != nil {
		peer.close()
	}
	s.jobsMu.Lock()
	jobs := s.jobs
	s.jobs = nil
	s.cond.Broadcast()
	s.jobsMu.Unlock()
	for _, j := range jobs {
		if j.done != nil {
			j.done(false)
		}
	}
	if s.onClose != nil {
		s.onClose()
	}
}
