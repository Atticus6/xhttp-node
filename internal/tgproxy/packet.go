package tgproxy

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	// maxPacketPayload 是单个 MTProto 数据包允许的最大载荷（8MiB）。
	maxPacketPayload = 8 * 1024 * 1024
)

// 假头前 4 字节需要避开的 HTTP 方法前缀，避免被中间设备误判为明文请求。
var badHeadPrefixes = [][]byte{
	[]byte("HEAD"),
	[]byte("POST"),
	[]byte("GET "),
	[]byte("OPTI"),
}

// parseHead 解析解密后的 64 字节 MTProto 混淆头。
// 返回 mode（0xef/0xee/0xdd）、target（0..4 的 DC 索引）与是否媒体 DC。
func parseHead(head []byte) (mode byte, target int, media bool, err error) {
	if len(head) < 64 {
		return 0, 0, false, errors.New("tgproxy: 混淆头不足 64 字节")
	}
	tag := binary.LittleEndian.Uint32(head[56:60])
	switch tag {
	case 0xefefefef:
		mode = 0xef
	case 0xeeeeeeee:
		mode = 0xee
	case 0xdddddddd:
		mode = 0xdd
	default:
		return 0, 0, false, errors.New("tgproxy: 混淆头协议标签非法")
	}
	dc := int16(binary.LittleEndian.Uint16(head[60:62]))
	abs := int(dc)
	if abs < 0 {
		abs = -abs
	}
	target = abs - 1
	if target < 0 || target >= 5 {
		return 0, 0, false, fmt.Errorf("tgproxy: DC 编号非法 %d", dc)
	}
	return mode, target, dc < 0, nil
}

// makeHead 生成发给 Telegram 服务端的 64 字节假头：
// 随机填充，避开 0xef 首字节与 HTTP 方法前缀，56..60 填 mode，60..62 填带符号 DC。
func makeHead(mode byte, target int, media bool) []byte {
	head := make([]byte, 64)
	for {
		_, _ = rand.Read(head)
		if head[0] == 0xef {
			continue
		}
		bad := false
		for _, prefix := range badHeadPrefixes {
			if len(prefix) == 4 && string(head[0:4]) == string(prefix) {
				bad = true
				break
			}
		}
		if bad {
			continue
		}
		if head[4] == 0 && head[5] == 0 && head[6] == 0 && head[7] == 0 {
			continue
		}
		break
	}
	for i := 56; i < 60; i++ {
		head[i] = mode
	}
	dc := int16(target + 1)
	if media {
		dc = -dc
	}
	binary.LittleEndian.PutUint16(head[60:62], uint16(dc))
	return head
}

// packetParser 按 mode 从字节流中切分 MTProto 数据包。
//   - mode 0xef：1 字节词头（低 7 位为 4 字节字数，0x7f 时扩展为 4 字节头）；
//   - mode 0xee/0xdd：4 字节小端长度（最高位忽略）。
type packetParser struct {
	mode byte
	tail []byte
}

// push 追加新数据并返回本次能切出的完整数据包（包含各自包头）。
func (p *packetParser) push(chunk []byte) ([][]byte, error) {
	if len(chunk) > 0 {
		if len(p.tail) == 0 {
			p.tail = append([]byte(nil), chunk...)
		} else {
			p.tail = append(p.tail, chunk...)
		}
	}
	var pkts [][]byte
	off := 0
	for {
		avail := len(p.tail) - off
		if avail <= 0 {
			break
		}
		var hLen, pLen int
		if p.mode == 0xef {
			if avail < 1 {
				break
			}
			words := int(p.tail[off] & 0x7f)
			if words == 0x7f {
				if avail < 4 {
					break
				}
				words = int(p.tail[off+1]) | int(p.tail[off+2])<<8 | int(p.tail[off+3])<<16
				hLen = 4
			} else {
				hLen = 1
			}
			pLen = words * 4
		} else {
			if avail < 4 {
				break
			}
			pLen = int(binary.LittleEndian.Uint32(p.tail[off:off+4]) & 0x7fffffff)
			hLen = 4
		}
		if pLen == 0 || pLen > maxPacketPayload {
			return nil, errors.New("tgproxy: 数据包长度非法")
		}
		total := hLen + pLen
		if avail < total {
			break
		}
		pkts = append(pkts, p.tail[off:off+total:off+total])
		off += total
	}
	if off > 0 {
		if off == len(p.tail) {
			p.tail = nil
		} else {
			rest := make([]byte, len(p.tail)-off)
			copy(rest, p.tail[off:])
			p.tail = rest
		}
	}
	if len(p.tail) > maxPacketPayload+4 {
		return nil, errors.New("tgproxy: 未完成数据包过大")
	}
	return pkts, nil
}
