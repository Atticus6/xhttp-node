package xhttpserver

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Atticus6/xhttp-node/internal/tgproxy"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestNormalizeDomain(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"Example.COM.", "example.com", false},
		{"node.example.com", "node.example.com", false},
		{"", "", true},
		{"https://node.example.com", "", true},
		{"node.example.com:443", "", true},
		{"node.example.com/path", "", true},
		{"localhost", "", true},
	}
	for _, tc := range cases {
		got, err := normalizeDomain(tc.in)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Fatalf("normalizeDomain(%q) = %q, %v; want %q, err=%v", tc.in, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestStartPlain(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv, err := Start(ctx, Config{Listen: "127.0.0.1:0", Path: "/xhttp"}, NewUsers(), nil, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	if srv.Addr() == nil {
		t.Fatal("Addr 为空")
	}
	srv.Close()
}

func freeLocalPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

// TestStartTLSDualListen 验证启用 SSL_DOMAIN 后，除 ACME HTTP 与 HTTPS 外
// 仍同时监听明文 XHTTP（Listen，默认 :8080），兼容只走明文 8080 的客户端。
func TestStartTLSDualListen(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// 假 ACME 目录：测试不联网，后台申请证书失败只会打日志。
	acmeDir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "acme disabled in test", http.StatusNotFound)
	}))
	defer acmeDir.Close()
	plainAddr := fmt.Sprintf("127.0.0.1:%d", freeLocalPort(t))
	srv, err := Start(ctx, Config{
		Listen:        plainAddr,
		TLS:           true,
		Domain:        "node.example.com",
		HTTPListen:    fmt.Sprintf("127.0.0.1:%d", freeLocalPort(t)),
		HTTPSListen:   fmt.Sprintf("127.0.0.1:%d", freeLocalPort(t)),
		ACMECache:     t.TempDir(),
		ACMEDirectory: acmeDir.URL,
	}, NewUsers(), nil, discardLogger())
	if err != nil {
		t.Fatalf("Start(TLS) = %v", err)
	}
	defer srv.Close()

	// 明文端口应能连接，并由 XHTTP 处理器返回 404（未知路径），而不是拒绝连接。
	res, err := http.Get("http://" + plainAddr + "/")
	if err != nil {
		t.Fatalf("明文 XHTTP 端口未监听: %v", err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("明文 XHTTP 状态 = %d，期望 404", res.StatusCode)
	}
}

// TestStartWithTGProxy 验证配置 TGSecret 后，同一明文监听会挂载 Telegram Web Proxy 路由，
// 且非法密钥会让启动直接失败。
func TestStartWithTGProxy(t *testing.T) {
	const secret = "00112233445566778899aabbccddeeff"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := Start(ctx, Config{Listen: "127.0.0.1:0", Path: "/xhttp", TGSecret: "bad-secret"}, NewUsers(), nil, discardLogger()); err == nil {
		t.Fatal("非法 TGSecret 应返回错误")
	}

	srv, err := Start(ctx, Config{Listen: "127.0.0.1:0", Path: "/xhttp", TGSecret: secret}, NewUsers(), nil, discardLogger())
	if err != nil {
		t.Fatalf("Start(TGProxy) = %v", err)
	}
	defer srv.Close()
	addr := srv.Addr().String()

	tg, err := tgproxy.New(tgproxy.Config{Secret: secret}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := tg.BridgeSignature("node.example.com")
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/?bridge="+sig, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "node.example.com"
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求 bridge 页面失败: %v", err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("bridge 页面状态 = %d", res.StatusCode)
	}
	if !strings.Contains(string(body), "node.example.com") {
		t.Fatal("bridge 页面内容异常")
	}
	// 未带 bridge 签名的根路径仍交给 XHTTP 处理器返回 404。
	res2, err := http.Get("http://" + addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	_ = res2.Body.Close()
	if res2.StatusCode != http.StatusNotFound {
		t.Fatalf("根路径状态 = %d，期望 404", res2.StatusCode)
	}
}

func TestStartTLSRejectsBadDomain(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := Start(ctx, Config{TLS: true, Domain: "https://bad.example"}, NewUsers(), nil, discardLogger()); err == nil {
		t.Fatal("非法 SSL_DOMAIN 应返回错误")
	}
}
