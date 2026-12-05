package link

import (
	"bytes"
	"net"
	"testing"
	"time"
)

func testKey(seed byte) []byte {
	key := make([]byte, 32)
	for i := range key {
		key[i] = seed + byte(i)
	}
	return key
}

func TestNoiseHandshakeAndSecureConn(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()

	key := testKey(1)
	serverDone := make(chan *secureConn, 1)
	serverErr := make(chan error, 1)
	go func() {
		conn, err := handshakeResponder(b, key)
		if err != nil {
			serverErr <- err
			return
		}
		serverDone <- conn
	}()

	client, err := handshakeInitiator(a, key)
	if err != nil {
		t.Fatal(err)
	}
	var server *secureConn
	select {
	case server = <-serverDone:
	case err := <-serverErr:
		t.Fatal(err)
	case <-time.After(3 * time.Second):
		t.Fatal("握手超时")
	}

	payload := bytes.Repeat([]byte("NodeLink"), 2000)
	done := make(chan error, 1)
	go func() {
		buf := make([]byte, len(payload))
		if _, err := server.Read(buf); err != nil {
			done <- err
			return
		}
		if !bytes.Equal(buf, payload) {
			done <- errMismatch
			return
		}
		done <- nil
	}()
	if _, err := client.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// 反向验证。
	reply := []byte("pong")
	go func() {
		_, err := server.Write(reply)
		done <- err
	}()
	buf := make([]byte, len(reply))
	if _, err := client.Read(buf); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf, reply) {
		t.Fatalf("reply = %q", buf)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestNoiseRejectsWrongKey(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	_ = a.SetDeadline(time.Now().Add(2 * time.Second))
	_ = b.SetDeadline(time.Now().Add(2 * time.Second))

	serverErr := make(chan error, 1)
	go func() {
		_, err := handshakeResponder(b, testKey(1))
		serverErr <- err
	}()
	if _, err := handshakeInitiator(a, testKey(9)); err == nil {
		t.Fatal("错误通讯密钥应握手失败")
	}
	select {
	case err := <-serverErr:
		if err == nil {
			t.Fatal("服务端不应成功")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("服务端握手超时")
	}
}

var errMismatch = &mismatchError{}

type mismatchError struct{}

func (*mismatchError) Error() string { return "数据不匹配" }
