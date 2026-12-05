package xhttp

import (
	"container/heap"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
)

var errUploadQueueClosed = errors.New("xhttp: upload queue closed")
var errUploadQueueTooLarge = errors.New("xhttp: upload reassembly buffer is too large")

// uploadPacket 是 packet-up 模式下的一个上传分片。
//
// reader 与 payload 二选一：
//   - reader 非空：stream-up 模式，整个 HTTP 请求体作为流式 reader；
//   - payload 非空：packet-up 模式，一个 POST 携带的数据块。
type uploadPacket struct {
	reader  *httpServerConn
	payload []byte
	seq     uint64
}

// uploadQueue 负责把乱序到达的 packet-up 分片按 seq 重排，并且支持
// stream-up 模式下直接读取一个长连接请求体。
//
// 设计要点：
//   - Push（HTTP 处理协程）与 Read（VLESS 协程）通过带缓冲的 channel 交互；
//   - 只有 Read 协程会访问 heap/nextSeq，因此这两个字段不需要加锁；
//   - 对同一个会话，同一时刻只应有一个 Read 协程；
//   - Close 会关闭 closed channel，唤醒所有阻塞中的 Push/Read。
type uploadQueue struct {
	reader    atomic.Pointer[httpServerConn]
	pushed    chan uploadPacket
	heap      uploadHeap
	nextSeq   uint64
	maxPacket int
	closed    chan struct{}
	closeOnce sync.Once
	isClosed  atomic.Bool

	// source 记录会话上传请求的来源（cloudfront/direct）。
	// 同一个会话的上传通常来自同一入口；保留第一次非空值。
	sourceMu sync.Mutex
	source   string

	// egressIP 是 /ip/<num> 选择的本机出口地址；nil 表示默认出口。
	// 上传 POST 与下载 GET 可能是不同请求，保留第一次有效值。
	egressMu sync.Mutex
	egressIP net.IP

	// nodeID 是 /<uuid>/node/<id> 选择的子节点；空表示本机直连。
	nodeMu sync.Mutex
	nodeID string
}

// newUploadQueue 创建上传队列。maxPackets 限制缓冲区中等待重排的分片数量，
// 防止恶意客户端用大量乱序序号耗尽内存。
func newUploadQueue(maxPackets int) *uploadQueue {
	if maxPackets <= 0 {
		maxPackets = 30
	}
	return &uploadQueue{
		pushed:    make(chan uploadPacket, maxPackets),
		maxPacket: maxPackets,
		closed:    make(chan struct{}),
	}
}

// pushPayload 放入一个 packet-up 分片。seq 是客户端在 URL/头/Cookie 中
// 携带的序号；允许乱序、允许重复（读侧会丢弃旧序号）。
// setSource 记录上传来源；第一次非空值生效。
func (q *uploadQueue) setSource(source string) {
	if source == "" {
		return
	}
	q.sourceMu.Lock()
	if q.source == "" {
		q.source = source
	}
	q.sourceMu.Unlock()
}

// setEgressIP 记录会话出口地址；第一次有效值生效。
func (q *uploadQueue) setEgressIP(ip net.IP) {
	if ip == nil {
		return
	}
	q.egressMu.Lock()
	if q.egressIP == nil {
		q.egressIP = ip
	}
	q.egressMu.Unlock()
}

// setNodeID 记录会话选择的子节点；第一次非空值生效。
func (q *uploadQueue) setNodeID(id string) {
	if id == "" {
		return
	}
	q.nodeMu.Lock()
	if q.nodeID == "" {
		q.nodeID = id
	}
	q.nodeMu.Unlock()
}

// NodeID 返回会话选择的子节点；空表示本机直连。
func (q *uploadQueue) NodeID() string {
	q.nodeMu.Lock()
	defer q.nodeMu.Unlock()
	return q.nodeID
}

// EgressIP 返回会话出口地址；nil 表示使用系统默认出口。
func (q *uploadQueue) EgressIP() net.IP {
	q.egressMu.Lock()
	defer q.egressMu.Unlock()
	return q.egressIP
}

// Source 返回上传来源。
func (q *uploadQueue) Source() string {
	q.sourceMu.Lock()
	defer q.sourceMu.Unlock()
	return q.source
}

