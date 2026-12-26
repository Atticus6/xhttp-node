// Command xhttp-node 是 NodeLink 子节点 Agent。
//
// 它主动连接主节点的 TCP 端口（默认 9091），使用通讯密钥完成 Noise
// 握手，然后接收 OPEN/DATA/CLOSE 帧，在本机拨号目标并转发原始字节。
//
// 子节点不解析 VLESS/XHTTP，不保存用户信息；用户认证与流量统计都在主节点。
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Atticus6/xhttp-node/internal/link"
	"github.com/Atticus6/xhttp-node/internal/platform"
	"github.com/Atticus6/xhttp-node/internal/usage"
	"github.com/Atticus6/xhttp-node/internal/vless"
	"github.com/Atticus6/xhttp-node/internal/xhttpserver"
)

var version = "dev"

func main() {
	var (
		master       = flag.String("master", env("NODE_MASTER", ""), "主节点 TCP 地址，例如 node.example.com:9091")
		nodeID       = flag.String("id", env("NODE_ID", ""), "节点 ID，由主节点后台生成")
		name         = flag.String("name", env("NODE_NAME", ""), "节点名称，默认使用主机名")
		keyText      = flag.String("key", "", "通讯密钥（建议使用 NODE_KEY 环境变量）")
		allowPrivate = flag.Bool("allow-private", envBool("NODE_ALLOW_PRIVATE", false), "允许访问内网/回环目标")
		maxSessions  = flag.Int("max-sessions", envInt("NODE_MAX_SESSIONS", 256), "最大并发会话数")
		xhttpEnabled = flag.Bool("xhttp", envBool("NODE_XHTTP_ENABLED", false), "启用独立 XHTTP + VLESS 入口")
		xhttpListen  = flag.String("xhttp-listen", env("NODE_XHTTP_LISTEN", ":8080"), "XHTTP 容器内监听地址")
		xhttpPath    = flag.String("xhttp-path", env("NODE_XHTTP_PATH", "/xhttp"), "XHTTP 请求路径")
		publicPort   = flag.Int("public-port", envInt("NODE_PUBLIC_PORT", 443), "订阅中返回的公网端口")
		xhttpTLS     = flag.Bool("xhttp-tls", envBool("NODE_XHTTP_TLS", true), "订阅中标记 TLS（由 PaaS 或 SSL_DOMAIN 终止）")
		sslDomain    = flag.String("ssl-domain", env("SSL_DOMAIN", env("NODE_SSL_DOMAIN", "")), "启用 HTTPS 并自动申请证书的域名")
		acmeEmail    = flag.String("acme-email", env("ACME_EMAIL", ""), "ACME 账户邮箱（可选）")
		acmeCache    = flag.String("acme-cache", env("NODE_ACME_CACHE", defaultACMEDir()), "ACME 证书缓存目录")
		acmeDir      = flag.String("acme-directory", env("NODE_ACME_DIRECTORY", ""), "ACME 目录 URL，默认 Let's Encrypt 生产环境")
		httpListen   = flag.String("http-listen", env("NODE_HTTP_LISTEN", ":80"), "ACME HTTP-01 监听地址")
		httpsListen  = flag.String("https-listen", env("NODE_HTTPS_LISTEN", ":443"), "HTTPS 监听地址")
		tgSecret     = flag.String("tg-secret", env("NODE_TG_SECRET", ""), "Telegram Web Proxy 密钥（32 位 hex，或 dd/ee/ef 开头的 34 位 hex）")
		usageEvery   = flag.Duration("usage-interval", envDuration("NODE_USAGE_INTERVAL", time.Hour), "用量上报间隔")
		statsEvery   = flag.Duration("stats-interval", envDuration("NODE_STATS_INTERVAL", 2*time.Second), "系统指标上报间隔")
		showVersion  = flag.Bool("version", false, "显示版本")
	)
	flag.Parse()

	if *showVersion {
		fmt.Println("xhttp-node", version)
		return
	}
	keyValue := *keyText
	if keyValue == "" {
		keyValue = os.Getenv("NODE_KEY")
	}
	if keyValue == "" {
		if path := strings.TrimSpace(os.Getenv("NODE_KEY_FILE")); path != "" {
			data, err := os.ReadFile(path)
			if err != nil {
				fmt.Fprintln(os.Stderr, "读取 NODE_KEY_FILE 失败:", err)
				os.Exit(2)
			}
			keyValue = string(data)
		}
	}
	key, err := link.DecodeKey(keyValue)
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		flag.Usage()
		os.Exit(2)
	}
	level := slog.LevelInfo
	if envBool("NODE_DEBUG", false) {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if strings.TrimSpace(*sslDomain) != "" {
		*sslDomain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(*sslDomain), "."))
		*xhttpEnabled = true
		*xhttpTLS = true
		*publicPort = 443
	}

	var (
		xhttpUsers   *xhttpserver.Users
		usageTracker *usage.Tracker
		xhttpServer  *xhttpserver.Server
	)
	if *xhttpEnabled {
		xhttpUsers = xhttpserver.NewUsers()
		if raw := strings.TrimSpace(os.Getenv("NODE_XHTTP_UUIDS")); raw != "" {
			var uuids []string
			for _, item := range strings.Split(raw, ",") {
				if item = strings.TrimSpace(item); item != "" {
					uuids = append(uuids, item)
				}
			}
			xhttpUsers.Set(uuids)
			logger.Info("已加载静态 XHTTP 用户", "count", len(uuids))
		}
		usageTracker = usage.New()
		server, err := xhttpserver.Start(ctx, xhttpserver.Config{
			Listen:        *xhttpListen,
			Path:          *xhttpPath,
			TLS:           *sslDomain != "",
			Domain:        *sslDomain,
			ACMEEmail:     *acmeEmail,
			ACMECache:     *acmeCache,
			ACMEDirectory: *acmeDir,
			HTTPListen:    *httpListen,
			HTTPSListen:   *httpsListen,
			TGSecret:      *tgSecret,
		}, xhttpUsers, func(report vless.TrafficReport) {
			usageTracker.Add(vless.FormatID(report.UserID), report.Upload, report.Download)
		}, logger)
		if err != nil {
			logger.Error("启动子节点 XHTTP 失败", "error", err)
			os.Exit(1)
		}
		xhttpServer = server
		defer xhttpServer.Close()
		if *sslDomain == "" && len(platform.DetectHosts()) == 0 {
			logger.Warn("未检测到公网域名，订阅不会返回该子节点直连入口")
		}
	} else if strings.TrimSpace(*tgSecret) != "" {
		logger.Warn("已配置 NODE_TG_SECRET，但未启用 XHTTP/HTTPS 监听，Telegram Web Proxy 不会生效")
	}

	publicHosts := platform.DetectHosts()
	if *sslDomain != "" {
		publicHosts = append([]string{*sslDomain}, publicHosts...)
		publicHosts = uniqueStrings(publicHosts)
	}
	agent, err := link.NewAgent(link.Config{
		Master:        strings.TrimSpace(*master),
		NodeID:        strings.TrimSpace(*nodeID),
		Name:          strings.TrimSpace(*name),
		Key:           key,
		AgentVersion:  version,
		AllowPrivate:  *allowPrivate,
		MaxSessions:   *maxSessions,
		XHTTPEnabled:  *xhttpEnabled,
		XHTTPListen:   *xhttpListen,
		XHTTPPath:     *xhttpPath,
		PublicHosts:   publicHosts,
		PublicPort:    *publicPort,
		XHTTPTLS:      *xhttpTLS,
		UsageInterval: *usageEvery,
		StatsInterval: *statsEvery,
		XHTTPUsers:    xhttpUsers,
		UsageTracker:  usageTracker,
	}, logger)
	if err != nil {
		fmt.Fprintln(os.Stderr, "配置错误:", err)
		os.Exit(2)
	}

	logger.Info("xhttp-node 启动", "version", version, "node", *nodeID, "master", *master,
		"xhttp", *xhttpEnabled, "ssl_domain", *sslDomain)
	if err := agent.Run(ctx); err != nil {
		logger.Error("xhttp-node 退出", "error", err)
		os.Exit(1)
	}
	logger.Info("xhttp-node 已退出")
}

func env(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func envBool(key string, fallback bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fallback
	}
	return b
}

func envDuration(key string, fallback time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return fallback
	}
	return d
}

// defaultACMEDir 返回证书缓存默认目录。systemd 会设置 STATE_DIRECTORY。
func defaultACMEDir() string {
	if dir := strings.TrimSpace(os.Getenv("STATE_DIRECTORY")); dir != "" {
		return filepath.Join(dir, "acme")
	}
	return "/var/lib/xhttp-node/acme"
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}
