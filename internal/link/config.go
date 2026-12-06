package link

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/Atticus6/xhttp-node/internal/platform"
	"github.com/Atticus6/xhttp-node/internal/usage"
	"github.com/Atticus6/xhttp-node/internal/xhttpserver"
)

// Config 是子节点 Agent 配置。
type Config struct {
	Master       string
	NodeID       string
	Name         string
	Key          []byte
	AgentVersion string
	AllowPrivate bool

	MaxSessions  int
	DialTimeout  time.Duration
	Heartbeat    time.Duration
	IdleTimeout  time.Duration
	ReconnectMin time.Duration
	ReconnectMax time.Duration

	XHTTPEnabled  bool
	XHTTPListen   string
	XHTTPPath     string
	PublicHosts   []string
	PublicPort    int
	XHTTPTLS      bool
	UsageInterval time.Duration
	StatsInterval time.Duration
	XHTTPUsers    *xhttpserver.Users
	UsageTracker  *usage.Tracker
}

// Normalize 补全默认值并校验必填项。
func (c *Config) Normalize() error {
	c.Master = strings.TrimSpace(c.Master)
	c.NodeID = strings.TrimSpace(c.NodeID)
	c.Name = strings.TrimSpace(c.Name)
	if c.Master == "" {
		return errors.New("master 不能为空")
	}
	if c.NodeID == "" {
		return errors.New("node id 不能为空")
	}
	if len(c.Key) != 32 {
		return fmt.Errorf("通讯密钥必须是 32 字节，当前 %d 字节", len(c.Key))
	}
	if c.AgentVersion == "" {
		c.AgentVersion = "dev"
	}
	if c.Name == "" {
		if host, err := os.Hostname(); err == nil {
			c.Name = host
		} else {
			c.Name = "xhttp-node"
		}
	}
	if c.MaxSessions <= 0 {
		c.MaxSessions = 256
	}
	if c.DialTimeout <= 0 {
		c.DialTimeout = 10 * time.Second
	}
	if c.Heartbeat <= 0 {
		c.Heartbeat = 20 * time.Second
	}
	if c.IdleTimeout <= 0 {
		c.IdleTimeout = 60 * time.Second
	}
	if c.ReconnectMin <= 0 {
		c.ReconnectMin = time.Second
	}
	if c.ReconnectMax <= 0 {
		c.ReconnectMax = 30 * time.Second
	}
	if c.UsageInterval <= 0 {
		c.UsageInterval = time.Hour
	}
	if c.StatsInterval <= 0 {
		c.StatsInterval = 5 * time.Second
	}
	if c.XHTTPListen == "" {
		c.XHTTPListen = ":8080"
	}
	if c.XHTTPPath == "" {
		c.XHTTPPath = "/xhttp"
	}
	if c.PublicPort <= 0 {
		c.PublicPort = 443
	}
	if len(c.PublicHosts) == 0 {
		c.PublicHosts = platform.DetectHosts()
	}
	return nil
}

// Agent 是 NodeLink 子节点客户端。
type Agent struct {
	cfg    Config
	logger *slog.Logger
}

// NewAgent 创建子节点 Agent。
func NewAgent(cfg Config, logger *slog.Logger) (*Agent, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Agent{cfg: cfg, logger: logger}, nil
}

// Run 持续连接主节点，断线后指数退避重连，直到 ctx 取消。
func (a *Agent) Run(ctx context.Context) error {
	backoff := a.cfg.ReconnectMin
	for {
		if ctx.Err() != nil {
			return nil
		}
		start := time.Now()
		err := a.connectOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if time.Since(start) > 30*time.Second {
			backoff = a.cfg.ReconnectMin
		}
		a.logger.Warn("NodeLink 连接断开，准备重连", "master", a.cfg.Master, "error", err, "retry", backoff)
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		backoff *= 2
		if backoff > a.cfg.ReconnectMax {
			backoff = a.cfg.ReconnectMax
		}
	}
}

// DecodeKey 解析安装脚本/后台生成的通讯密钥。
// 兼容标准 Base64 与 URL-safe Base64，可带或不带 padding。
func DecodeKey(value string) ([]byte, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, errors.New("通讯密钥为空")
	}
	encodings := []*base64.Encoding{
		base64.RawURLEncoding,
		base64.URLEncoding,
		base64.RawStdEncoding,
		base64.StdEncoding,
	}
	var lastErr error
	for _, enc := range encodings {
		key, err := enc.DecodeString(value)
		if err == nil {
			if len(key) != 32 {
				return nil, fmt.Errorf("通讯密钥必须是 32 字节，当前 %d 字节", len(key))
			}
			return key, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("通讯密钥不是合法 Base64: %w", lastErr)
}
