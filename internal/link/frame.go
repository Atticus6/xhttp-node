package link

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// NodeLink 控制帧与数据帧。
//
// 所有多字节整数使用大端序；帧在 Noise 加密流上传输，
// 因此这里只处理明文帧格式，不负责机密性。
const (
	Magic   = "XLNK1"
	Version = "1"
)

// MaxPayload 是单帧 payload 上限。
const MaxPayload = 32 << 10

// 帧类型。
const (
	TypeHello   uint8 = 1
	TypeReady   uint8 = 2
	TypeOpen    uint8 = 3
	TypeOpenOK  uint8 = 4
	TypeOpenErr uint8 = 5
	TypeData    uint8 = 6
	TypeClose   uint8 = 7
	TypeWindow  uint8 = 8
	TypePing    uint8 = 9
	TypePong    uint8 = 10
	TypeStats   uint8 = 11
	TypeAuth    uint8 = 12
	TypeUsage   uint8 = 13
)

const frameHeaderSize = 16 // type + flags + session(8) + payload len(4) + reserved(2)

// Frame 是 NodeLink 的一条消息。
type Frame struct {
	Type    uint8
	Flags   uint8
	Session uint64
	Payload []byte
}

// WriteFrame 把一帧写入流。整个帧只调用一次 Write，
// 这样 secureConn 会把它封装成一个 Noise 密文包，避免多协程交错。
func WriteFrame(w io.Writer, f Frame) error {
	if len(f.Payload) > MaxPayload {
		return fmt.Errorf("payload 过大: %d > %d", len(f.Payload), MaxPayload)
	}
	buf := make([]byte, frameHeaderSize+len(f.Payload))
	buf[0] = f.Type
	buf[1] = f.Flags
	binary.BigEndian.PutUint64(buf[2:10], f.Session)
	binary.BigEndian.PutUint32(buf[10:14], uint32(len(f.Payload)))
	// 14:16 保留，必须为 0。
	copy(buf[frameHeaderSize:], f.Payload)
	_, err := w.Write(buf)
	return err
}

// ReadFrame 从流中读取一帧。
func ReadFrame(r io.Reader) (Frame, error) {
	header := make([]byte, frameHeaderSize)
	if _, err := io.ReadFull(r, header); err != nil {
		return Frame{}, err
	}
	if header[14] != 0 || header[15] != 0 {
		return Frame{}, errors.New("帧保留字段不为 0")
	}
	length := binary.BigEndian.Uint32(header[10:14])
	if length > MaxPayload {
		return Frame{}, fmt.Errorf("payload 过大: %d", length)
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return Frame{}, err
	}
	return Frame{
		Type:    header[0],
		Flags:   header[1],
		Session: binary.BigEndian.Uint64(header[2:10]),
		Payload: payload,
	}, nil
}

// WritePreface 写入明文节点标识。主节点据此查找通讯密钥。
func WritePreface(w io.Writer, nodeID string) error {
	if nodeID == "" || len(nodeID) > 128 {
		return errors.New("node id 长度必须在 1..128 之间")
	}
	buf := make([]byte, len(Magic)+2+len(nodeID))
	copy(buf, Magic)
	binary.BigEndian.PutUint16(buf[len(Magic):], uint16(len(nodeID)))
	copy(buf[len(Magic)+2:], nodeID)
	_, err := w.Write(buf)
	return err
}

// ReadPreface 读取明文节点标识。
func ReadPreface(r io.Reader) (string, error) {
	magic := make([]byte, len(Magic))
	if _, err := io.ReadFull(r, magic); err != nil {
		return "", err
	}
	if string(magic) != Magic {
		return "", errors.New("NodeLink magic 不匹配")
	}
	var length uint16
	if err := binary.Read(r, binary.BigEndian, &length); err != nil {
		return "", err
	}
	if length == 0 || length > 128 {
		return "", errors.New("node id 长度非法")
	}
	id := make([]byte, length)
	if _, err := io.ReadFull(r, id); err != nil {
		return "", err
	}
	return string(id), nil
}
