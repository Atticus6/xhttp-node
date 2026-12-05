package vless

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
)

// VLESS 协议常量。
//
// 请求头线格式（版本 0）：
//
//	+---------+-----------------+-----------+---------+----------+
//	| version | uuid (16 bytes) | addonsLen | addons  | command  |
//	+---------+-----------------+-----------+---------+----------+
//	| port (2 bytes, 大端) | addrType | address ...             |
//	+------------------------------------------------------------+
//
// 响应头线格式：
//
//	+---------+-----------+---------+
//	| version | addonsLen | addons  |
//	+---------+-----------+---------+
//
// 之后的字节就是原始 TCP/UDP 载荷。UDP 载荷额外使用 2 字节大端长度帧，
// 见 server.go 的 readLengthPacket / writeLengthPacket。
const (
	Version = byte(0)

	// 请求命令。
	CommandTCP = byte(1) // 普通 TCP
	CommandUDP = byte(2) // UDP（2 字节长度帧）
	CommandMux = byte(3) // Mux/XUDP，本实现不支持
	CommandRvs = byte(4) // reverse，本实现不支持

	// 地址类型。
	addTypeIPv4   = byte(1)
	addTypeDomain = byte(2)
	addTypeIPv6   = byte(3)
)

// RequestHeader 是解析后的 VLESS 请求头。
type RequestHeader struct {
	ID      [16]byte // 用户 UUID
	Command byte     // TCP/UDP/Mux/Rvs
	Address string   // 目标域名或 IP
	Port    uint16   // 目标端口
	Flow    string   // addons 中的 flow；本实现只接受空字符串
}

// ParseID 解析 UUID，支持标准 8-4-4-4-12 形式和 32 位纯十六进制形式。
func ParseID(s string) ([16]byte, error) {
	var id [16]byte
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(strings.ToLower(s), "urn:uuid:")
	s = strings.ReplaceAll(s, "-", "")
	if len(s) != 32 {
		return id, fmt.Errorf("vless: 非法 UUID %q", s)
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return id, fmt.Errorf("vless: 非法 UUID %q: %w", s, err)
	}
	copy(id[:], b)
	return id, nil
}

// FormatID 把 16 字节 UUID 格式化为标准 8-4-4-4-12 字符串。
func FormatID(id [16]byte) string {
	const hex = "0123456789abcdef"
	out := make([]byte, 36)
	j := 0
	for i, v := range id {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			out[j] = '-'
			j++
		}
		out[j] = hex[v>>4]
		out[j+1] = hex[v&0x0f]
		j += 2
	}
	return string(out)
}

// EncodeRequestHeader 编码一个不带 addons 的 VLESS 请求头。
// 本项目只作为服务端使用，保留该函数主要用于测试和协议完整性。
func EncodeRequestHeader(w io.Writer, id [16]byte, command byte, address string, port uint16) error {
	var buf bytes.Buffer
	buf.WriteByte(Version)
	buf.Write(id[:])
	buf.WriteByte(0) // addons 长度为 0
	buf.WriteByte(command)

	if command != CommandMux && command != CommandRvs {
		buf.WriteByte(byte(port >> 8))
		buf.WriteByte(byte(port))

		ip := net.ParseIP(address)
		switch {
		case ip == nil:
			if len(address) == 0 || len(address) > 255 {
				return fmt.Errorf("vless: 非法目标地址 %q", address)
			}
			buf.WriteByte(addTypeDomain)
			buf.WriteByte(byte(len(address)))
			buf.WriteString(address)
		default:
			if v4 := ip.To4(); v4 != nil {
				buf.WriteByte(addTypeIPv4)
				buf.Write(v4)
			} else {
				buf.WriteByte(addTypeIPv6)
				buf.Write(ip.To16())
			}
		}
	}

	_, err := w.Write(buf.Bytes())
	return err
}