func (q *uploadQueue) pushPayload(payload []byte, seq uint64) error {
	if q.isClosed.Load() {
		return errUploadQueueClosed
	}
	select {
	case q.pushed <- uploadPacket{payload: payload, seq: seq}:
		if q.isClosed.Load() {
			return errUploadQueueClosed
		}
		return nil
	case <-q.closed:
		return errUploadQueueClosed
	}
}

// pushReader 把一个 stream-up 请求体挂到队列上。
//
// 同一个会话只允许一个 stream-up reader；重复挂载会让两个上传流混在一起，
// 因此这里返回错误，由 HTTP 层回 409。
func (q *uploadQueue) pushReader(r *httpServerConn) error {
	if q.reader.Load() != nil || !q.reader.CompareAndSwap(nil, r) {
		return errors.New("xhttp: stream-up reader already exists")
	}
	if q.isClosed.Load() {
		_ = r.Close()
		return errUploadQueueClosed
	}
	select {
	case q.pushed <- uploadPacket{reader: r}:
		return nil
	case <-q.closed:
		_ = r.Close()
		return errUploadQueueClosed
	}
}

// Close 关闭队列，并关闭 stream-up reader。
//
// 关闭后：
//   - 阻塞在 Read 上的 VLESS 协程会收到 io.EOF；
//   - 阻塞在 pushPayload 的 HTTP 协程会收到错误；
//   - 对应的 HTTP handler 可以安全退出。
func (q *uploadQueue) Close() error {
	q.closeOnce.Do(func() {
		q.isClosed.Store(true)
		close(q.closed)
		if r := q.reader.Load(); r != nil {
			_ = r.Close()
		}
	})
	return nil
}

// Read 实现 io.Reader，把上传数据按正确顺序交给 VLESS 层。
//
// packet-up 的算法：
//  1. 若堆为空，从 pushed 取一个分片；
//  2. 弹出 seq 最小的分片：
//     - seq < nextSeq：重复/过期分片，直接丢弃；
//     - seq > nextSeq：缺少更早的分片，先放回堆，继续等其他分片；
//     - seq == nextSeq：返回数据；若不完整则把剩余部分放回堆，完整则 nextSeq++。
//
// stream-up 的算法：一旦 reader 被设置，所有 Read 都直接委托给它。
func (q *uploadQueue) Read(b []byte) (int, error) {
	if r := q.reader.Load(); r != nil {
		return r.Read(b)
	}

	for {
		if len(q.heap) == 0 {
			select {
			case p := <-q.pushed:
				if p.reader != nil {
					return p.reader.Read(b)
				}
				heap.Push(&q.heap, p)
			case <-q.closed:
				return 0, io.EOF
			}
		}

		p := heap.Pop(&q.heap).(uploadPacket)
		if p.seq < q.nextSeq {
			continue // 重复包或已经被消费过的旧包
		}
		if p.seq > q.nextSeq {
			if len(q.heap) >= q.maxPacket {
				return 0, errUploadQueueTooLarge
			}
			heap.Push(&q.heap, p)
			select {
			case np := <-q.pushed:
				if np.reader != nil {
					return np.reader.Read(b)
				}
				heap.Push(&q.heap, np)
			case <-q.closed:
				return 0, io.EOF
			}
			continue
		}

		// 空 payload 是合法的（例如心跳 POST），但不能返回 (0, nil)，
		// 否则 io.Copy 可能认为没有进展而空转。
		if len(p.payload) == 0 {
			q.nextSeq++
			continue
		}

		n := copy(b, p.payload)
		if n < len(p.payload) {
			p.payload = p.payload[n:]
			heap.Push(&q.heap, p)
		} else {
			q.nextSeq++
		}
		return n, nil
	}
}

// uploadHeap 是 container/heap 需要的按 seq 最小堆实现。
type uploadHeap []uploadPacket

func (h uploadHeap) Len() int           { return len(h) }
func (h uploadHeap) Less(i, j int) bool { return h[i].seq < h[j].seq }
func (h uploadHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *uploadHeap) Push(x any)        { *h = append(*h, x.(uploadPacket)) }
func (h *uploadHeap) Pop() any {
	old := *h
	n := len(old)
	x := old[n-1]
	*h = old[:n-1]
	return x
}
