package link

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"
)

func startEchoServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()
	return ln.Addr().String()
}

func TestAgentForwardsTCP(t *testing.T) {
	echoAddr := startEchoServer(t)
	key := testKey(3)
	clientPipe, serverPipe := net.Pipe()
	defer serverPipe.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	agent, err := NewAgent(Config{
		Master:       "test",
		NodeID:       "n_test",
		Name:         "unit-test",
		Key:          key,
		AllowPrivate: true,
		MaxSessions:  8,
		Heartbeat:    100 * time.Millisecond,
		IdleTimeout:  2 * time.Second,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}

	agentErr := make(chan error, 1)
	go func() { agentErr <- agent.runStream(ctx, clientPipe) }()

	_ = serverPipe.SetDeadline(time.Now().Add(5 * time.Second))
	id, err := ReadPreface(serverPipe)
	if err != nil {
		t.Fatal(err)
	}
	if id != "n_test" {
		t.Fatalf("node id = %q", id)
	}
	secure, err := handshakeResponder(serverPipe, key)
	if err != nil {
		t.Fatal(err)
	}
	hello, err := ReadFrame(secure)
	if err != nil {
		t.Fatal(err)
	}
	if hello.Type != TypeHello {
		t.Fatalf("首帧 = %d，期望 HELLO", hello.Type)
	}
	var hp helloPayload
	if err := json.Unmarshal(hello.Payload, &hp); err != nil {
		t.Fatal(err)
	}
	if hp.Name != "unit-test" || hp.MaxSessions != 8 || len(hp.Capabilities) != 2 {
		t.Fatalf("HELLO = %+v", hp)
	}
	if err := WriteFrame(secure, Frame{Type: TypeReady}); err != nil {
		t.Fatal(err)
	}

	open, _ := json.Marshal(openPayload{Network: "tcp", Address: echoAddr})
	if err := WriteFrame(secure, Frame{Type: TypeOpen, Session: 7, Payload: open}); err != nil {
		t.Fatal(err)
	}

	var gotOK, gotEcho bool
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !(gotOK && gotEcho) {
		f, err := ReadFrame(secure)
		if err != nil {
			t.Fatal(err)
		}
		switch f.Type {
		case TypePing:
			if err := WriteFrame(secure, Frame{Type: TypePong}); err != nil {
				t.Fatal(err)
			}
		case TypeOpenOK:
			if f.Session != 7 {
				t.Fatalf("OPEN_OK session = %d", f.Session)
			}
			gotOK = true
			if err := WriteFrame(secure, Frame{Type: TypeData, Session: 7, Payload: []byte("hello")}); err != nil {
				t.Fatal(err)
			}
		case TypeOpenErr:
			t.Fatalf("OPEN_ERR: %s", f.Payload)
		case TypeData:
			if f.Session != 7 {
				t.Fatalf("DATA session = %d", f.Session)
			}
			if string(f.Payload) != "hello" {
				t.Fatalf("echo = %q", f.Payload)
			}
			gotEcho = true
		}
	}
	if !gotOK || !gotEcho {
		t.Fatalf("未完成会话: ok=%v echo=%v", gotOK, gotEcho)
	}

	_ = WriteFrame(secure, Frame{Type: TypeClose, Session: 7})
	cancel()
	select {
	case err := <-agentErr:
		if err != nil && err != context.Canceled {
			t.Fatalf("agent 退出: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("agent 未退出")
	}
}

func TestCheckTargetAllowed(t *testing.T) {
	cases := []struct {
		address string
		allow   bool
		wantErr bool
	}{
		{"127.0.0.1:80", false, true},
		{"10.0.0.2:80", false, true},
		{"192.168.1.1:443", false, true},
		{"127.0.0.1:80", true, false},
	}
	for _, tc := range cases {
		err := checkTargetAllowed("tcp", tc.address, tc.allow)
		if (err != nil) != tc.wantErr {
			t.Fatalf("%s allow=%v => %v", tc.address, tc.allow, err)
		}
	}
}

func TestValidateTargetAddress(t *testing.T) {
	for _, addr := range []string{"example.com:443", "1.1.1.1:53", "[2001:db8::1]:443"} {
		if err := validateTargetAddress(addr); err != nil {
			t.Fatalf("%s: %v", addr, err)
		}
	}
	for _, addr := range []string{"", "example.com", "example.com:0", "example.com:70000"} {
		if err := validateTargetAddress(addr); err == nil {
			t.Fatalf("%q 应报错", addr)
		}
	}
}

func startUDPEchoServer(t *testing.T) string {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		buf := make([]byte, 64<<10)
		for {
			n, addr, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = conn.WriteTo(buf[:n], addr)
		}
	}()
	return conn.LocalAddr().String()
}

func TestAgentForwardsUDP(t *testing.T) {
	udpAddr := startUDPEchoServer(t)
	key := testKey(5)
	clientPipe, serverPipe := net.Pipe()
	defer serverPipe.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	agent, err := NewAgent(Config{
		Master: "test", NodeID: "n_udp", Name: "udp-test", Key: key,
		AllowPrivate: true, MaxSessions: 8, Heartbeat: 100 * time.Millisecond, IdleTimeout: 2 * time.Second,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = agent.runStream(ctx, clientPipe) }()

	_ = serverPipe.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := ReadPreface(serverPipe); err != nil {
		t.Fatal(err)
	}
	secure, err := handshakeResponder(serverPipe, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFrame(secure); err != nil {
		t.Fatal(err)
	}
	if err := WriteFrame(secure, Frame{Type: TypeReady}); err != nil {
		t.Fatal(err)
	}
	open, _ := json.Marshal(openPayload{Network: "udp", Address: udpAddr})
	if err := WriteFrame(secure, Frame{Type: TypeOpen, Session: 9, Payload: open}); err != nil {
		t.Fatal(err)
	}
	var ok, echo bool
	for !(ok && echo) {
		f, err := ReadFrame(secure)
		if err != nil {
			t.Fatal(err)
		}
		switch f.Type {
		case TypePing:
			_ = WriteFrame(secure, Frame{Type: TypePong})
		case TypeOpenOK:
			ok = true
			_ = WriteFrame(secure, Frame{Type: TypeData, Session: 9, Payload: []byte("udp-hello")})
		case TypeOpenErr:
			t.Fatalf("OPEN_ERR: %s", f.Payload)
		case TypeData:
			if string(f.Payload) != "udp-hello" {
				t.Fatalf("UDP echo = %q", f.Payload)
			}
			echo = true
		}
	}
	cancel()
}
