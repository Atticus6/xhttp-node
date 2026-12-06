package xhttpserver

import (
	"context"
	"io"
	"log/slog"
	"testing"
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

func TestStartTLSRejectsBadDomain(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := Start(ctx, Config{TLS: true, Domain: "https://bad.example"}, NewUsers(), nil, discardLogger()); err == nil {
		t.Fatal("非法 SSL_DOMAIN 应返回错误")
	}
}
