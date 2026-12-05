package link

import (
	"context"
	"errors"
	"net"
	"strings"
	"time"
)

// dialTransport 只支持原始 TCP：
//
//	node.example.com:9091
//	tcp://node.example.com:9091
//
// 不使用 HTTP/WebSocket/TLS；安全层完全由 NodeLink 的 Noise 负责。
func dialTransport(ctx context.Context, master string, timeout time.Duration) (net.Conn, error) {
	master = strings.TrimSpace(master)
	if master == "" {
		return nil, errors.New("master 地址为空")
	}
	master = strings.TrimPrefix(master, "tcp://")
	if strings.Contains(master, "://") {
		return nil, errors.New("只支持 TCP 地址，例如 node.example.com:9091")
	}
	dialer := &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
	}
	return dialer.DialContext(ctx, "tcp", master)
}
