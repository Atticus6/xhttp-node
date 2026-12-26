package tgproxy

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// 帧类型，与浏览器页面和参考实现保持一致。
const (
	frameOpen    byte = 1 // 打开一条 MTProto 流（payload 为空）
	frameData    byte = 2 // 流数据（payload 非空）
	frameClose   byte = 3 // 关闭流（payload 为空）
	frameWindow  byte = 4 // 窗口增量（payload 为 4 字节 BE 无符号整数）
	frameWelcome byte = 17
)

const (
	maxFramePayload       = 1024 * 1024 // 单帧最大 payload
	maxFramesPerMessage   = 4096        // 单条 WebSocket 消息最多帧数
	maxClientMessageBytes = 2 * 1024 * 1024
)

// frame 是一条 tgproxy 帧：type(1B) | sid(3B BE) | len(4B BE) | payload。
type frame struct {
	typ     byte
	sid     uint32
	payload []byte
}

// isFrameType 判断类型字节是否合法。
func isFrameType(t byte) bool {
	return t == frameOpen || t == frameData || t == frameClose || t == frameWindow || t == frameWelcome
}

// encFrame 编码一条帧。sid 必须在 0..0xffffff，payload 不超过 1MiB。
func encFrame(typ byte, sid uint32, payload []byte) ([]byte, error) {
	if !isFrameType(typ) {
		return nil, fmt.Errorf("tgproxy: 非法帧类型 %d", typ)
	}
	if sid > 0xffffff {
		return nil, errors.New("tgproxy: sid 超出范围")
	}
	if len(payload) > maxFramePayload {
		return nil, errors.New("tgproxy: 帧 payload 过大")
	}
	out := make([]byte, 8+len(payload))
	out[0] = typ
	out[1] = byte(sid >> 16)
	out[2] = byte(sid >> 8)
	out[3] = byte(sid)
	binary.BigEndian.PutUint32(out[4:8], uint32(len(payload)))
	copy(out[8:], payload)
	return out, nil
}

// splitFrames 把一条 WebSocket 二进制消息拆成帧列表。
func splitFrames(b []byte) ([]frame, error) {
	if len(b) == 0 || len(b) > maxClientMessageBytes {
		return nil, errors.New("tgproxy: 消息长度非法")
	}
	out := make([]frame, 0, 4)
	for off := 0; off < len(b); {
		if len(b)-off < 8 {
			return nil, errors.New("tgproxy: 帧头不完整")
		}
		if len(out) >= maxFramesPerMessage {
			return nil, errors.New("tgproxy: 单条消息帧数过多")
		}
		typ := b[off]
		if !isFrameType(typ) {
			return nil, fmt.Errorf("tgproxy: 非法帧类型 %d", typ)
		}
		sid := uint32(b[off+1])<<16 | uint32(b[off+2])<<8 | uint32(b[off+3])
		n := binary.BigEndian.Uint32(b[off+4 : off+8])
		if n > maxFramePayload {
			return nil, errors.New("tgproxy: 帧 payload 过大")
		}
		total := 8 + int(n)
		if len(b)-off < total {
			return nil, errors.New("tgproxy: 帧长度不足")
		}
		payload := b[off+8 : off+total : off+total]
		if typ == frameData && n == 0 {
			return nil, errors.New("tgproxy: 数据帧不能为空")
		}
		out = append(out, frame{typ: typ, sid: sid, payload: payload})
		off += total
	}
	return out, nil
}

// checkFrame 校验帧的 payload 形态；窗口帧返回增量，其余返回 0。
func checkFrame(f frame) (uint32, error) {
	switch f.typ {
	case frameOpen, frameClose:
		if len(f.payload) != 0 {
			return 0, errors.New("tgproxy: 控制帧不能携带数据")
		}
		return 0, nil
	case frameData:
		if len(f.payload) == 0 {
			return 0, errors.New("tgproxy: 数据帧不能为空")
		}
		return 0, nil
	case frameWindow:
		if len(f.payload) != 4 {
			return 0, errors.New("tgproxy: 窗口帧长度必须是 4")
		}
		n := binary.BigEndian.Uint32(f.payload)
		if n == 0 {
			return 0, errors.New("tgproxy: 窗口增量不能为 0")
		}
		return n, nil
	default:
		return 0, errors.New("tgproxy: 客户端不能发送该帧类型")
	}
}
