package link

import (
	"context"
	"net"
	"testing"
	"time"
)

func TestDialTransportRejectsWebSocket(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := dialTransport(ctx, "wss://node.example.com/node", time.Second); err == nil {
		t.Fatal("不应接受 wss:// 地址")
	}
	if _, err := dialTransport(ctx, "ws://node.example.com/node", time.Second); err == nil {
		t.Fatal("不应接受 ws:// 地址")
	}
}

func TestDialTransportTCP(t *testing.T) {
	// 用一个临时监听器验证地址解析和 TCP 拨号，不依赖主节点协议。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			_ = conn.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := dialTransport(ctx, "tcp://"+ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
}
