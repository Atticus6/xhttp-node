package link

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/flynn/noise"
)

const (
	maxHandshakeMessage = 4096
	maxSecurePlaintext  = 32 << 10
)

func cipherSuite() noise.CipherSuite {
	return noise.NewCipherSuite(noise.DH25519, noise.CipherChaChaPoly, noise.HashBLAKE2s)
}

// secureConn 是 Noise 传输阶段的加密字节流。
//
// 每条 Write 被封装成一个长度前缀的 Noise 密文包；Read 侧按同样格式解包。
// 这样上层不需要关心 Noise 的 CipherState nonce。
type secureConn struct {
	rw     io.ReadWriteCloser
	send   *noise.CipherState
	recv   *noise.CipherState
	writeM sync.Mutex
	readM  sync.Mutex
	buf    []byte
}

// handshakeInitiator 执行 NNpsk0 握手（子节点侧）。
func handshakeInitiator(rw io.ReadWriteCloser, key []byte) (*secureConn, error) {
	hs, err := noise.NewHandshakeState(noise.Config{
		CipherSuite:           cipherSuite(),
		Pattern:               noise.HandshakeNN,
		Initiator:             true,
		PresharedKey:          key,
		PresharedKeyPlacement: 0,
	})
	if err != nil {
		return nil, err
	}
	msg, _, _, err := hs.WriteMessage(nil, nil)
	if err != nil {
		return nil, err
	}
	if err := writeHandshakeMessage(rw, msg); err != nil {
		return nil, err
	}
	reply, err := readHandshakeMessage(rw)
	if err != nil {
		return nil, err
	}
	_, recv, send, err := hs.ReadMessage(nil, reply)
	if err != nil {
		return nil, err
	}
	if send == nil || recv == nil {
		return nil, errors.New("Noise 握手未完成")
	}
	return newSecureConn(rw, send, recv), nil
}

// handshakeResponder 执行 NNpsk0 握手（主节点侧，主要用于测试与协议参考）。
func handshakeResponder(rw io.ReadWriteCloser, key []byte) (*secureConn, error) {
	hs, err := noise.NewHandshakeState(noise.Config{
		CipherSuite:           cipherSuite(),
		Pattern:               noise.HandshakeNN,
		Initiator:             false,
		PresharedKey:          key,
		PresharedKeyPlacement: 0,
	})
	if err != nil {
		return nil, err
	}
	msg, err := readHandshakeMessage(rw)
	if err != nil {
		return nil, err
	}
	if _, _, _, err := hs.ReadMessage(nil, msg); err != nil {
		return nil, err
	}
	reply, send, recv, err := hs.WriteMessage(nil, nil)
	if err != nil {
		return nil, err
	}
	if err := writeHandshakeMessage(rw, reply); err != nil {
		return nil, err
	}
	if send == nil || recv == nil {
		return nil, errors.New("Noise 握手未完成")
	}
	return newSecureConn(rw, send, recv), nil
}

func newSecureConn(rw io.ReadWriteCloser, send, recv *noise.CipherState) *secureConn {
	return &secureConn{rw: rw, send: send, recv: recv}
}

func (c *secureConn) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	c.writeM.Lock()
	defer c.writeM.Unlock()

	written := 0
	for len(p) > 0 {
		chunk := p
		if len(chunk) > maxSecurePlaintext {
			chunk = chunk[:maxSecurePlaintext]
		}
		ct, err := c.send.Encrypt(nil, nil, chunk)
		if err != nil {
			return written, err
		}
		if len(ct) > 65535 {
			return written, errors.New("密文包过大")
		}
		header := []byte{0, 0}
		binary.BigEndian.PutUint16(header, uint16(len(ct)))
		if err := writeFull(c.rw, header); err != nil {
			return written, err
		}
		if err := writeFull(c.rw, ct); err != nil {
			return written, err
		}
		written += len(chunk)
		p = p[len(chunk):]
	}
	return written, nil
}

func (c *secureConn) Read(p []byte) (int, error) {
	c.readM.Lock()
	defer c.readM.Unlock()

	for len(c.buf) == 0 {
		header := make([]byte, 2)
		if _, err := io.ReadFull(c.rw, header); err != nil {
			return 0, err
		}
		length := int(binary.BigEndian.Uint16(header))
		if length == 0 || length > maxSecurePlaintext+64 {
			return 0, fmt.Errorf("密文包长度非法: %d", length)
		}
		ct := make([]byte, length)
		if _, err := io.ReadFull(c.rw, ct); err != nil {
			return 0, err
		}
		plain, err := c.recv.Decrypt(nil, nil, ct)
		if err != nil {
			return 0, err
		}
		c.buf = plain
	}
	n := copy(p, c.buf)
	c.buf = c.buf[n:]
	return n, nil
}

func (c *secureConn) Close() error { return c.rw.Close() }

func writeHandshakeMessage(w io.Writer, msg []byte) error {
	if len(msg) == 0 || len(msg) > maxHandshakeMessage {
		return errors.New("Noise 握手消息长度非法")
	}
	header := []byte{0, 0}
	binary.BigEndian.PutUint16(header, uint16(len(msg)))
	if err := writeFull(w, header); err != nil {
		return err
	}
	return writeFull(w, msg)
}

func readHandshakeMessage(r io.Reader) ([]byte, error) {
	header := make([]byte, 2)
	if _, err := io.ReadFull(r, header); err != nil {
		return nil, err
	}
	length := int(binary.BigEndian.Uint16(header))
	if length == 0 || length > maxHandshakeMessage {
		return nil, errors.New("Noise 握手消息长度非法")
	}
	msg := make([]byte, length)
	if _, err := io.ReadFull(r, msg); err != nil {
		return nil, err
	}
	return msg, nil
}

func writeFull(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		p = p[n:]
	}
	return nil
}