// ReadRequestHeader 从连接中读取并校验 VLESS 请求头。
//
// 任何一个字段不合法都会返回错误，由上层直接关闭连接。错误信息只用于
// 调试，不会回传给客户端（避免暴露服务端细节）。
func ReadRequestHeader(r io.Reader) (*RequestHeader, error) {
	var version [1]byte
	if _, err := io.ReadFull(r, version[:]); err != nil {
		return nil, fmt.Errorf("vless: 读取版本失败: %w", err)
	}
	if version[0] != Version {
		return nil, fmt.Errorf("vless: 不支持的请求版本 %d", version[0])
	}

	h := &RequestHeader{}
	if _, err := io.ReadFull(r, h.ID[:]); err != nil {
		return nil, fmt.Errorf("vless: 读取用户 ID 失败: %w", err)
	}

	var addonLen [1]byte
	if _, err := io.ReadFull(r, addonLen[:]); err != nil {
		return nil, fmt.Errorf("vless: 读取 addons 长度失败: %w", err)
	}
	if addonLen[0] > 0 {
		addons := make([]byte, addonLen[0])
		if _, err := io.ReadFull(r, addons); err != nil {
			return nil, fmt.Errorf("vless: 读取 addons 失败: %w", err)
		}
		h.Flow = parseAddonsFlow(addons)
	}

	var command [1]byte
	if _, err := io.ReadFull(r, command[:]); err != nil {
		return nil, fmt.Errorf("vless: 读取命令失败: %w", err)
	}
	h.Command = command[0]

	switch h.Command {
	case CommandMux, CommandRvs:
		// 这两种命令没有目标地址；上层会直接拒绝它们。
		return h, nil
	case CommandTCP, CommandUDP:
	default:
		return nil, fmt.Errorf("vless: 不支持的命令 %d", h.Command)
	}

	var portBuf [2]byte
	if _, err := io.ReadFull(r, portBuf[:]); err != nil {
		return nil, fmt.Errorf("vless: 读取端口失败: %w", err)
	}
	h.Port = binary.BigEndian.Uint16(portBuf[:])

	var addrType [1]byte
	if _, err := io.ReadFull(r, addrType[:]); err != nil {
		return nil, fmt.Errorf("vless: 读取地址类型失败: %w", err)
	}

	switch addrType[0] {
	case addTypeIPv4:
		var ip [4]byte
		if _, err := io.ReadFull(r, ip[:]); err != nil {
			return nil, fmt.Errorf("vless: 读取 IPv4 地址失败: %w", err)
		}
		h.Address = net.IP(ip[:]).String()
	case addTypeIPv6:
		var ip [16]byte
		if _, err := io.ReadFull(r, ip[:]); err != nil {
			return nil, fmt.Errorf("vless: 读取 IPv6 地址失败: %w", err)
		}
		h.Address = net.IP(ip[:]).String()
	case addTypeDomain:
		var length [1]byte
		if _, err := io.ReadFull(r, length[:]); err != nil {
			return nil, fmt.Errorf("vless: 读取域名长度失败: %w", err)
		}
		if length[0] == 0 {
			return nil, errors.New("vless: 域名为空")
		}
		domain := make([]byte, length[0])
		if _, err := io.ReadFull(r, domain); err != nil {
			return nil, fmt.Errorf("vless: 读取域名失败: %w", err)
		}
		h.Address = string(domain)
	default:
		return nil, fmt.Errorf("vless: 不支持的地址类型 %d", addrType[0])
	}

	if h.Port == 0 || h.Address == "" {
		return nil, errors.New("vless: 非法目标")
	}
	return h, nil
}

// EncodeResponseHeader 写入服务端响应头：版本 0、无 addons。
// 它必须是响应流里的第一批字节。
func EncodeResponseHeader(w io.Writer) error {
	_, err := w.Write([]byte{Version, 0})
	return err
}

// ReadResponseHeader 校验服务端响应头（主要用于测试客户端/互操作用例）。
func ReadResponseHeader(r io.Reader) error {
	var hdr [1]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return fmt.Errorf("vless: 读取响应版本失败: %w", err)
	}
	if hdr[0] != Version {
		return fmt.Errorf("vless: 非预期的响应版本 %d", hdr[0])
	}
	var addonLen [1]byte
	if _, err := io.ReadFull(r, addonLen[:]); err != nil {
		return fmt.Errorf("vless: 读取响应 addons 长度失败: %w", err)
	}
	if addonLen[0] > 0 {
		addons := make([]byte, addonLen[0])
		if _, err := io.ReadFull(r, addons); err != nil {
			return fmt.Errorf("vless: 读取响应 addons 失败: %w", err)
		}
	}
	return nil
}

// parseAddonsFlow 从 protobuf 编码的 addons 中提取 field 1（flow 字符串）。
//
// addons 在 VLESS 里是一个 protobuf 消息，目前只定义了 flow 字段。这里不
// 引入 protobuf 运行时，只做一个最小解析器：
//
//	field 1, wire type 2 => flow = 后续字符串
func parseAddonsFlow(b []byte) string {
	for len(b) > 0 {
		key, n := binary.Uvarint(b)
		if n <= 0 {
			return ""
		}
		b = b[n:]
		field := key >> 3
		wire := key & 7
		switch wire {
		case 0:
			_, n := binary.Uvarint(b)
			if n <= 0 {
				return ""
			}
			b = b[n:]
		case 1:
			if len(b) < 8 {
				return ""
			}
			b = b[8:]
		case 2:
			l, n := binary.Uvarint(b)
			if n <= 0 || l > uint64(len(b)-n) {
				return ""
			}
			b = b[n:]
			val := b[:l]
			if field == 1 {
				return string(val)
			}
			b = b[l:]
		case 5:
			if len(b) < 4 {
				return ""
			}
			b = b[4:]
		default:
			return ""
		}
	}
	return ""
}
